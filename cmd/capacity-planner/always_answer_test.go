package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// With --always-answer no rate question the planner refuses returns a
// refusal: every role's rate carries a figure and a band, flagged
// AnsweredRefusal and the reason it stands in for. Without it the same
// questions refuse, so the flag is what answers them.
func TestAlwaysAnswer_NoRateQuestionRefusesWithoutAFigureAndABand(t *testing.T) {
	q := func(extra ...string) []string {
		return slices.Concat([]string{"slo-to-rate", "--recording", olsSweep}, workedShape, extra, []string{"-o", "json"})
	}
	questions := map[string][]string{
		"TPOT below the floor":     q("--tpot", "2ms"),
		"TTFT with no V_P":         q("--tpot", "4ms", "--ttft", "200ms@p95"),
		"TTFT alone with no V_P":   q("--prefill", "2", "--decode", "1", "--ttft", "1s"),
		"TTFT below the floor":     q("--model", "model-02", "--prefill", "1", "--decode", "1", "--tpot", "4ms", "--assume-vp", "30000", "--assume-router-hop", "20ms", "--ttft", "190ms@p95"),
		"TTFT mean below the hop":  q("--model", "model-02", "--prefill", "4", "--decode", "1", "--assume-vp", "30000", "--assume-router-hop", "20ms", "--ttft", "10ms"),
		"TPOT and TTFT both below": q("--tpot", "2ms", "--ttft", "1ms"),
	}
	for name, args := range questions {
		out, code := runCmd(t, args...)
		require.Equal(t, 3, code, "%s refuses without the flag: %s", name, out)

		out, code = runCmd(t, slices.Concat(args, []string{"--always-answer"})...)
		require.Equal(t, 0, code, "%s: %s", name, out)
		w := decodeOutput(t, out)
		answered := 0
		for _, r := range w.Roles {
			rate := r.Results.Rate
			if rate == nil {
				continue
			}
			require.Nil(t, rate.Refused, "%s: role %s refused", name, r.Role)
			require.NotNil(t, rate.Answer, "%s: role %s", name, r.Role)
			require.NotNil(t, rate.Answer.Band, "%s: role %s has no band", name, r.Role)
			assert.GreaterOrEqual(t, rate.Answer.Value, 0.0)
			assert.LessOrEqual(t, rate.Answer.Band.Lo, rate.Answer.Value, "%s: role %s", name, r.Role)
			assert.GreaterOrEqual(t, rate.Answer.Band.Hi, rate.Answer.Value, "%s: role %s", name, r.Role)
			if slices.Contains(rate.Answer.Flags, string(whatif.AnsweredRefusal)) {
				answered++
				assert.True(t, slices.ContainsFunc(rate.Answer.Flags, func(f string) bool {
					return len(f) > len("Refused") && f[:len("Refused")] == "Refused"
				}), "%s: the reason it stands in for is a flag: %v", name, rate.Answer.Flags)
			}
		}
		assert.Positive(t, answered, "%s: some role stood in for a refusal", name)
	}
}

// A TTFT whose target is under the floor at this count answers 0, the safe
// edge: a sizer reading counts in turn moves on to a larger one.
func TestAlwaysAnswer_BelowTheFloorIsZero(t *testing.T) {
	out, code := runCmd(t, slices.Concat([]string{"slo-to-rate", "--recording", olsSweep}, workedShape,
		[]string{"--tpot", "2ms", "--always-answer", "-o", "json"})...)
	require.Equal(t, 0, code, out)
	w := decodeOutput(t, out)
	i := slices.IndexFunc(w.Roles, func(r wireRole) bool { return r.Role == "decode" })
	require.GreaterOrEqual(t, i, 0)
	a := w.Roles[i].Results.Rate.Answer
	require.NotNil(t, a)
	assert.Zero(t, a.Value)
	assert.Contains(t, a.Flags, string(whatif.SLOBelowFloor))
	assert.Contains(t, a.Flags, string(whatif.RefusedReason(whatif.TargetBelowFloor)))
}
