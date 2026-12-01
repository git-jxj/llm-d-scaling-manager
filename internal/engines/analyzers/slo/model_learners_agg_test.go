package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The controller fits no aggregated model (whatif.QueueRankMixtureAgg, the
// planner's --experimental-ttft=v2agg): no slo switch turns it on, and a
// window of aggregated pods (the both role) gives the TTFT learner no fit,
// even where the both-role variant is handed to it as the prefill variant.
// Carrying the model to the controller is tracked under #169.
func TestModelLearners_TheAggregatedModelIsOff(t *testing.T) {
	assert.False(t, modelMixtureSwitches.Agg)
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	// Every switch but the window kept as steps (SwitchV2WindowEvidence),
	// whose refit fits the steps without the cycles' fit core the test
	// hooks; that path is held below, on the steps of the same window.
	every := map[string]bool{}
	for _, name := range ReplaySwitchNames() {
		every[name] = name != SwitchV2WindowEvidence
	}
	for _, sws := range []map[string]bool{nil, every} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false)
		asked := emptyGateFits(a)
		require.NoError(t, a.SetSwitchesForReplay(sws))
		assert.False(t, a.mixtureSwitches().Agg, "switches %v", sws)
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked)
		for _, sw := range *asked {
			assert.False(t, sw.Agg, "switches %v", sws)
			assert.NotEqual(t, whatif.QueueRankMixtureAgg, sw.Model(), "switches %v", sws)
		}
	}

	row := domain.ReplicaMetrics{PodName: "a", VariantName: "agg", RequestRate: 2, RequestRateKnown: true, AvgPrefillTime: 0.2,
		AvgPrefillTimeKnown: true, AvgQueueTime: 0.01, AvgQueueTimeKnown: true, AvgTTFT: 0.3, AvgTTFTKnown: true, AvgInputTokens: 900,
		PrefillComputedTokenRate: 1200, PrefillComputedTokenRateKnown: true, AvgITL: 0.025, AvgITLKnown: true, KvUsageMean: 0.4,
		KvUsageMeanKnown: true, GenerationTokenRate: 500, GenerationTokenRateKnown: true, AvgOutputTokens: 250, EngineRanks: 1,
		Ready: true, ComputedTokensBuckets: []domain.LengthBucket{{UpperBound: 1000, Rate: 2}}}
	in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: 2, ReplicaMetrics: []domain.ReplicaMetrics{row},
		VariantStates: []domain.VariantReplicaState{{VariantName: "agg", Role: domain.RoleBoth}}}
	router := &domain.RouterLatency{WindowSeconds: 60, TTFTBuckets: []domain.LatencyBucket{{UpperBound: 0.5, Rate: 1.8},
		{UpperBound: 2, Rate: 2}, {UpperBound: math.Inf(1), Rate: 2}}, TTFTSumRate: 0.6, TTFTCountRate: 2}
	cycles := make([]whatif.FitCycle, 0, 240)
	for i := range 240 {
		cycles = append(cycles, whatif.FitCycleOf(in, router, t0.Add(time.Duration(i)*15*time.Second), "", "agg"))
	}
	require.True(t, cycles[0].Mixture.Aggregated, "the window is an aggregated fleet's")
	tt, _, _ := New(nil, nil).fitModel("ns", "m", "agg", "", cycles, nil, false, nil)
	assert.Contains(t, tt.Abstained(), "aggregated fleet", "the learner's v2 does not fit an aggregated fleet")
	// The window kept as steps (SwitchV2WindowEvidence), and as its evidence
	// restores it, refuses it the same.
	steps := whatif.FitStepsOf(cycles, ModelStep)
	for i := range steps {
		steps[i] = whatif.KeptFitStep(steps[i])
	}
	tt, _, _ = New(nil, nil).fitModel("ns", "m", "agg", "", nil, steps, true, nil)
	assert.Contains(t, tt.Abstained(), "aggregated fleet", "the learner's v2 does not fit an aggregated fleet's steps")
}
