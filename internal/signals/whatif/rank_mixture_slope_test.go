package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slopeSteps is syntheticSteps whose measured router p90 is the truth's
// with each request's prompt moving its Z at k seconds a token about the
// step's mean, not at Spread Beta, plus extra seconds no prompt moves (a
// spread of the non-queue part the prompt does not set): the steps' means
// are the truth's, only how their TTFT spreads changes.
func slopeSteps(t *testing.T, truth RankMixture, k, extra float64) []MixtureStep {
	t.Helper()
	steps := syntheticSteps(t, truth, 96)
	tk := truth
	tk.PerRequestSlopeOn, tk.PerRequestSlope, tk.ShapeScale = true, k, 1
	for i, st := range steps {
		d, u := tk.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mean, q := d.Stats(tk.A0, tk.Spread*tk.Beta, 0.9)
		steps[i].RouterP90 = st.RouterMean + q[0] - mean + extra
	}
	return steps
}

// widthOf is m's ln(p95/p50) at st's own inputs.
func widthOf(t *testing.T, m RankMixture, st MixtureStep) float64 {
	t.Helper()
	p, err := priceAll(m, st)
	require.NoError(t, err)
	return math.Log(p[2] / p[1])
}

// Where each request's prompt moves its TTFT at a third of the truth's
// slope, and the rest of the measured spread is one no prompt sets, v2's
// spread calibration widens its prompt slope to reach the p90, and prices
// each request on it. The per-request slope reads the truth's third back
// from the within-step relation, so the TTFT spreads less with the prompt
// than v2's: ln(p95/p50) is narrower on every step.
func TestPerRequestSlope_ReadsTheWithinStepRelation(t *testing.T) {
	truth := tailTruth()
	k := truth.Spread * truth.Beta / 3
	steps := slopeSteps(t, truth, k, 0.6)
	base, bd, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	assert.False(t, base.PerRequestSlopeOn, "off, v2's Z")
	assert.Nil(t, bd.PerRequestSlope)
	m, d, err := FitRankMixture(steps, RankMixtureOptions{PerRequestSlope: true})
	require.NoError(t, err)
	require.NotNil(t, d.PerRequestSlope)
	f := *d.PerRequestSlope
	assert.Empty(t, f.Off)
	assert.True(t, f.Uncached, "the steps record the uncached tokens' histogram")
	assert.Equal(t, len(steps), f.Steps)
	assert.True(t, m.PerRequestSlopeOn)
	assert.Equal(t, f.Slope, m.PerRequestSlope)
	assert.InDelta(t, base.Spread*base.Beta, f.Between, 1e-15, "the between-step slope is v2's fit")
	assert.InEpsilon(t, k, f.Slope, 0.2, "the truth's per-request slope read back")
	assert.Less(t, f.Slope, 0.6*f.Between)
	assert.Less(t, f.Measured, f.Slope, "the measured relation is shallower than the slope: queueing spreads the TTFT too")
	narrower := 0
	for _, st := range steps {
		if widthOf(t, m, st) < widthOf(t, base, st) {
			narrower++
		}
	}
	assert.Equal(t, len(steps), narrower, "ln(p95/p50) is narrower on every step")
}

// The per-request slope moves no step's mean: the spread and A0 are v2's
// fit, and the prompt's term is drawn about its own weighted mean, so every
// step's mean is v2's at any A0 and spread, with and without the measured
// shape.
func TestPerRequestSlope_HoldsEveryStepsMean(t *testing.T) {
	truth := tailTruth()
	steps := slopeSteps(t, truth, truth.Spread*truth.Beta/3, 0)
	for _, shape := range []bool{false, true} {
		base, bd, err := FitRankMixture(steps, RankMixtureOptions{MeasuredShape: shape})
		require.NoError(t, err)
		m, d, err := FitRankMixture(steps, RankMixtureOptions{MeasuredShape: shape, PerRequestSlope: true})
		require.NoError(t, err)
		assert.Equal(t, base.Spread, m.Spread, "shape %v: the spread is v2's fit", shape)
		assert.Equal(t, bd.FoldSpread, d.FoldSpread)
		assert.InDelta(t, base.A0, m.A0, 1e-9*math.Abs(base.A0)+1e-12, "shape %v: A0 holds v2's mean", shape)
		for _, st := range steps {
			bm, err := priceAll(base, st)
			require.NoError(t, err)
			sm, err := priceAll(m, st)
			require.NoError(t, err)
			assert.InDelta(t, bm[0], sm[0], 1e-9*bm[0], "shape %v: the step's mean is v2's at %s", shape, st.At)
		}
		dr, u := m.Draws(steps[0].Rate, steps[0].Computed, steps[0].Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		require.True(t, dr.SlopeOn)
		for _, c := range [][3]float64{{0, 0, 0}, {-0.5, 3e-5, 1e-5}, {1.2, 1e-6, 4e-5}} {
			plain := dr
			plain.SlopeOn, plain.ZShape = false, nil
			want, _ := plain.Stats(c[0], c[1])
			dr.Slope, dr.ShapeScale = c[2], 1.7
			got, _ := dr.Stats(c[0], c[1])
			assert.InDelta(t, want, got, 1e-9*math.Abs(want)+1e-12, "shape %v: a0 %g, sb %g, slope %g", shape, c[0], c[1], c[2])
		}
	}
}

// Negative control: where each request's prompt moves its TTFT at v2's own
// between-step slope, the relation reads that slope back, and the switch
// leaves v2's width; where the relation cannot be read, the slope is v2's
// and the fit says why.
func TestPerRequestSlope_KeepsV2sSlopeWhereTheStepsCarryIt(t *testing.T) {
	truth := tailTruth()
	steps := syntheticSteps(t, truth, 96)
	base, _, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	m, d, err := FitRankMixture(steps, RankMixtureOptions{PerRequestSlope: true})
	require.NoError(t, err)
	require.NotNil(t, d.PerRequestSlope)
	f := *d.PerRequestSlope
	assert.Empty(t, f.Off)
	assert.InEpsilon(t, f.Between, f.Slope, 0.15, "v2's slope read back")
	dw := make([]float64, 0, len(steps))
	for _, st := range steps {
		dw = append(dw, widthOf(t, m, st)-widthOf(t, base, st))
	}
	assert.InDelta(t, 0, medianOf(dw), 0.03, "the width is v2's")

	all := drawSteps(m, steps[:5])
	few := fitPerRequestSlope(steps[:5], all, f.Between)
	assert.Contains(t, few.Off, "under 8")
	assert.Equal(t, f.Between, few.Slope, "unread, v2's slope")
	zero := fitPerRequestSlope(steps, drawSteps(m, steps), 0)
	assert.Contains(t, zero.Off, "between-step prompt slope is 0")
}

// With the p90 closure the spread sets the level only, as with the measured
// shape: the window's own p90 is closed by the shape's scale on the
// per-request term, A0 is held at or above its measured floor, and the
// window's mean holds; with the measured shape too, the same.
func TestPerRequestSlope_ComposesWithTheP90Closure(t *testing.T) {
	truth := tailTruth()
	steps := slopeSteps(t, truth, truth.Spread*truth.Beta/3, 0)
	for i := range steps[:48] {
		steps[i].RouterP90 = steps[i].RouterMean + (steps[i].RouterP90-steps[i].RouterMean)*0.7
	}
	alone, ad, err := FitRankMixture(steps, RankMixtureOptions{PerRequestSlope: true})
	require.NoError(t, err)
	require.Greater(t, math.Abs(ad.FitP90-1), 0.01, "the premise: the window's own p90 is left off 1")
	for _, shape := range []bool{false, true} {
		m, d, err := FitRankMixture(steps, RankMixtureOptions{PerRequestSlope: true, FitP90Closure: true, MeasuredShape: shape})
		require.NoError(t, err)
		require.NotNil(t, d.Closure, "shape %v", shape)
		require.NotNil(t, d.PerRequestSlope)
		assert.True(t, m.PerRequestSlopeOn)
		assert.GreaterOrEqual(t, m.A0, d.Closure.A0Floor, "shape %v: A0 at or above its floor", shape)
		if !d.Closure.ScaleAtBound {
			assert.InDelta(t, 1, d.FitP90, 0.01, "shape %v: closed by the shape's scale", shape)
		}
		assert.NotEqual(t, 1.0, m.ShapeScale, "shape %v", shape)
		if !d.Closure.A0Floored {
			assert.Equal(t, alone.Spread, m.Spread, "shape %v: the spread is left as fitted", shape)
			assert.InDelta(t, 0, windowMeanResidual(t, m, steps), 1e-6, "shape %v: the window's mean holds", shape)
		}
		var r RankMixtureReport
		r.tail(m, d)
		assert.True(t, r.PerRequestSlope)
		assert.True(t, r.FitP90Closure)
		assert.Equal(t, m.ShapeScale, r.ShapeScale)
		assert.Contains(t, r.ShortFlags(), RankMixturePerRequestSlope)
	}
}

// slowStepsAt is syntheticSteps with the least loaded rank's measured TTFT
// raised by share times the router's mean: a slow pod the shares do not
// carry, as on production P/D, where the busiest pod is not the slow one.
func slowStepsAt(t *testing.T, share float64) []MixtureStep {
	t.Helper()
	steps := syntheticSteps(t, tailTruth(), 96)
	for i := range steps {
		last := len(steps[i].Ranks) - 1
		steps[i].Ranks[last].TTFT += share * steps[i].RouterMean
	}
	return steps
}

// The slowest pod moves only the priced quantiles: the fit is the pooled
// one, every step's mean is v2's, and its p90 and p95 are read over the
// model's slowest rank, raised to the excess the per-pod series measure.
func TestSlowestPod_ReadsTheQuantilesAtTheSlowestPod(t *testing.T) {
	steps := slowStepsAt(t, 0.3)
	base, _, err := FitRankMixture(steps, RankMixtureOptions{})
	require.NoError(t, err)
	m, d, err := FitRankMixture(steps, RankMixtureOptions{SlowestPod: true})
	require.NoError(t, err)
	require.NotNil(t, d.SlowestPod)
	assert.Empty(t, d.SlowestPod.Off)
	assert.True(t, m.SlowestPodOn)
	assert.Greater(t, m.SlowestPodExcess, 0.1, "the slow pod's excess read from the per-pod series")
	assert.Equal(t, base.Spread, m.Spread, "the fit is the pooled one")
	assert.Equal(t, base.A0, m.A0)
	for _, st := range steps {
		bd, u := base.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		dd, u := m.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		bm, bq := base.DrawStats(bd, 0.9, 0.95)
		sm, sq := m.DrawStats(dd, 0.9, 0.95)
		assert.Equal(t, bm, sm, "the step's mean is the pooled one at %s", st.At)
		mean, _ := m.DrawStats(dd)
		assert.Equal(t, bm, mean)
		assert.GreaterOrEqual(t, sq[0], bq[0]+m.SlowestPodExcess*bm*0.5, "p90 raised at %s", st.At)
		assert.Greater(t, sq[1], bq[1])
	}
	var r RankMixtureReport
	r.tail(m, d)
	assert.True(t, r.SlowestPod)
	assert.Equal(t, m.SlowestPodExcess, r.SlowestPodExcess)
	assert.Contains(t, r.ShortFlags(), RankMixtureSlowestPod)
}

// Negative control: where every pod is as fast as the pool, the excess is 0
// and the slowest rank of an even fleet reads the pooled quantiles; where
// the per-pod series are not read, the quantiles stay pooled and the fit
// says why.
func TestSlowestPod_LeavesAnEvenFleetPooled(t *testing.T) {
	truth := tailTruth()
	truth.Shares = []float64{0.25, 0.25, 0.25, 0.25}
	steps := syntheticSteps(t, truth, 96)
	m, d, err := FitRankMixture(steps, RankMixtureOptions{SlowestPod: true})
	require.NoError(t, err)
	require.NotNil(t, d.SlowestPod)
	assert.InDelta(t, 0, m.SlowestPodExcess, 1e-9, "no pod is slower than the pool")
	ratios := make([]float64, 0, len(steps))
	for _, st := range steps {
		dd, u := m.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		_, pooled := dd.Stats(m.A0, m.Spread*m.Beta, 0.9)
		_, slow := m.DrawStats(dd, 0.9)
		ratios = append(ratios, slow[0]/pooled[0])
	}
	assert.InDelta(t, 1, medianOf(ratios), 0.05, "an even fleet's slowest rank is the pool, but for draw noise")

	one := syntheticSteps(t, tailTruth(), 96)
	for i := range one {
		one[i].Ranks = one[i].Ranks[:1]
	}
	f := fitSlowestPod(one)
	assert.Contains(t, f.Off, "two ranks")
	assert.Zero(t, f.Excess)
}
