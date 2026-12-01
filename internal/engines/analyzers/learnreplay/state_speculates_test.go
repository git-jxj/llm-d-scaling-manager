package learnreplay

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// A speculating engine's row below the band with no accepted-drafts counter
// is not kept: its step time says nothing of its tokens, and the line
// withholds it too. lines.note reads whether a variant speculates from the
// store's engine params (itlStepsFor), under no switch; a variant with no
// record, or one that does not speculate, keeps the row as read.
func TestLineSamplesNote_ASpeculatingRowWithNoCounterIsNotKept(t *testing.T) {
	in := repeated(12, fitRowInput(0.05, 210))
	read := func(params *capacity.EngineParams) int {
		store := capacity.NewStore()
		if params != nil {
			store.Update(in[0].Namespace, in[0].ModelID, "v", capacity.Record{EngineParams: params}, lineT0)
		}
		l := newLineSamples()
		for i, c := range in {
			l.steps = itlStepsFor(store, c)
			l.note(c, i+1, lineT0.Add(time.Duration(i)*15*time.Second), nil, nil)
		}
		readings, _ := l.below.Evidence("v").BelowBand()
		return len(readings)
	}
	require.False(t, in[0].ReplicaMetrics[0].SpecAcceptedPerStepKnown, "premise: no counter")
	assert.NotZero(t, read(nil), "no record: kept as read")
	assert.NotZero(t, read(&capacity.EngineParams{Engine: inferenceengine.EngineVLLM}), "no speculation: kept as read")
	assert.Zero(t, read(&capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
		SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}), "speculating with no counter: withheld")
}

// The keeper takes the step the saturation line reads (EngineParams.ITLStep):
// an SGLang row is per token already and is kept as read, a counter beside it
// or not, where a vLLM row with the same counter is divided by 1 + it.
func TestLineSamplesNote_APerTokenEngineIsReadAsItIs(t *testing.T) {
	row := fitRowInput(0.05, 210)
	row.ReplicaMetrics[0].SpecAcceptedPerStep, row.ReplicaMetrics[0].SpecAcceptedPerStepKnown = 1, true
	in := repeated(12, row)
	floor := func(engine inferenceengine.Engine) float64 {
		store := capacity.NewStore()
		store.Update(in[0].Namespace, in[0].ModelID, "v", capacity.Record{EngineParams: &capacity.EngineParams{Engine: engine}}, lineT0)
		l := newLineSamples()
		for i, c := range in {
			l.steps = itlStepsFor(store, c)
			l.note(c, i+1, lineT0.Add(time.Duration(i)*15*time.Second), nil, nil)
		}
		readings, _ := l.below.Evidence("v").BelowBand()
		require.NotEmpty(t, readings, "premise: kept")
		return readings[0].ITLSec
	}
	raw := row.ReplicaMetrics[0].AvgITL
	assert.InDelta(t, raw, floor(inferenceengine.EngineSGLang), 1e-12, "SGLang: as read")
	assert.InDelta(t, raw/2, floor(inferenceengine.EngineVLLM), 1e-12, "vLLM: per token")
}
