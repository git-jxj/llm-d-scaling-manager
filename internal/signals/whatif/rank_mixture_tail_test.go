package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tailTruth is the fleet syntheticSteps generates for the tail switches'
// tests: v2 with a spread of 1.5 on two prompt slopes.
func tailTruth() RankMixture {
	m := RankMixture{S0: 0.25, V: 20000, Shares: []float64{0.3, 0.25, 0.25, 0.2}, A0: 0.4, Spread: 1.5,
		KV: KVDeferral{P0: 0.02, P1: 0.3, M0: 0.3, M1: 1.2, Known: true, RhoLo: 0, RhoHi: 1}}
	m.BetaOverhead, m.BetaDecode = 4e-6, 3e-6
	m.Beta = m.BetaOverhead + m.BetaDecode
	return m
}

// The measured shape moves no step's mean: A0 and the spread are v2's fit,
// and the shape is drawn about its own mean, so every step's mean is v2's at
// any A0 and spread. Only the shape moves: on these steps the parts' slopes
// are Beta's, so the shape is v2's Z at spread 1, narrower than v2's 1.5.
func TestMeasuredShape_HoldsEveryStepsMean(t *testing.T) {
	steps := syntheticSteps(t, tailTruth(), 96)
	base, bd, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	shaped, sd, err := FitRankMixture(steps, RankMixtureOptions{MeasuredShape: true})
	require.NoError(t, err)
	assert.Nil(t, base.Shape, "off, v2's Z")
	require.NotNil(t, shaped.Shape)
	assert.Equal(t, 1.0, shaped.ShapeScale)
	assert.Equal(t, base.Spread, shaped.Spread, "the spread is v2's fit")
	assert.Equal(t, bd.FoldSpread, sd.FoldSpread)
	assert.InDelta(t, base.A0, shaped.A0, 1e-9*math.Abs(base.A0)+1e-12, "A0 holds v2's mean")
	narrower := 0
	for _, st := range steps {
		bm, err := priceAll(base, st)
		require.NoError(t, err)
		sm, err := priceAll(shaped, st)
		require.NoError(t, err)
		assert.InDelta(t, bm[0], sm[0], 1e-9*bm[0], "the step's mean is v2's at %s", st.At)
		if math.Log(sm[2]/sm[1]) < math.Log(bm[2]/bm[1]) {
			narrower++
		}
	}
	assert.GreaterOrEqual(t, narrower, len(steps)*9/10, "ln(p95/p50) is narrower on nine steps in ten or more (draw noise on the rest)")
	// The same at any A0 and spread: the draws hold the mean by construction.
	d, u := shaped.Draws(steps[0].Rate, steps[0].Computed, steps[0].Prompt, DefaultMixtureDraws)
	require.Nil(t, u)
	plain := d
	plain.ZShape = nil
	for _, c := range [][2]float64{{0, 0}, {-0.5, 3e-5}, {1.2, 1e-6}} {
		got, _ := d.Stats(c[0], c[1])
		want, _ := plain.Stats(c[0], c[1])
		assert.InDelta(t, want, got, 1e-9*math.Abs(want), "a0 %g, sb %g", c[0], c[1])
	}
}

// priceAll is m's mean, p50 and p95 at st's own inputs.
func priceAll(m RankMixture, st MixtureStep) ([]float64, error) {
	d, u := m.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
	if u != nil {
		return nil, u
	}
	mean, q := d.Stats(m.A0, m.Spread*m.Beta, 0.5, 0.95)
	return []float64{mean, q[0], q[1]}, nil
}

// tailGap is synthetic steps whose first half's measured p90 is lower than
// the model's: the self-check folds (the second half) set the spread, and
// the window's own p90 ratio is then left above 1.
func tailGap(t *testing.T) []MixtureStep {
	steps := syntheticSteps(t, tailTruth(), 96)
	for i := range steps[:48] {
		steps[i].RouterP90 = steps[i].RouterMean + (steps[i].RouterP90-steps[i].RouterMean)*0.6
	}
	return steps
}

// The p90 closure brings the window's own median p90 ratio to 1 and holds
// its mean: with v2's shape by A0 and the spread together, with the
// measured shape by the shape's scale alone, A0 then v2's.
func TestFitP90Closure_ClosesTheWindowsOwnP90(t *testing.T) {
	steps := tailGap(t)
	base, bd, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	require.Greater(t, bd.FitP90, 1.03, "the premise: the window's own p90 is left off 1")
	assert.Nil(t, bd.Closure, "off, no closure")

	closed, cd, err := FitRankMixture(steps, RankMixtureOptions{FitP90Closure: true})
	require.NoError(t, err)
	require.NotNil(t, cd.Closure)
	assert.Equal(t, bd.FitP90, cd.Closure.FitP90Before)
	assert.InDelta(t, 1, cd.FitP90, 0.01, "closed")
	assert.Less(t, closed.Spread, base.Spread, "a narrower tail by a smaller spread")
	assert.False(t, cd.Closure.A0Floored, "A0 stays above its floor here")
	assert.Positive(t, cd.Closure.A0Floor)
	assert.InDelta(t, 0, windowMeanResidual(t, closed, steps), 1e-3, "the window's mean holds")

	both, bod, err := FitRankMixture(steps, RankMixtureOptions{FitP90Closure: true, MeasuredShape: true})
	require.NoError(t, err)
	shaped, _, err := FitRankMixture(steps, RankMixtureOptions{MeasuredShape: true})
	require.NoError(t, err)
	assert.InDelta(t, 1, bod.FitP90, 0.01, "closed by the shape's scale")
	assert.NotEqual(t, 1.0, both.ShapeScale)
	assert.Equal(t, shaped.Spread, both.Spread, "the spread moves no shape: it is left as fitted")
	assert.InDelta(t, shaped.A0, both.A0, 1e-9, "the scale moves no mean")
}

// windowMeanResidual is the median over steps of measured mean less m's.
func windowMeanResidual(t *testing.T, m RankMixture, steps []MixtureStep) float64 {
	t.Helper()
	a0, ok := a0Of(drawSteps(m, steps), m.Spread)
	require.True(t, ok)
	return a0 - m.A0
}

// Where the folds' p90 is out of reach, v2's A0 falls below 0, the
// counterweight the identifiability check abstains on. The closure floors
// it at the fixed latency the window measures outside the prefill queue
// (the overhead's and the remainder's intercepts) and re-solves the spread
// so that the window's mean holds at the floor.
func TestFitP90Closure_FloorsA0(t *testing.T) {
	steps := syntheticSteps(t, tailTruth(), 96)
	for i := range steps {
		steps[i].RouterP90 *= 4
	}
	base, _, err := FitRankMixture(steps, RankMixtureOptions{SpreadFloor: MinSpread})
	require.NoError(t, err)
	require.Less(t, base.A0, 0.0, "the premise: v2's A0 is negative")
	m, d, err := FitRankMixture(steps, RankMixtureOptions{SpreadFloor: MinSpread, FitP90Closure: true})
	require.NoError(t, err)
	require.NotNil(t, d.Closure)
	assert.True(t, d.Closure.A0Floored)
	parts, _, err := measuredParts(steps, m)
	require.NoError(t, err)
	assert.InDelta(t, parts.Overhead.A+parts.Remainder.A, d.Closure.A0Floor, 1e-12)
	assert.InDelta(t, 0.3, parts.Overhead.A, 0.02, "the overhead's intercept the steps carry")
	assert.Equal(t, d.Closure.A0Floor, m.A0)
	assert.GreaterOrEqual(t, m.A0, 0.0)
	assert.Less(t, m.Spread, base.Spread)
	if !d.Closure.A0FloorAboveMean {
		assert.InDelta(t, 0, windowMeanResidual(t, m, steps), 2e-3, "the window's mean holds at the floor")
	}
}

// Off, the switches leave the fit as it was: no shape, no closure, no
// per-request slope, and the report carries none of their fields.
func TestTailSwitches_OffLeaveTheFit(t *testing.T) {
	steps := syntheticSteps(t, tailTruth(), 96)
	m, d, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	assert.Nil(t, m.Shape)
	assert.Zero(t, m.ShapeScale)
	assert.False(t, m.PerRequestSlopeOn)
	assert.Zero(t, m.PerRequestSlope)
	assert.Nil(t, d.Closure)
	assert.Nil(t, d.PerRequestSlope)
	assert.False(t, m.SlowestPodOn)
	assert.Nil(t, d.SlowestPod)
	dr, u := m.Draws(steps[0].Rate, steps[0].Computed, steps[0].Prompt, DefaultMixtureDraws)
	require.Nil(t, u)
	assert.False(t, dr.SlopeOn)
	assert.Zero(t, dr.LMean)
	var r RankMixtureReport
	r.tail(m, d)
	assert.Equal(t, RankMixtureReport{}, r)
	assert.Empty(t, r.ShortFlags())
	r.MeasuredShape, r.FitP90Closure, r.KVWaitMean, r.PerRequestSlope, r.SlowestPod = true, true, true, true, true
	assert.Equal(t, []Flag{RankMixtureMeasuredShape, RankMixtureFitP90Closed, RankMixtureKVWaitMean, RankMixturePerRequestSlope,
		RankMixtureSlowestPod},
		r.ShortFlags())
	o := RankMixtureSwitches{MeasuredShape: true, FitP90Closure: true, KVWaitMean: true, PerRequestSlope: true, SlowestPod: true}.Options(4)
	assert.True(t, o.KVWaitMean)
	assert.True(t, o.MeasuredShape)
	assert.True(t, o.FitP90Closure)
	assert.True(t, o.PerRequestSlope)
	assert.True(t, o.SlowestPod)
}

// The KV-wait mean holds each step's priced KV wait to the queue time the
// engines measured. Where the measured mean is the one the histogram's two
// edges imply, the switch reads both the mean and the 0.3 s edge back. On
// steps whose ranks measured half that queue time, the two-edge fit prices
// twice the measured mean, and the switch prices the measured one: there no
// wait of that mean meets the edge too (a mean under 0.3 e P(q > 0.3 s)),
// and the mean is held first.
func TestKVWaitMean_HoldsTheMeasuredQueueMean(t *testing.T) {
	steps := syntheticSteps(t, tailTruth(), 96)
	same, _, err := FitRankMixture(steps, RankMixtureOptions{KVWaitMean: true})
	require.NoError(t, err)
	sameMean, sameEdge := make([]float64, 0, len(steps)), make([]float64, 0, len(steps))
	for _, st := range steps {
		var qw, w float64
		for _, r := range st.Ranks {
			qw += r.Rate * r.QueueTime
			w += r.Rate
		}
		rho := st.Rate / float64(len(same.Shares)) * (same.S0 + st.xbar()/same.V)
		p, m := same.KV.at(rho)
		sameMean = append(sameMean, p*m/(qw/w))
		sameEdge = append(sameEdge, p*math.Exp(-kvEdgeLo/m)/(1-st.Queue[kvEdgeLo]/st.Queue[math.Inf(1)]))
	}
	assert.InDelta(t, 1, medianOf(sameMean), 0.05, "the measured mean read back")
	assert.InDelta(t, 1, medianOf(sameEdge), 0.05, "the 0.3 s edge read back")
	for i := range steps {
		for k := range steps[i].Ranks {
			steps[i].Ranks[k].QueueTime /= 2
		}
	}
	edges, _, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	held, _, err := FitRankMixture(steps, RankMixtureOptions{KVWaitMean: true})
	require.NoError(t, err)
	require.True(t, held.KV.Known)
	ratioEdges, ratioHeld := make([]float64, 0, len(steps)), make([]float64, 0, len(steps))
	for _, st := range steps {
		var qw, w float64
		for _, r := range st.Ranks {
			qw += r.Rate * r.QueueTime
			w += r.Rate
		}
		rho := st.Rate / float64(len(held.Shares)) * (held.S0 + st.xbar()/held.V)
		pe, me := edges.KV.at(rho)
		ph, mh := held.KV.at(rho)
		ratioEdges = append(ratioEdges, pe*me/(qw/w))
		ratioHeld = append(ratioHeld, ph*mh/(qw/w))
	}
	assert.InDelta(t, 2, medianOf(ratioEdges), 0.2, "the premise: the two edges price twice the measured mean")
	assert.InDelta(t, 1, medianOf(ratioHeld), 0.05, "the switch prices the measured mean")
	// The variant does not read it.
	nl, _, err := FitRankMixtureNL(steps, RankMixtureOptions{KVWaitMean: true})
	require.NoError(t, err)
	nl0, _, err := FitRankMixtureNL(steps, RankMixtureOptions{})
	require.NoError(t, err)
	assert.Equal(t, nl0.KV, nl.KV)
	p, m, ok := kvMeanEdge(0.1, 0.05)
	require.True(t, ok)
	assert.InDelta(t, 0.1, p*m, 1e-9)
	assert.InDelta(t, 0.05, p*math.Exp(-kvEdgeLo/m), 1e-9)
	_, _, ok = kvMeanEdge(0, 0.05)
	assert.False(t, ok)
}
