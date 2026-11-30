package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// G (RankMixtureOptions.StructuralLevel): v2 is fitted as with it off, and
// the structural TTFT beside it on the same window. At a step, the mean is
// the structural TTFT's level there and each quantile over the mean is
// v2's; a rate other than the step's own, or no step, is refused as the
// structural TTFT refuses it. The report carries the costs and the fit
// window's mean at the level, and every figure is flagged.
func TestStructuralLevel_MeanIsTheStructuralTTFTsTailIsV2s(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	o := RankMixtureOptions{StratifiedMoments: true, NoSpread: true}
	v2, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	fo := o
	fo.Structural = true
	f, _, err := FitRankMixture(steps, fo)
	require.NoError(t, err)
	o.StructuralLevel = true
	g, gd, err := FitRankMixture(steps, o)
	require.NoError(t, err)

	require.NotNil(t, g.StructuralLevel)
	assert.Nil(t, g.Structural, "v2's model, not the structural TTFT")
	own := g
	own.StructuralLevel = nil
	assert.Equal(t, v2, own, "v2's own fit is untouched")
	assert.Equal(t, f.Structural.Costs, g.StructuralLevel.Costs, "the structural TTFT's own costs")
	assert.InDelta(t, f.Structural.Fixed, g.StructuralLevel.Fixed, 1e-12)

	qs := []float64{0.5, 0.9, 0.95}
	for _, st := range steps[:8] {
		dv, u := v2.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mv, qv := v2.DrawStats(dv, qs...)
		df, u := f.AtStep(st).Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mf, _ := f.DrawStats(df)
		at := g.AtStep(st)
		dg, u := at.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mg, qg := at.DrawStats(dg, qs...)
		assert.InEpsilon(t, mf, mg, 1e-12, "the mean is the structural TTFT's at %s", st.At)
		assert.InDelta(t, st.RouterMean, mg, 1e-9, "the synthetic steps' level is their router mean")
		for i := range qs {
			assert.InEpsilon(t, qv[i]/mv, qg[i]/mg, 1e-12, "quantile %g over the mean is v2's at %s", qs[i], st.At)
		}
		require.NotEqual(t, mv, mg, "the level moved the mean, so the check above is not v2's figures read twice")
		_, u = at.Draws(1.5*st.Rate, st.Computed, st.Prompt, 2000)
		require.NotNil(t, u)
		assert.Contains(t, u.Error(), "own rate")
	}
	_, u := g.Draws(steps[0].Rate, steps[0].Computed, steps[0].Prompt, 2000)
	require.NotNil(t, u, "not priced at a step")

	r := RankMixtureReport{}
	r.tail(g, gd)
	require.NotNil(t, r.StructuralLevel)
	assert.Nil(t, r.Structural)
	assert.InDelta(t, 1, r.StructuralLevel.FitMean, 1e-9, "the fit window's mean at the level")
	assert.Equal(t, []Flag{RankMixtureStructuralLevel}, r.ShortFlags())
	assert.Contains(t, g.Assumed(), "structural TTFT's level")

	// The held-out folds score the mean at the level, not v2's.
	h := RankMixtureStructuralHeldOut(steps, o, 0.2)
	require.Positive(t, h.Steps)
	assert.InDelta(t, 1, h.MedianRatio, 1e-9, "the folds score the level")
	v2h := RankMixtureStructuralHeldOut(steps, RankMixtureOptions{StratifiedMoments: true, NoSpread: true}, 0.2)
	assert.Greater(t, math.Abs(v2h.MedianRatio-1), 1e-3, "v2's own folds do not read 1, so the check above reads the level")
}

// leveled moves a mean and its quantiles onto the level by one ratio, and
// leaves them as given without the level or a v2 mean to take the ratio to.
func TestStructuralLevel_LeveledKeepsEachQuantileOverTheMean(t *testing.T) {
	d := RankMixtureDraws{LevelOn: true, Level: 3}
	m, q := d.leveled(2, []float64{1, 4})
	assert.InDelta(t, 3, m, 1e-15)
	assert.InDeltaSlice(t, []float64{1.5, 6}, q, 1e-15)
	for _, bad := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		m, q = d.leveled(bad, []float64{1, 4})
		assert.Equal(t, []float64{1, 4}, q, "no ratio to %v", bad)
		if !math.IsNaN(bad) {
			assert.Equal(t, bad, m)
		}
	}
	d.LevelOn = false
	m, q = d.leveled(2, []float64{1, 4})
	assert.InDelta(t, 2, m, 0)
	assert.Equal(t, []float64{1, 4}, q, "off, v2's own")
}
