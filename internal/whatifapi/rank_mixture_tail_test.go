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

// v2's tail switches: each is refused without v2, and with it off the answer
// carries no trace of them. On, each says what it did in the assumed lines
// and the report, flags every TTFT the model prices, and the measured shape
// moves no mean the model prices.
func TestBacktest_RankMixtureTailSwitches(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)

	for name, req := range map[string]BacktestRequest{
		"shape, no model":   {RankMixtureMeasuredShape: true},
		"closure, no model": {RankMixtureFitP90Closure: true},
		"shape, variant":    {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureMeasuredShape: true},
		"closure, variant":  {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureFitP90Closure: true},
		"kv mean, no model": {RankMixtureKVWaitMean: true},
		"kv mean, variant":  {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureKVWaitMean: true},
		"slope, no model":   {RankMixturePerRequestSlope: true},
		"slope, variant":    {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixturePerRequestSlope: true},
		"slowest, no model": {RankMixtureSlowestPod: true},
		"slowest, variant":  {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureSlowestPod: true},
	} {
		_, err := backtestQuestionOf(fit, test, req, time.Time{}, "")
		require.Error(t, err, name)
		assert.True(t, IsInputError(err), "%s: %v", name, err)
		assert.Contains(t, err.Error(), string(whatif.QueueRankMixture), name)
	}

	base := BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4, RankMixtureStructuralLevel: new(false)}
	off := btRun(t, fit, test, base)
	require.NotNil(t, off.RankMixture)
	require.Empty(t, off.RankMixture.Abstained)
	b, err := json.Marshal(off)
	require.NoError(t, err)
	for _, k := range []string{"measuredShape", "shapeScale", "fitP90Closure", "fitP90Before", "a0Floor", "kvWaitMean",
		"perRequestSlope", "slowestPod", string(whatif.RankMixturePerRequestSlope), string(whatif.RankMixtureSlowestPod),
		string(whatif.RankMixtureMeasuredShape), string(whatif.RankMixtureFitP90Closed), string(whatif.RankMixtureKVWaitMean)} {
		assert.NotContains(t, string(b), k, "off, the answer has no trace of the tail switches")
	}

	req := base
	req.RankMixtureMeasuredShape = true
	shaped := btRun(t, fit, test, req)
	require.Empty(t, shaped.RankMixture.Abstained)
	assert.True(t, shaped.RankMixture.MeasuredShape)
	assert.Equal(t, 1.0, shaped.RankMixture.ShapeScale)
	assert.Equal(t, off.RankMixture.Spread, shaped.RankMixture.Spread)
	assert.InDelta(t, off.RankMixture.A0, shaped.RankMixture.A0, 1e-9)
	assert.Contains(t, strings.Join(shaped.Assumed, "; "), "--rank-mixture-measured-shape")
	means := 0
	for i, st := range shaped.Steps {
		for j, p := range st.TTFT {
			if p.Predicted.Value == nil || !strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) {
				continue
			}
			assert.Contains(t, p.Predicted.Flags, string(whatif.RankMixtureMeasuredShape))
			if p.Statistic == "mean" {
				ov := off.Steps[i].TTFT[j].Predicted.Value
				require.NotNil(t, ov)
				assert.InEpsilon(t, *ov, *p.Predicted.Value, 1e-6, "step %d: the mean is v2's", i)
				means++
			}
		}
	}
	assert.GreaterOrEqual(t, means, 10)

	req = base
	req.RankMixtureFitP90Closure = true
	closed := btRun(t, fit, test, req)
	require.Empty(t, closed.RankMixture.Abstained)
	assert.True(t, closed.RankMixture.FitP90Closure)
	assert.Equal(t, off.RankMixture.FitP90, closed.RankMixture.FitP90Before)
	assert.Contains(t, strings.Join(closed.Assumed, "; "), "--rank-mixture-fit-p90-closure")
	flagged := 0
	for _, st := range closed.Steps {
		for _, p := range st.TTFT {
			if p.Predicted.Value != nil && strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) {
				assert.Contains(t, p.Predicted.Flags, string(whatif.RankMixtureFitP90Closed))
				flagged++
			}
		}
	}
	assert.Greater(t, flagged, 20)

	req = base
	req.RankMixtureKVWaitMean = true
	kv := btRun(t, fit, test, req)
	require.Empty(t, kv.RankMixture.Abstained)
	assert.True(t, kv.RankMixture.KVWaitMean)
	require.NotNil(t, kv.RankMixture.KV)
	assert.Contains(t, strings.Join(kv.Assumed, "; "), "--rank-mixture-kv-wait-mean")
	flagged = 0
	for _, st := range kv.Steps {
		for _, p := range st.TTFT {
			if p.Predicted.Value != nil && strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) {
				assert.Contains(t, p.Predicted.Flags, string(whatif.RankMixtureKVWaitMean))
				flagged++
			}
		}
	}
	assert.Greater(t, flagged, 20)
	// The per-request slope and the slowest pod: each step's mean is v2's,
	// every TTFT the model prices is flagged, and the assumed lines say so.
	for _, c := range []struct {
		flag, line string
		set        func(*BacktestRequest)
		on         func(*RankMixtureReport) bool
	}{
		{string(whatif.RankMixturePerRequestSlope), "--rank-mixture-per-request-slope",
			func(r *BacktestRequest) { r.RankMixturePerRequestSlope = true }, func(r *RankMixtureReport) bool { return r.PerRequestSlope }},
		{string(whatif.RankMixtureSlowestPod), "--rank-mixture-slowest-pod",
			func(r *BacktestRequest) { r.RankMixtureSlowestPod = true }, func(r *RankMixtureReport) bool { return r.SlowestPod || r.SlowestPodOff != "" }},
	} {
		req := base
		c.set(&req)
		got := btRun(t, fit, test, req)
		require.Empty(t, got.RankMixture.Abstained, c.flag)
		assert.True(t, c.on(got.RankMixture), c.flag)
		assert.Contains(t, strings.Join(got.Assumed, "; "), c.line)
		assert.Equal(t, off.RankMixture.Spread, got.RankMixture.Spread, c.flag)
		means := 0
		for i, st := range got.Steps {
			for j, p := range st.TTFT {
				if p.Predicted.Value == nil || !strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) {
					continue
				}
				if c.on(got.RankMixture) && (c.flag != string(whatif.RankMixtureSlowestPod) || got.RankMixture.SlowestPod) {
					assert.Contains(t, p.Predicted.Flags, c.flag)
				}
				if p.Statistic == statisticMean {
					ov := off.Steps[i].TTFT[j].Predicted.Value
					require.NotNil(t, ov)
					assert.InEpsilon(t, *ov, *p.Predicted.Value, 1e-6, "%s step %d: the mean is v2's", c.flag, i)
					means++
				}
			}
		}
		assert.GreaterOrEqual(t, means, 10, c.flag)
	}
}

// The table's fallback fits the variant or the aggregated model without
// v2's tail switches, which neither takes (an aggregated fallback with the
// KV-wait mean on flagged every figure RankMixtureKVWaitMean for a fit it
// never ran), and without the variant's modes; a fallback to v2 keeps them.
func TestRankMixtureSwitches_FallbackDropsTheTailSwitches(t *testing.T) {
	sw := rankMixtureSwitches{stratified: true, kvHold: true, remainderSpread: true, remainderServer: true,
		measuredShape: true, fitP90Closure: true, kvWaitMean: true, perRequestSlope: true, slowestPod: true,
		structural: true, structuralLevel: true, identSpread: true}
	for _, f := range []whatif.QueueModel{whatif.QueueRankMixtureNLLine, whatif.QueueRankMixtureAgg} {
		fw := sw.fallback(string(f))
		assert.Equal(t, f == whatif.QueueRankMixtureNLLine, fw.nlLine, f)
		assert.Equal(t, f == whatif.QueueRankMixtureAgg, fw.agg, f)
		tail := fw.shared()
		assert.False(t, tail.MeasuredShape || tail.FitP90Closure || tail.KVWaitMean || tail.PerRequestSlope || tail.SlowestPod ||
			tail.Structural || tail.StructuralLevel, "%s takes no tail switch: %+v", f, tail)
		assert.False(t, fw.kvHold || fw.remainderSpread || fw.remainderServer, f)
		assert.True(t, fw.stratified && fw.identSpread, "%s keeps what is not v2's tail", f)
	}
	fw := sw.fallback(string(whatif.QueueRankMixture))
	assert.True(t, fw.measuredShape && fw.structuralLevel, "a fallback to v2 keeps its tail switches")
}
