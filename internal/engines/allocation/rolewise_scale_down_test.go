package allocation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// growingPrefillRequest is the client day's 10:49 cycle in miniature: prefill
// at 5 asks for one more replica, while decode at 11 has spare for 7, each
// replica priced at 10,000 tokens. roleWise is the request's
// RoleWiseScaleDown (saturation.SwitchRoleWiseScaleDown).
func growingPrefillRequest(roleWise bool) ModelScalingRequest {
	r := &satEntryFixture{
		ModelID:          "m",
		Namespace:        "ns",
		RequiredCapacity: 10000,
		SpareCapacity:    70000,
		VariantCapacities: []vcFixture{
			{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H200", Cost: 8, ReplicaCount: 5, PerReplicaCapacity: 10000},
			{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H200", Cost: 1, ReplicaCount: 11, PerReplicaCapacity: 10000},
		},
		RoleCapacities: map[string]domain.RoleCapacity{
			domain.RolePrefill: {Role: domain.RolePrefill, RequiredCapacity: 10000},
			domain.RoleDecode:  {Role: domain.RoleDecode, SpareCapacity: 70000},
		},
	}
	return withSatEntry(r, ModelScalingRequest{
		ModelID: "m", Namespace: "ns", Disaggregated: true, RoleWiseScaleDown: roleWise,
		VariantStates: []domain.VariantReplicaState{
			{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H200", CurrentReplicas: 5, GPUsPerReplica: 1},
			{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H200", CurrentReplicas: 11, GPUsPerReplica: 1},
		},
	})
}

// With RoleWiseScaleDown, decode releases its spare in the cycle prefill
// grows: prefill 5 -> 6, decode 11 -> 4.
func TestRoleWiseScaleDown_DecodeReleasesWhilePrefillGrows(t *testing.T) {
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(),
		[]ModelScalingRequest{growingPrefillRequest(true)}, nil))
	require.Contains(t, dm, "prefill")
	require.Contains(t, dm, "decode")
	assert.Equal(t, 6, dm["prefill"].TargetReplicas, "the paired scale-up is placed")
	assert.Equal(t, 4, dm["decode"].TargetReplicas, "decode sheds the 7 replicas its spare pays for")
	assert.Equal(t, domain.ActionScaleDown, dm["decode"].Action)
}

// The negative control: off, as shipped, a growing prefill holds every decode
// replica (anyRoleNeedsScaleUp sends the model down the scale-up path alone).
func TestRoleWiseScaleDown_OffTheCouplingHoldsDecode(t *testing.T) {
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(),
		[]ModelScalingRequest{growingPrefillRequest(false)}, nil))
	assert.Equal(t, 6, dm["prefill"].TargetReplicas)
	assert.Equal(t, 11, dm["decode"].TargetReplicas, "off, decode's spare is not released while prefill grows")
	assert.Equal(t, domain.ActionNoChange, dm["decode"].Action)
}

// A role that grows is never shed in the same cycle, whatever spare it
// reports, and a role with no spare is not touched: the switch changes only
// which cycles a role's own scale-down runs in.
func TestRoleWiseScaleDown_AGrowingRoleIsNotShed(t *testing.T) {
	req := growingPrefillRequest(true)
	rc := req.CompositeSignal.RoleCapacities[domain.RolePrefill]
	rc.SpareCapacity = 30000
	req.CompositeSignal.RoleCapacities[domain.RolePrefill] = rc
	dc := req.CompositeSignal.RoleCapacities[domain.RoleDecode]
	dc.SpareCapacity = 0
	req.CompositeSignal.RoleCapacities[domain.RoleDecode] = dc
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(), []ModelScalingRequest{req}, nil))
	assert.Equal(t, 6, dm["prefill"].TargetReplicas, "grown, not shed")
	assert.Equal(t, 11, dm["decode"].TargetReplicas, "no spare, nothing shed")
}

// The GPU-limited optimizer takes the same rule: decode releases its spare
// once the fair share has placed prefill's replica; off, it holds.
func TestRoleWiseScaleDown_TheGreedyOptimizerToo(t *testing.T) {
	run := func(on bool) map[string]domain.VariantDecision {
		constraints := []*ResourceConstraints{{Pools: map[string]ResourcePool{"H200": {Limit: 64}}}}
		return decisionMap(NewGreedyByScoreOptimizer().Optimize(context.Background(),
			[]ModelScalingRequest{growingPrefillRequest(on)}, constraints))
	}
	on, off := run(true), run(false)
	assert.Equal(t, 6, on["prefill"].TargetReplicas)
	assert.Equal(t, 4, on["decode"].TargetReplicas)
	assert.Equal(t, 6, off["prefill"].TargetReplicas)
	assert.Equal(t, 11, off["decode"].TargetReplicas)
}
