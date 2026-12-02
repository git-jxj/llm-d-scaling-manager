package main

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The served sources replay the controller over a recording, cycle by
// cycle, with either switch set, X and Y read on every decided cycle; a
// source that is no recording is refused.
func TestServeController_ReplaysARecordingWithEitherSet(t *testing.T) {
	src := &servedSources{warn: io.Discard, recordings: filepath.Dir(threePods)}
	req := whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: filepath.Base(threePods)}}
	for _, set := range whatifapi.ControllerSwitchSets {
		st, err := src.ReplayController(context.Background(), req, set)
		require.NoError(t, err, set)
		n, decided, warm := 0, 0, 0
		var last whatifapi.ReplayedCycle
		for {
			c, ok, err := st.Next(context.Background())
			require.NoError(t, err, set)
			if !ok {
				break
			}
			n++
			assert.Equal(t, n, c.Cycle)
			if c.Controller.ProvidedRead {
				decided++
				assert.GreaterOrEqual(t, c.Controller.DecodeSuggested, c.Controller.DecodeProvided, "X is at least Y")
			}
			if c.WarmUp {
				warm++
			}
			last = c
		}
		require.NoError(t, st.Close())
		t.Logf("%s: %d cycles, %d decided, %d warm-up; last decode X/Y %d/%d", set, n, decided, warm,
			last.Controller.DecodeSuggested, last.Controller.DecodeProvided)
		assert.Positive(t, n)
		assert.Positive(t, decided, "the replayed controller decided the model")
	}
	_, err := src.ReplayController(context.Background(), whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus}}, whatifapi.ControllerAsShipped)
	assert.Error(t, err)
}

// A cycle is replayed unbounded where a variant of its model carries no
// ScaledObject ceiling: a capture that saw no HPA of it. A floor alone of 1
// is not kept, so a variant with a ceiling and no floor is bounded.
func TestServeController_UnboundedWhereAVariantHasNoCeiling(t *testing.T) {
	five := 5
	assert.False(t, unbounded(domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{{VariantName: "d", MaxReplicas: &five}}}))
	assert.True(t, unbounded(domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{
		{VariantName: "d", MaxReplicas: &five}, {VariantName: "p"}}}))
}
