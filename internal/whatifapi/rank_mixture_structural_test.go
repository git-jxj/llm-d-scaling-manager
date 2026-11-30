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

// withTokenRows is cycles with eight prefill pods' token rows on each: each
// pod's tokens spread about the cycle's own, its engine TTFT less queue a
// fixed part plus a cost for each tier.
func withTokenRows(cycles []whatif.MixtureCycle) []whatif.MixtureCycle {
	for i := range cycles {
		c := &cycles[i]
		var rate float64
		for _, r := range c.Ranks {
			rate += r.Rate
		}
		for p := range 8 {
			f := float64((i*7+p*3)%11)/10 - 0.5
			g := float64((i*5+p*7)%13)/12 - 0.5
			h := float64((i*3+p*5)%9)/8 - 0.5
			r := whatif.TokenRow{Rate: rate / 8, Uncached: 1500 * (1 + 1.6*f), Device: 6000 * (1 + 1.6*g), Host: 2000 * (1 + 1.6*h)}
			r.Engine = 0.2 + 40e-6*r.Uncached + 4e-6*r.Device + 12e-6*r.Host
			c.TokenRows = append(c.TokenRows, r)
		}
	}
	return cycles
}

// The structural TTFT: refused without v2 and with a switch that changes a
// part it replaces, accepted with the p90 closure and the slowest pod. Off,
// the answer has no trace of it. On a recording whose pods hold no cached
// tokens by tier the model abstains and says why; on one that holds them
// it prices, reports each cost, and flags every TTFT it prices.
func TestBacktest_RankMixtureStructural(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)
	v2 := string(whatif.QueueRankMixture)
	for name, req := range map[string]BacktestRequest{
		"no model":          {RankMixtureStructural: true},
		"variant":           {TTFTModel: string(whatif.QueueRankMixtureNLLine), PrefillSlots: 4, RankMixtureStructural: true},
		"measured shape":    {TTFTModel: v2, PrefillSlots: 4, RankMixtureStructural: true, RankMixtureMeasuredShape: true},
		"kv wait mean":      {TTFTModel: v2, PrefillSlots: 4, RankMixtureStructural: true, RankMixtureKVWaitMean: true},
		"per-request slope": {TTFTModel: v2, PrefillSlots: 4, RankMixtureStructural: true, RankMixturePerRequestSlope: true},
	} {
		_, err := backtestQuestionOf(fit, test, req, time.Time{}, "")
		require.Error(t, err, name)
		assert.True(t, IsInputError(err), "%s: %v", name, err)
		assert.Contains(t, err.Error(), "rankMixtureStructural", name)
	}
	for name, req := range map[string]BacktestRequest{
		"closure": {TTFTModel: v2, PrefillSlots: 4, RankMixtureStructural: true, RankMixtureFitP90Closure: true},
		"slowest": {TTFTModel: v2, PrefillSlots: 4, RankMixtureStructural: true, RankMixtureSlowestPod: true},
	} {
		_, err := backtestQuestionOf(fit, test, req, time.Time{}, "")
		require.NoError(t, err, name)
	}

	base := BacktestRequest{TTFTModel: v2, PrefillSlots: 4, RankMixtureStructuralLevel: new(false)}
	off := btRun(t, fit, test, base)
	b, err := json.Marshal(off)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "structural", "off, the answer has no trace of the structural TTFT")
	assert.NotContains(t, string(b), string(whatif.RankMixtureStructural))

	req := base
	req.RankMixtureStructural = true
	bare := btRun(t, fit, test, req)
	require.NotNil(t, bare.RankMixture)
	assert.Contains(t, bare.RankMixture.Abstained, "cached tokens by tier", "no pod row: the model abstains, and says why")

	fit.mixture = withTokenRows(fit.mixture)
	test.mixture = withTokenRows(test.mixture)
	on := btRun(t, fit, test, req)
	require.NotNil(t, on.RankMixture)
	require.Empty(t, on.RankMixture.Abstained)
	s := on.RankMixture.Structural
	require.NotNil(t, s)
	assert.Equal(t, "measured", on.RankMixture.Queue)
	for _, c := range []whatif.RankMixtureTokenCost{s.Uncached, s.DeviceCached, s.HostCached} {
		assert.True(t, c.Fitted, "%+v", c)
		assert.GreaterOrEqual(t, c.NEff, whatif.MinStructuralNEff)
	}
	assert.InEpsilon(t, 40e-6, s.Uncached.Cost, 1e-6)
	assert.InEpsilon(t, 12e-6, s.HostCached.Cost, 1e-6)
	assert.Contains(t, strings.Join(on.Assumed, "; "), "--rank-mixture-structural")
	flagged := 0
	for _, st := range on.Steps {
		for _, p := range st.TTFT {
			if p.Predicted.Value != nil && strings.Contains(strings.Join(p.Predicted.Flags, ","), string(whatif.RankMixtureTTFT)) &&
				st.RankMixture != nil && st.RankMixture.Refused == "" {
				assert.Contains(t, p.Predicted.Flags, string(whatif.RankMixtureStructural))
				flagged++
			}
		}
	}
	assert.Greater(t, flagged, 20)
}
