package saturation

// SwitchRoleWiseScaleDown is the replay switch for deciding each P/D role's
// scale-down on its own, after the paired scale-up is placed (audit row 3,
// issue llm-d-incubation/llm-d-scaling-manager#169).
//
// Off (as shipped), the optimizer sends a model down the scale-up path when
// any of its roles has demand left, and no role's spare is released that
// cycle: a prefill that grows holds every decode replica it does not need.
// On a client day prefill went from 5 to 6 while decode held 11 replicas
// with spare for 7.
//
// On, the scale-up is placed first, as before, and then every role that
// asked for no replica sheds its spare, by the scale-down the model runs
// when no role grows (allocation.ModelScalingRequest.RoleWiseScaleDown): the
// same cost order, the same per-role budget and the same minReplicas floor.
// A role that asked to grow is never shed in the same cycle, whether or not
// the GPU budget or its ceiling let it grow. The sticky scale-down hold
// still applies to what is published. The capacity planner sizes each role
// on its own already (whatifapi.SmallestFleet), so this is the controller
// taking the planner's rule.
//
// The shed reads this cycle's spare. Where the growing role is the
// bottleneck, the other role's demand may be throttled by it and rise again
// once the new replicas serve. So one cycle sheds at most part of it: the
// policy's analyzerTuning.plannerRules.shedFraction (half, by default) of the
// replicas the whole spare pays for, rounded up, at least one
// (allocation.ModelScalingRequest.RoleWiseShedFraction). Decode with spare
// for 7 of its 11 goes 11 -> 7 -> 5 -> 4 over three cycles, not 11 -> 4 in
// one, and a demand that comes back meets the replicas not yet shed. The
// minReplicas floor and the sticky hold still apply; a model with no role
// growing sheds as it did, unbounded. Validate it on a window where prefill
// bounds a P/D fleet before turning it on.
//
// Not every model takes it: one the greedy optimizer's rescale pre-pass
// handles, or one the utilization share plans, is sized there and never
// reaches the paired scale-up.
//
// The analyzer does not read it: the engine hands it to the optimizer
// (RoleWiseScaleDown). Off from the constructor, on in the planner
// (learnreplay.PlannerSwitches), where nothing reads it either: no replay
// runs the optimizer, so a learnreplay run cannot validate it. An
// engine-level run (the kind e2e, or a steadystate test through
// collectV2ModelRequest and Optimize) can.
const SwitchRoleWiseScaleDown = "rolewise-scale-down"

// RoleWiseScaleDown reports whether SwitchRoleWiseScaleDown is on: the
// optimizer releases a role's spare while another role of the model grows.
func (a *SaturationAnalyzer) RoleWiseScaleDown() bool {
	return a.roleWiseScaleDown
}
