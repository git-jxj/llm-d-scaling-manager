package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// After a gap longer than twice the lag, the latest mean a lag old is hours
// old: a reading is not scored against it, so the band is not one stale
// residual. Scoring resumes once a mean between one and two lags old is
// kept again.
func TestOnlineAnchor_AGapIsNotScored(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := OnlineAnchor{Tau: time.Minute, Lag: 5 * time.Minute, VarTau: 30 * time.Minute}
	for i := range 30 {
		a.Observe(t0.Add(time.Duration(i)*15*time.Second), 0.1)
	}
	scored := a.nv
	require.Positive(t, scored, "the positive control: scored a lag on")
	back := t0.Add(2 * time.Hour)
	a.Observe(back, 0.3)
	assert.Equal(t, scored, a.nv, "two hours on: the reading is not scored")
	for i := 1; i <= 25; i++ {
		a.Observe(back.Add(time.Duration(i)*15*time.Second), 0.3)
	}
	assert.Greater(t, a.nv, scored, "a lag after the gap: scored again")
}

// The kept means are thinned by time, not capped by count alone, so at a
// 1 s cycle the history still reaches a lag back and the band is scored.
func TestOnlineAnchor_AShortCycleReachesTheLag(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := OnlineAnchor{Tau: time.Minute, Lag: 5 * time.Minute, VarTau: 30 * time.Minute}
	for i := range 600 {
		a.Observe(t0.Add(time.Duration(i)*time.Second), 0.1*(1+0.1*float64(i%2)))
	}
	assert.Positive(t, a.nv, "ten minutes of 1 s cycles: scored a lag on")
	assert.LessOrEqual(t, len(a.past), anchorMaxPast)
	assert.Greater(t, a.Q(0.001), 0.001, "a band read from the residuals, not the floor")
}

// A reading before the last (a clock that went back) changes nothing, in an
// anchor or a line.
func TestOnline_AClockGoingBackChangesNothing(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := OnlineAnchor{Tau: time.Minute, Lag: 5 * time.Minute}
	a.Observe(t0, 0.1)
	a.Observe(t0.Add(time.Minute), 0.1)
	a.Observe(t0.Add(30*time.Second), 10)
	assert.Equal(t, 2, a.Readings())
	assert.InDelta(t, 0.1, mustValue(t, a), 1e-12)
	assert.Equal(t, t0.Add(time.Minute), a.At())

	l := OnlineLine{Tau: time.Hour}
	l.Observe(t0.Add(time.Minute), 1, 1)
	l.Observe(t0, 100, 100)
	f, ok := l.Fit(t0.Add(time.Minute), 0, 0)
	require.True(t, ok)
	assert.InDelta(t, 1, f.Mean, 1e-12)
	assert.InDelta(t, 1, f.XMax, 1e-12, "the reading from before was not read")
}

// A band read from few effective residuals, their forgotten weight, is the
// floor doubled: a long gap forgets the residuals however many were read.
// And the band from a few is Student's t, not the normal quantile.
func TestOnlineAnchor_AForgottenSpreadIsTheFloorDoubled(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := OnlineAnchor{Tau: time.Minute}
	for i := range 40 {
		a.Observe(t0.Add(time.Duration(i)*15*time.Second), 0.1*(1+0.2*float64(i%2)))
	}
	require.Greater(t, a.Q(0.01), 0.02, "the positive control: a spread read")
	a.Observe(t0.Add(3*time.Hour), 0.1)
	assert.Equal(t, 0.02, a.Q(0.01), "three hours on: one effective residual")

	assert.InDelta(t, 1.886, onlineT80(2), 0.2, "two degrees of freedom")
	assert.InDelta(t, 1.372, onlineT80(10), 0.01)
	assert.InDelta(t, OnlineZ80, onlineT80(1e6), 1e-5)
}

// A line ignores a NaN or infinite x and a weight that is not a positive
// finite number; a weighted reading counts at its weight, so the effective
// count is of weights, not rows.
func TestOnlineLine_WeightsAndBadReadings(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := OnlineLine{Tau: time.Hour}
	l.Observe(t0, math.NaN(), 1)
	l.Observe(t0, math.Inf(1), 1)
	l.ObserveWeighted(t0, 1, 1, 0)
	l.ObserveWeighted(t0, 1, 1, math.NaN())
	l.ObserveWeighted(t0, 1, 1, math.Inf(1))
	_, ok := l.Fit(t0, 0, 0)
	assert.False(t, ok, "nothing read")
	for range 8 {
		l.ObserveWeighted(t0, 2, 1, 0.125)
	}
	f, ok := l.Fit(t0, 0, 0)
	require.True(t, ok)
	assert.InDelta(t, 1, f.NEff, 1e-12, "eight rows of one cycle: one effective reading")
}

// A noisy line reads a standard error on its slope, and its range is the
// one it read: inside two spreads of the mean and between the least and
// greatest x, so a skewed spread does not reach past what was seen.
func TestOnlineLine_ASlopeErrorAndTheRangeRead(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	l := OnlineLine{Tau: time.Hour}
	for i := range 40 {
		x := 2 + float64(i%10)
		if i%10 == 0 {
			x = 30
		}
		l.Observe(t0.Add(time.Duration(i)*15*time.Second), x, 0.006+0.0001*x+0.0005*float64(i%3-1))
	}
	f, ok := l.Fit(t0.Add(10*time.Minute), 10, 0.1)
	require.True(t, ok)
	require.True(t, f.Identified)
	assert.Positive(t, f.SlopeSE, "noisy readings: a slope error")
	assert.InDelta(t, 0.0001, f.Slope, 3*f.SlopeSE)
	assert.Equal(t, 3.0, f.XMin)
	assert.Equal(t, 30.0, f.XMax)
	assert.True(t, f.Covers(10))
	assert.False(t, f.Covers(2.5), "below the least x read")
	assert.False(t, f.Covers(31), "above the greatest")
	assert.False(t, f.Covers(math.NaN()))

	// Skewed the other way: mostly 30, a few 2s, so two spreads above the
	// mean reach past the greatest x read, and the range stops there.
	r := OnlineLine{Tau: time.Hour}
	for i := range 40 {
		x := 30.0
		if i%10 == 0 {
			x = 2
		}
		r.Observe(t0.Add(time.Duration(i)*15*time.Second), x, 0.006+0.0001*x+0.0005*float64(i%3-1))
	}
	g, ok := r.Fit(t0.Add(10*time.Minute), 10, 0.1)
	require.True(t, ok)
	require.Greater(t, g.XMean+2*g.XSD, g.XMax, "the case: two spreads reach past the greatest x")
	assert.True(t, g.Covers(29))
	assert.False(t, g.Covers(31), "above the greatest x read")
}

// With a lag, the band's t is read at the residuals' independent count:
// residuals a cycle apart share all but a cycle of their lag, so a band
// read off lagged residuals is wider than the same spread read cycle on
// cycle, and it narrows towards z as the residuals' span grows.
func TestOnlineAnchor_TheBandsTIsReadAtTheIndependentCount(t *testing.T) {
	a := OnlineAnchor{Lag: 5 * time.Minute, v: 0.01, wv: 40, nv: 40, step: 15 * time.Second}
	assert.InDelta(t, onlineT80(1)*0.1, a.Q(0.001), 1e-12, "40 cycles over a 5-minute lag: two independent")
	a.wv = 400
	assert.InDelta(t, onlineT80(19)*0.1, a.Q(0.001), 1e-12, "400 cycles: twenty")
	none := OnlineAnchor{v: 0.01, wv: 40, nv: 40, step: 15 * time.Second}
	assert.InDelta(t, onlineT80(39)*0.1, none.Q(0.001), 1e-12, "no lag: each residual its own")
	assert.True(t, a.Calibrated())
	assert.False(t, OnlineAnchor{v: 0.01, wv: 2, nv: 9}.Calibrated(), "two effective residuals")
}
