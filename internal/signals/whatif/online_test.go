package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The anchor is the weighted geometric mean of what it read, its band the
// readings' spread about it, floored, and doubled on fewer than three.
func TestOnlineAnchor_ValueAndBand(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := OnlineAnchor{Tau: time.Minute}
	_, ok := a.Value()
	assert.False(t, ok, "empty")
	a.Observe(t0, 0)
	a.Observe(t0, math.Inf(1))
	assert.Zero(t, a.Readings(), "no reading of 0 or +Inf")
	a.Observe(t0, 0.1)
	assert.InDelta(t, 0.1, mustValue(t, a), 1e-12)
	assert.Equal(t, 0.1, a.Q(0.05), "two readings or fewer: the floor doubled")
	for i := 1; i <= 40; i++ {
		a.Observe(t0.Add(time.Duration(i)*15*time.Second), 0.2)
	}
	assert.InDelta(t, 0.2, mustValue(t, a), 1e-3, "forgets the old level")
	assert.Equal(t, 0.05, a.Q(0.05), "steady: the floor")

	// Readings alternating ±10 % read a band near z times their log spread.
	b := OnlineAnchor{Tau: time.Hour}
	for i := range 200 {
		b.Observe(t0.Add(time.Duration(i)*15*time.Second), 0.1*(1+0.1*float64(1-2*(i%2))))
	}
	assert.InDelta(t, OnlineZ80*0.1, b.Q(0.01), 0.03)
}

// With a lag, the band is the anchor's error one lag ahead: on a latency
// climbing 1 % a cycle the next cycle is never far off, the reading five
// minutes on is, and a band read cycle on cycle would not hold it.
func TestOnlineAnchor_TheLaggedBandHoldsTheNextWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	near := OnlineAnchor{Tau: time.Minute}
	far := OnlineAnchor{Tau: time.Minute, Lag: 5 * time.Minute, VarTau: 30 * time.Minute}
	for i := range 80 {
		at, y := t0.Add(time.Duration(i)*15*time.Second), 0.1*math.Pow(1.01, float64(i))
		near.Observe(at, y)
		far.Observe(at, y)
	}
	assert.Less(t, near.Q(0.001), 0.075, "cycle on cycle: the lag of a one-minute mean, about 4 %, at t for some 3.5 residuals")
	assert.Greater(t, far.Q(0.001), 0.2, "five minutes on: twenty cycles of 1 %, and more")
	assert.LessOrEqual(t, len(far.past), anchorMaxPast)

	// No reading a lag old yet: no residual, the floor doubled.
	early := OnlineAnchor{Tau: time.Minute, Lag: 5 * time.Minute}
	for i := range 10 {
		early.Observe(t0.Add(time.Duration(i)*15*time.Second), 0.1+0.01*float64(i))
	}
	assert.Equal(t, 0.1, early.Q(0.05))
}

// A line is identified only with enough readings over enough spread of x,
// and forgets at its time constant.
func TestOnlineLine_IdentifiesOnlyOverASpread(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	flat := OnlineLine{Tau: time.Hour}
	for i := range 30 {
		flat.Observe(t0.Add(time.Duration(i)*15*time.Second), 8, 0.007)
	}
	f, ok := flat.Fit(t0.Add(450*time.Second), 10, 0.1)
	require.True(t, ok)
	assert.False(t, f.Identified, "one load: no slope")
	assert.InDelta(t, 0.007, f.Mean, 1e-12)
	assert.InDelta(t, 28.2, f.NEff, 0.5, "thirty readings over 7.5 minutes, forgotten at an hour")

	l := OnlineLine{Tau: time.Hour}
	for i := range 30 {
		x := 2 + float64(i)
		l.Observe(t0.Add(time.Duration(i)*15*time.Second), x, 0.006+0.0001*x)
	}
	f, ok = l.Fit(t0.Add(450*time.Second), 10, 0.1)
	require.True(t, ok)
	require.True(t, f.Identified)
	assert.InDelta(t, 0.0001, f.Slope, 1e-9)
	assert.InDelta(t, 0.006, f.Intercept, 1e-9)

	few, _ := l.Fit(t0.Add(450*time.Second), 100, 0.1)
	assert.False(t, few.Identified, "too few effective readings")
	old, _ := l.Fit(t0.Add(450*time.Second+3*time.Hour), 10, 0.1)
	assert.InDelta(t, f.NEff*math.Exp(-3), old.NEff, 1e-9, "three time constants later")
	assert.False(t, old.Identified)
}

func mustValue(t *testing.T, a OnlineAnchor) float64 {
	t.Helper()
	v, ok := a.Value()
	require.True(t, ok)
	return v
}
