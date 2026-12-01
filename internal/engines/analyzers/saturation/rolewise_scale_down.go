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
// same cost order and the same per-role budget. The sticky scale-down hold
// still applies to what is published. A role that grows is never shed in
// the same cycle. The capacity planner sizes each role on its own already
// (whatifapi.SmallestFleet), so this is the controller taking the planner's
// rule.
//
// The analyzer does not read it: the engine hands it to the optimizer
// (RoleWiseScaleDown). Off from the constructor, on in the planner
// (learnreplay.PlannerSwitches), where nothing reads it either.
const SwitchRoleWiseScaleDown = "rolewise-scale-down"

// RoleWiseScaleDown reports whether SwitchRoleWiseScaleDown is on: the
// optimizer releases a role's spare while another role of the model grows.
func (a *SaturationAnalyzer) RoleWiseScaleDown() bool {
	return a.roleWiseScaleDown
}
