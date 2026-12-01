package saturation

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The served rule for a key with no derived figure: past MaxRatio over the
// measurement it yields to what was served; under it, with a derived figure
// (measuredYield's), or on a reading that is no number it does not.
func TestServedOverMeasured_YieldsPastTheRatioWithNoDerived(t *testing.T) {
	tune := defaultTuning
	maxR := tune.MuChoice.MaxRatio
	require.Greater(t, maxR, 1.0, "premise: the ratio is a band above the measurement")
	low := throughputReading{rate: 1}

	got, ok := servedOverMeasured(whatif.DerivedMu{}, low, 1.01*maxR, tune)
	assert.True(t, ok, "served past the ratio, no derived figure: the measurement yields")
	assert.InDelta(t, 1.01*maxR, got, 1e-12)

	_, ok = servedOverMeasured(whatif.DerivedMu{}, low, 0.99*maxR, tune)
	assert.False(t, ok, "under the ratio the measurement prices")
	_, ok = servedOverMeasured(whatif.DerivedMu{OK: true, Rate: 2}, low, 10*maxR, tune)
	assert.False(t, ok, "a derived figure is measuredYield's to give way to")

	for _, bad := range []float64{math.NaN(), math.Inf(1), 0, -1} {
		_, ok = servedOverMeasured(whatif.DerivedMu{}, low, bad, tune)
		assert.False(t, ok, "served %v is no rate to yield to", bad)
		_, ok = servedOverMeasured(whatif.DerivedMu{}, throughputReading{rate: bad}, 10*maxR, tune)
		assert.False(t, ok, "a measurement of %v is no window", bad)
	}
}

// Through Analyze: prefill learns mu at 3.2 req/s while its pods are full
// and queued, then the same pods serve 8 req/s unqueued and under the KV
// line, so no sample displaces the window. Prefill has no derived figure,
// so before this rule nothing guarded the window and mu stayed at 3.2
// against pods each completing 8.
func TestServedOverMeasured_PrefillThroughAnalyze(t *testing.T) {
	const served = 8.0
	h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 2, GPUsPerReplica: 1},
	}
	mu := func(rows []domain.ReplicaMetrics, cycles int) float64 {
		var res *domain.AnalyzerResult
		for range cycles {
			var err error
			res, err = h.a.Analyze(h.ctx, makeAnalyzerInput(rows, states))
			require.NoError(t, err)
			h.clock = h.clock.Add(15 * time.Second)
		}
		for _, vc := range res.VariantCapacities {
			if vc.VariantName == "prefill" && vc.ServiceRate != nil {
				return vc.ServiceRate.Rate
			}
		}
		return 0
	}
	require.InEpsilon(t, muRequests, mu(muComputedHitRows(), 20), 1e-6, "premise: the window learned 3.2 req/s")

	faster := muComputedHitRows()
	for i := range faster {
		if faster[i].VariantName != "prefill" {
			continue
		}
		faster[i].QueueLength = 0
		faster[i].TokensInUse = 40_000
		faster[i].KvCacheUsage = 0.25
		faster[i].RequestRate = served
		faster[i].PrefillComputedTokenRate = served * muComputed
	}
	got := mu(faster, 4)
	t.Logf("prefill mu after the pods serve %.1f unqueued: %.3f", served, got)
	assert.InEpsilon(t, served, got, 1e-6, "mu yields to what a pod serves, past the ratio over the window")
}
