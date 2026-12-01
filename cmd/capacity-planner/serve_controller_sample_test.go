package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
)

// The replayed X and Y are counted as the recorded ones are: a figure is
// read only where the optimizer decided every counted variant, since a sum
// over the decided ones reads low; and an aggregated variant the plan
// names as decode is counted as decode.
func TestReplayedSample_APartialDecisionIsNoReading(t *testing.T) {
	in := domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{
		{VariantName: "decode-a", Role: domain.RoleDecode, CurrentReplicas: 2},
		{VariantName: "decode-b", Role: domain.RoleDecode, CurrentReplicas: 2},
	}}
	one := steadystate.ControllerReplayCycle{Decided: true, Variants: map[string]steadystate.ControllerReplayRole{
		"decode-a": {Role: domain.RoleDecode, Suggested: 3, Provided: 3},
	}}
	got := replayedSample(one, in, learnreplay.SeriesVariants{})
	assert.False(t, got.SuggestedRead, "one of two counted variants decided: no X")
	assert.False(t, got.ProvidedRead, "and no Y")
	assert.Zero(t, got.DecodeSuggested)

	both := one
	both.Variants = map[string]steadystate.ControllerReplayRole{
		"decode-a": {Role: domain.RoleDecode, Suggested: 3, Provided: 3},
		"decode-b": {Role: domain.RoleDecode, Suggested: 4, Provided: 2, Short: map[string]int{"quota": 2}},
	}
	got = replayedSample(both, in, learnreplay.SeriesVariants{})
	assert.True(t, got.SuggestedRead)
	assert.Equal(t, 7, got.DecodeSuggested)
	assert.Equal(t, 5, got.DecodeProvided)
	assert.Equal(t, map[string]int{"quota": 2}, got.DecodeShort)

	got = replayedSample(one, in, learnreplay.SeriesVariants{Decode: "decode-a"})
	assert.True(t, got.SuggestedRead, "the plan counts decode-a only, and it was decided")
	assert.Equal(t, 3, got.DecodeSuggested)

	agg := domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{{VariantName: "agg", Role: domain.RoleBoth, CurrentReplicas: 2}}}
	aggCycle := steadystate.ControllerReplayCycle{Decided: true, Variants: map[string]steadystate.ControllerReplayRole{
		"agg": {Role: domain.RoleDecode, Suggested: 5, Provided: 5},
	}}
	got = replayedSample(aggCycle, agg, learnreplay.SeriesVariants{Decode: "agg"})
	assert.True(t, got.SuggestedRead)
	assert.Equal(t, 5, got.DecodeSuggested, "an aggregated variant the plan names is counted as decode")

	assert.False(t, replayedSample(steadystate.ControllerReplayCycle{}, in, learnreplay.SeriesVariants{}).SuggestedRead,
		"an undecided cycle reads nothing")
}
