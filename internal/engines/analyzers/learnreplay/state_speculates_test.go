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
// store's engine params (speculatesFor), under no switch; a variant with no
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
			l.speculates = speculatesFor(store, c)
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
