package whatifapi

import (
	"encoding/json"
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
		req.TTFTModel, req.PrefillSlots, req.RankMixtureStructuralLevel = v2, 4, true
		return req
	}
	for name, req := range map[string]BacktestRequest{
		"no model":          {RankMixtureStructuralLevel: true},
		"variant":           {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureStructuralLevel: true},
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
	base := BacktestRequest{TTFTModel: v2, PrefillSlots: 4}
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
