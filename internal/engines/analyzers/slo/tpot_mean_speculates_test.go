package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The analyzer's keeper withholds a speculating engine's row with no
// accepted-drafts counter, as the planner's does: whether the variant
// speculates is read from the store's engine params, under no switch of its
// own. A variant whose engine does not speculate keeps the row as read.
func TestTPOTBelowBand_ASpeculatingRowWithNoCounterIsNotKept(t *testing.T) {
	kept := func(params *capacity.EngineParams) int {
		t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
		clk := clocktesting.NewFakePassiveClock(t0)
		store := capacity.NewStore()
		store.Update("ns", "m", "d1", capacity.Record{EngineParams: params}, t0)
		a := New(nil, store).WithClock(clk).WithModelRefits(365*24*time.Hour, false)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTBelowBand: true}))
		in, router := modelInputsCycle()
		in.Config = &config.ScalingPolicy{}
		in.ReplicaMetrics[1].KvUsageInstant, in.ReplicaMetrics[1].KvUsageInstantKnown = 0.04, true
		require.False(t, in.ReplicaMetrics[1].SpecAcceptedPerStepKnown, "premise: no counter")
		for i := range 30 {
			clk.SetTime(t0.Add(time.Duration(i) * 15 * time.Second))
			a.beginCycle()
			a.ObserveModelInputs(in, router)
		}
		w := a.models[reportModel("ns", "m")]
		require.NotNil(t, w)
		r, _ := w.below.Evidence("d1").BelowBand()
		return len(r)
	}
	assert.Positive(t, kept(&capacity.EngineParams{Engine: inferenceengine.EngineVLLM}), "no speculation: kept as read")
	assert.Zero(t, kept(&capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
		SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}), "speculating with no counter: withheld")
}
