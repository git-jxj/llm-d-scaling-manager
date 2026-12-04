package prefill

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// restRun runs hopCycle's fleet with RestLevel on for minutes, a cycle every
// 15 s, the router's mean rest above the engines' sum (80 ms), its request
// processing process(prompt) and its prefill pods queued (which gates R,
// never the rest). It returns the time after the last cycle.
func restRun(w *DecodeTermWindow, start time.Time, minutes int, rest, prompt float64, process func(float64) float64, source string) time.Time {
	at := start
	for range minutes * 4 {
		c := hopCycle(at, 0.08+rest, 10, prompt)
		c.Prefill[0].CapacityQueueKnown, c.Prefill[0].CapacityQueueLength = true, 3
		c.HopUnqueued, c.RestLevel = true, true
		c.Router.TTFTSource = source
		if process != nil {
			c.Router.ProcessingSumRate, c.Router.ProcessingCountRate = 10*process(prompt), 10
		}
		w.Observe(c)
		at = at.Add(15 * time.Second)
	}
	return at
}

// The rest is the router's mean less both engines', whatever the prefill
// pods' queue, where R is refused for it.
func TestRest_IsTheRoutersMeanLessBothEngines(t *testing.T) {
	w := NewDecodeTermWindow()
	restRun(w, termT0, 20, 1.2, 8000, nil, "")
	est := w.Estimate()
	assert.NotEmpty(t, est.Hop.Refused, "R is gated on the queue")
	require.True(t, est.Rest.Set(), "%+v", est.Rest)
	assert.InDelta(t, 1.2, est.Rest.Level, 1e-9)
	assert.Zero(t, est.Rest.PerToken)
	assert.GreaterOrEqual(t, est.Rest.Windows, MinRestWindows)
	assert.Equal(t, DefaultRestHalfLife, est.Rest.HalfLife)
}

// The router's request processing is the line in the prompt; the level is
// what is left, at the forgetting weights.
func TestRest_ProcessingIsTheLine(t *testing.T) {
	w := NewDecodeTermWindow()
	process := func(i float64) float64 { return 0.05 + 4e-6*i }
	at := restRun(w, termT0, 20, 0.5+4e-6*8000, 8000, process, "")
	restRun(w, at, 20, 0.5+4e-6*16000, 16000, process, "")
	r := w.Estimate().Rest
	require.True(t, r.Set(), "%+v", r)
	assert.InDelta(t, 4e-6, r.PerToken, 0.4e-6, "the windows that span the step read a mixed prompt")
	assert.InDelta(t, 0.5, r.Level, 0.02)
}

// The level forgets: after a step, the recent level weighs most at a short
// half-life and the window's at a long one.
func TestRest_ForgetsAtItsHalfLife(t *testing.T) {
	short, long := NewDecodeTermWindow(), NewDecodeTermWindow()
	for _, w := range []*DecodeTermWindow{short, long} {
		at := restRun(w, termT0, 60, 0.4, 8000, nil, "")
		restRun(w, at, 20, 1.6, 8000, nil, "")
	}
	rs := fitRest(short.rests, short.now, DefaultRestHalfLife)
	rl := fitRest(long.rests, long.now, Retention)
	assert.InDelta(t, 1.6, rs.Level, 0.1, "five minutes forgets the old level")
	assert.Less(t, rl.Level, 1.0, "six hours keeps the window's")
	assert.Greater(t, rl.Level, 0.4)
}

// A decode phase read alone behind a coordinator is not end to end: no rest
// is taken from it. The coordinator's own figure is.
func TestRest_BehindACoordinator(t *testing.T) {
	w := NewDecodeTermWindow()
	restRun(w, termT0, 20, 1.0, 8000, nil, domain.TTFTSourceDecodePhase)
	assert.False(t, w.Estimate().Rest.Set())
	w = NewDecodeTermWindow()
	restRun(w, termT0, 20, 1.0, 8000, nil, domain.TTFTSourceCoordinator)
	r := w.Estimate().Rest
	require.True(t, r.Set())
	assert.InDelta(t, 1.0, r.Level, 1e-9)
}

// Off, nothing is read; too few windows refuse.
func TestRest_OffAndCold(t *testing.T) {
	w := NewDecodeTermWindow()
	hopRun(w, termT0, 20, 0.007, 8000)
	assert.Equal(t, RestFit{}, w.Estimate().Rest)
	w = NewDecodeTermWindow()
	restRun(w, termT0, 7, 1.0, 8000, nil, "")
	r := w.Estimate().Rest
	assert.Equal(t, TooFewRestWindows, r.Refused, "%+v", r)
}

// A non-streamed share s waits for its whole generation: the level is the
// rest net of s*O*ITL, and s and O are carried as read.
func TestRest_TheNonStreamedShareIsAMix(t *testing.T) {
	w := NewDecodeTermWindow()
	at := termT0
	for range 20 * 4 {
		c := hopCycle(at, 0.08+0.15+0.04*500*0.02, 10, 8000)
		c.RestLevel = true
		c.Decode[0].AvgITL, c.Decode[0].AvgITLKnown, c.Decode[0].AvgOutputTokens = 0.02, true, 500
		c.Router.TPOTCountRate = 0.96 * c.Router.TTFTCountRate
		w.Observe(c)
		at = at.Add(15 * time.Second)
	}
	r := w.Estimate().Rest
	require.True(t, r.Set(), "%+v", r)
	assert.InDelta(t, 0.04, r.Share, 1e-9)
	assert.InDelta(t, 500, r.OutputTokens, 1e-9)
	assert.InDelta(t, 0.15, r.Level, 1e-9)
	assert.InDelta(t, 0.04*500*0.02, r.Generation, 1e-9)
}
