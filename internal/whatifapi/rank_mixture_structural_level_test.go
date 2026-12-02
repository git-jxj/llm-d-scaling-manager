package whatifapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// rmStepFigures is each step's rank-mixture TTFT figures (mean, p50, p90,
// p95, in backtestStats' order) where the model priced the step and did
// not refuse it, by the step's time.
func rmStepFigures(t *testing.T, r *BacktestResponse) map[time.Time][]float64 {
	t.Helper()
	out := map[time.Time][]float64{}
	for _, st := range r.Steps {
		if st.RankMixture == nil || st.RankMixture.Refused != "" || len(st.TTFT) != len(backtestStats) {
			continue
		}
		v := make([]float64, len(st.TTFT))
		ok := true
		for i, p := range st.TTFT {
			if p.Predicted.Value == nil || !strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) {
				ok = false
				break
			}
			v[i] = *p.Predicted.Value
		}
		if ok {
			out[st.Start] = v
		}
	}
	return out
}

// The structural TTFT's level with v2's shape: refused without v2 and with
// a switch that changes or replaces v2's shape, accepted with the slowest
// pod. Off, the answer has no trace of it. On, each step's mean is the
// structural TTFT's and each quantile over the mean is v2's, step by step;
// with the slowest pod, each quantile over the mean is the slowest pod's.
// Every TTFT it prices is flagged, and the report carries its costs.
func TestBacktest_RankMixtureStructuralLevel(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)
	v2 := string(whatif.QueueRankMixture)
	g := func(req BacktestRequest) BacktestRequest {
		req.TTFTModel, req.PrefillSlots, req.RankMixtureStructuralLevel = v2, 4, new(true)
		return req
	}
	for name, req := range map[string]BacktestRequest{
		"no model":          {RankMixtureStructuralLevel: new(true)},
		"variant":           {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureStructuralLevel: new(true)},
		"measured shape":    g(BacktestRequest{RankMixtureMeasuredShape: true}),
		"closure":           g(BacktestRequest{RankMixtureFitP90Closure: true}),
		"kv wait mean":      g(BacktestRequest{RankMixtureKVWaitMean: true}),
		"per-request slope": g(BacktestRequest{RankMixturePerRequestSlope: true}),
		"structural":        g(BacktestRequest{RankMixtureStructural: true}),
	} {
		_, err := backtestQuestionOf(fit, test, req, time.Time{}, "")
		require.Error(t, err, name)
		assert.True(t, IsInputError(err), "%s: %v", name, err)
		assert.Contains(t, err.Error(), "rankMixtureStructuralLevel", name)
	}
	for name, req := range map[string]BacktestRequest{
		"alone":   g(BacktestRequest{}),
		"slowest": g(BacktestRequest{RankMixtureSlowestPod: true}),
	} {
		_, err := backtestQuestionOf(fit, test, req, time.Time{}, "")
		require.NoError(t, err, name)
	}

	fit.mixture = withTokenRows(fit.mixture)
	test.mixture = withTokenRows(test.mixture)
	base := BacktestRequest{TTFTModel: v2, PrefillSlots: 4, RankMixtureStructuralLevel: new(false)}
	off := btRun(t, fit, test, base)
	b, err := json.Marshal(off)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "structuralLevel", "off, the answer has no trace of the structural level")
	assert.NotContains(t, string(b), string(whatif.RankMixtureStructuralLevel))

	fReq := base
	fReq.RankMixtureStructural = true
	f := btRun(t, fit, test, fReq)
	on := btRun(t, fit, test, g(BacktestRequest{}))
	require.NotNil(t, on.RankMixture)
	require.Empty(t, on.RankMixture.Abstained)
	assert.Nil(t, on.RankMixture.Structural, "v2's own fit, not the structural TTFT's")
	s := on.RankMixture.StructuralLevel
	require.NotNil(t, s)
	assert.Equal(t, off.RankMixture.Spread, on.RankMixture.Spread, "v2's fit is untouched")
	assert.Equal(t, off.RankMixture.A0, on.RankMixture.A0, "v2's fit is untouched")
	require.NotNil(t, f.RankMixture.Structural)
	assert.Equal(t, f.RankMixture.Structural.Uncached, s.Uncached, "the structural TTFT's own costs")
	assert.Equal(t, f.RankMixture.Structural.Fixed, s.Fixed)
	assert.Contains(t, strings.Join(on.Assumed, "; "), "--rank-mixture-structural-level")

	bf, ff, gf := rmStepFigures(t, off), rmStepFigures(t, f), rmStepFigures(t, on)
	both := 0
	for at, v := range gf {
		fv, okF := ff[at]
		bv, okB := bf[at]
		require.True(t, okF && okB, "a step G prices both price, at %s", at)
		assert.InEpsilon(t, fv[0], v[0], 1e-9, "the mean is the structural TTFT's at %s", at)
		for i := 1; i < len(v); i++ {
			assert.InEpsilon(t, bv[i]/bv[0], v[i]/v[0], 1e-9, "quantile %g over the mean is v2's at %s", backtestStats[i], at)
		}
		both++
	}
	assert.GreaterOrEqual(t, both, 10)
	for _, st := range on.Steps {
		for _, p := range st.TTFT {
			if p.Predicted.Value != nil && st.RankMixture != nil && st.RankMixture.Refused == "" &&
				strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) {
				assert.Contains(t, p.Predicted.Flags, string(whatif.RankMixtureStructuralLevel))
				assert.NotContains(t, p.Predicted.Flags, string(whatif.RankMixtureStructural))
			}
		}
	}

	eReq := base
	eReq.RankMixtureSlowestPod = true
	ef := rmStepFigures(t, btRun(t, fit, test, eReq))
	ge := rmStepFigures(t, btRun(t, fit, test, g(BacktestRequest{RankMixtureSlowestPod: true})))
	n := 0
	for at, v := range ge {
		ev, okE := ef[at]
		require.True(t, okE, "a step G+E prices E prices, at %s", at)
		assert.InEpsilon(t, ff[at][0], v[0], 1e-9, "with the slowest pod the mean is still the structural TTFT's at %s", at)
		for i := 1; i < len(v); i++ {
			assert.InEpsilon(t, ev[i]/ev[0], v[i]/v[0], 1e-9, "quantile %g over the mean is the slowest pod's at %s",
				backtestStats[i], at)
		}
		n++
	}
	assert.GreaterOrEqual(t, n, 10)
}

// On a test fleet with other prefill pods than the fit's, the structural
// level keeps the step's own mean but draws v2's shape at the rate scaled to
// the fit's pods, as v2 alone is priced: each quantile over the mean is v2's
// at that fleet, not v2's at the step's unscaled rate.
func TestBacktest_RankMixtureStructuralLevelScalesV2sRate(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	fit.mixture = withTokenRows(fit.mixture)
	idx := make([]int, len(fit.series))
	for i := range idx {
		idx[i] = i
	}
	v2 := BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4, RankMixtureStructuralLevel: new(false)}
	gReq := v2
	gReq.RankMixtureStructuralLevel = new(true)
	rv, steps, err := fitRankMixtureSteps(fit, idx, DefaultBacktestStep, 4, rankMixtureSwitchesOf(v2))
	require.NoError(t, err)
	rg, _, err := fitRankMixtureSteps(fit, idx, DefaultBacktestStep, 4, rankMixtureSwitchesOf(gReq))
	require.NoError(t, err)
	require.Positive(t, rv.fitPrefill)
	require.NotNil(t, rg.m.StructuralLevel)
	testPrefill := 2 * rv.fitPrefill
	n := 0
	for _, st := range steps {
		same, _, okSame := rg.priceStep(st, 60, rv.fitPrefill)
		vf, _, okV := rv.priceStep(st, 60, testPrefill)
		gf, _, okG := rg.priceStep(st, 60, testPrefill)
		if !okSame || !okV {
			continue
		}
		require.True(t, okG, "the level prices a step on another fleet where it prices it on the fit's, at %s", st.At)
		gv, vv := figureValues(t, gf), figureValues(t, vf)
		assert.InEpsilon(t, figureValues(t, same)[0], gv[0], 1e-12, "the mean is the step's own level, at any fleet: %s", st.At)
		for i := 1; i < len(gv); i++ {
			assert.InEpsilon(t, vv[i]/vv[0], gv[i]/gv[0], 1e-9, "quantile %g over the mean is v2's on the test fleet at %s",
				backtestStats[i], st.At)
		}
		n++
	}
	assert.GreaterOrEqual(t, n, 10)
}

// figureValues is the figures' values, each required present.
func figureValues(t *testing.T, figs []Figure) []float64 {
	t.Helper()
	out := make([]float64, len(figs))
	for i, f := range figs {
		require.NotNil(t, f.Value)
		out[i] = *f.Value
	}
	return out
}

// The structural TTFT's level is on by default for v2 (provisional: client
// CV): a request that names no value prices as one that asks for it, says
// so, and is flagged. It yields, not refused, to a tail switch that changes
// v2's shape, and v2's variant does not take it. Named false, the answer
// has no trace of it. On a fit window the structural TTFT cannot be fitted
// on, v2 prices alone, as with it off, and the answer says why. A test
// that fails if the default reverts to off.
func TestBacktest_RankMixtureStructuralLevelIsOnByDefault(t *testing.T) {
	assert.True(t, whatif.DefaultPlannerStructuralLevel, "the planner's default")
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)
	v2 := string(whatif.QueueRankMixture)

	bareDefault := btRun(t, fit, test, BacktestRequest{TTFTModel: v2, PrefillSlots: 4})
	bareOff := btRun(t, fit, test, BacktestRequest{TTFTModel: v2, PrefillSlots: 4, RankMixtureStructuralLevel: new(false)})
	require.NotNil(t, bareDefault.RankMixture)
	assert.Nil(t, bareDefault.RankMixture.StructuralLevel, "no cached tokens by tier: the level is not fitted")
	assert.Equal(t, rmStepFigures(t, bareOff), rmStepFigures(t, bareDefault), "v2 prices alone, as with the level off")
	assert.Contains(t, strings.Join(bareDefault.Assumed, "; "), "was not fitted")
	assert.NotContains(t, strings.Join(bareOff.Assumed, "; "), "was not fitted")

	fit.mixture = withTokenRows(fit.mixture)
	test.mixture = withTokenRows(test.mixture)
	asked := btRun(t, fit, test, BacktestRequest{TTFTModel: v2, PrefillSlots: 4, RankMixtureStructuralLevel: new(true)})
	def := btRun(t, fit, test, BacktestRequest{TTFTModel: v2, PrefillSlots: 4})
	off := btRun(t, fit, test, BacktestRequest{TTFTModel: v2, PrefillSlots: 4, RankMixtureStructuralLevel: new(false)})
	require.NotNil(t, def.RankMixture)
	require.NotNil(t, def.RankMixture.StructuralLevel, "on by default")
	assert.Equal(t, rmStepFigures(t, asked), rmStepFigures(t, def), "the default prices as asking for it")
	assert.NotEqual(t, rmStepFigures(t, off), rmStepFigures(t, def), "and not as with it off")
	assert.Contains(t, strings.Join(def.Assumed, "; "), "provisional: client CV")
	assert.Nil(t, off.RankMixture.StructuralLevel)
	assert.NotContains(t, strings.Join(off.Assumed, "; "), "structural")
	flagged := 0
	for _, st := range def.Steps {
		for _, p := range st.TTFT {
			if slices.Contains(p.Predicted.Flags, string(whatif.RankMixtureStructuralLevel)) {
				flagged++
			}
		}
	}
	assert.Positive(t, flagged, "every TTFT the level prices is flagged")

	for name, req := range map[string]BacktestRequest{
		"measured shape": {TTFTModel: v2, PrefillSlots: 4, RankMixtureMeasuredShape: true},
		"structural":     {TTFTModel: v2, PrefillSlots: 4, RankMixtureStructural: true},
		"variant":        {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4},
	} {
		on, byDefault := structuralLevelOf(req)
		assert.False(t, on || byDefault, name)
		_, err := backtestQuestionOf(fit, test, req, time.Time{}, "")
		assert.NoError(t, err, "%s: the default yields, it is not refused", name)
	}
	on, byDefault := structuralLevelOf(BacktestRequest{TTFTModel: v2, RankMixtureSlowestPod: true})
	assert.True(t, on && byDefault, "with the slowest pod it holds")
	on, byDefault = structuralLevelOf(BacktestRequest{TTFTModel: v2, RankMixtureStructuralLevel: new(true)})
	assert.True(t, on)
	assert.False(t, byDefault, "asked for, not by default")
}
