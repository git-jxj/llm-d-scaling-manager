package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// The planner lists the sequence axis and the aggregated prefill share off
// after their DEV score (issue llm-d-incubation/llm-d-scaling-manager#561):
// listed, so a caller can turn them on by name, and off in StateAt's replay
// unless the caller sets them; the controller's constructor keeps them off
// too (saturation.TestITLSequenceAxis_OffFromTheConstructor).
func TestPlannerSwitches_TheSequenceAxisIsListedOff(t *testing.T) {
	for _, name := range []string{saturation.SwitchITLSequenceAxis, saturation.SwitchITLAggregatedPrefillShare} {
		on, set := PlannerSwitches()[PackageSaturation][name]
		assert.True(t, set && !on, name)
		assert.False(t, withPlannerSwitches(nil)[PackageSaturation][name], name)
	}
}

// A steady reading keeps its sequences, its fill and its ITL per accepted
// token; an aggregated one keeps its prompt tokens a second and its prefill
// cost a computed token, and a P/D decode one keeps neither.
func TestNoteSequences_KeepsThePerTokenITLAndTheAggregatedPrefill(t *testing.T) {
	l := newLineSamples()
	rm := func(variant string, n float64) domain.ReplicaMetrics {
		step := 0.012 + 0.0004*n
		return domain.ReplicaMetrics{VariantName: variant, AvgITL: step, AvgITLKnown: true, GenerationTokenRate: 2 * n / step,
			GenerationTokenRateKnown: true, SpecAcceptedPerStep: 1, SpecAcceptedPerStepKnown: true,
			PrefillComputedTokenRate: 4000, PrefillComputedTokenRateKnown: true, RequestRate: 2, RequestRateKnown: true,
			AvgPrefillTime: 0.08, AvgPrefillTimeKnown: true}
	}
	for _, n := range []float64{2, 3, 5, 7, 9, 13, 17, 25, 33, 49} {
		for range 12 {
			l.noteSequences(rm("agg", n), domain.RoleBoth, 0.01, 0)
			l.noteSequences(rm("dec", n), domain.RoleDecode, 0.01, 0)
		}
	}
	agg, dec := l.sequenceLineOf("agg", true, false), l.sequenceLineOf("dec", true, false)
	require.Positive(t, agg.Groups)
	// n is the token rate times the step over the 1 + 1 tokens a step emits,
	// and the ITL a token half the step.
	require.True(t, agg.Identified(), agg.Why)
	assert.InDelta(t, 2.5, agg.FromSequences, 1e-9, "the mean n of the group of 2 and 3")
	assert.InDelta(t, 0.0002, agg.Line.A, 1e-12)
	assert.InDelta(t, 0.006, agg.Line.B, 1e-12)
	assert.InDelta(t, 0.08/2000, agg.PrefillSecPerToken, 1e-12, "80 ms over 2000 computed tokens a request")
	assert.Zero(t, dec.PrefillSecPerToken, "a P/D decode keeps no prefill")
	assert.Zero(t, l.sequenceLineOf("agg", false, false), "off reads nothing")
}
