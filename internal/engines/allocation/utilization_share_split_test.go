package allocation

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The split claim of a growing queue (domain.AnalyzerResult.RoleSplitDemand,
// scarcitySplit): read only where the group's needs exceed its budget.

// splitGroup is run 10's arm 3, phase 3, in a budget of budget 1-GPU
// replicas: X and Y at the same arrival rate, about 3 replicas' worth each
// (P 1000). X holds 2 and its router pinned a growing queue on one pod: the
// floor charged it in full, 15.2 replicas, where the drain price with each
// engine queue capped read 4.1. Y holds 4 and has no queue, 3.3. With split
// false X publishes no split claim, as with the analyzer's switch off.
func splitGroup(t *testing.T, budget int, split bool) ShareGroup {
	t.Helper()
	x := shareReq("X", "ns", 15_200, 2)
	if split {
		x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: 4_100}
	}
	y := shareReq("Y", "ns", 3_300, 4)
	groups := BuildShareGroups([]ModelScalingRequest{x, y},
		[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: budget, Used: 6}}}},
		ShareGroupOptions{ClusterIsQuota: true})
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Roles, 2)
	return groups[0]
}

// needOf is the Need of the role of model m in g.
func needOf(t *testing.T, g ShareGroup, m string) float64 {
	t.Helper()
	for _, r := range g.Roles {
		if g.Origins[r.Key].ModelID == m {
			return r.Need
		}
	}
	t.Fatalf("no role of %s in %+v", m, g.Roles)
	return 0
}

// targetOf is model m's whole-GPU target when g's budget is split.
func targetOf(t *testing.T, g ShareGroup, m string) int {
	t.Helper()
	targets := IntegerShareTargets(g.Roles, g.Budget)
	for k, n := range targets {
		if g.Origins[k].ModelID == m {
			return n
		}
	}
	t.Fatalf("no target of %s in %v", m, targets)
	return 0
}

// Under scarcity the split follows what each model's pods can drain, not the
// queue a router pinned. Six GPUs for two models at the same arrival rate:
// the lambda-proportional split is 3 and 3. On the full charge X needed 19
// GPUs to Y's 4.1 and took 5 of the 6; on its split claim, 5.1 to 4.1, it
// takes no more than one GPU over its arrival share.
func TestShareSplit_UnderScarcityFollowsTheArrivalsNotTheQueue(t *testing.T) {
	const arrivalShare = 3
	g := splitGroup(t, 6, true)
	assert.InDelta(t, 4_100/0.8/1000, needOf(t, g, "X"), 1e-9, "X is sized on its split claim")
	assert.InDelta(t, 3_300/0.8/1000, needOf(t, g, "Y"), 1e-9, "Y, with no split claim, is as it was")
	x, y := targetOf(t, g, "X"), targetOf(t, g, "Y")
	t.Logf("split claim: X %d, Y %d of %d", x, y, g.Budget)
	assert.LessOrEqual(t, x-arrivalShare, 1, "X within one replica of its arrival share")
	assert.GreaterOrEqual(t, y, arrivalShare-1, "Y within one replica of its arrival share")

	// Negative control: the full charge gives X most of the budget.
	g = splitGroup(t, 6, false)
	x, y = targetOf(t, g, "X"), targetOf(t, g, "Y")
	t.Logf("full charge: X %d, Y %d of %d", x, y, g.Budget)
	assert.Greater(t, x-arrivalShare, 1, "the control: the queued model takes more than one replica over its share")
}

// Inside the budget the full need stands: a growing queue is still ordered in
// full while there is room for it, and the group is as it is with no split
// claim at all.
func TestShareSplit_InsideTheBudgetTheFullNeedStands(t *testing.T) {
	on, off := splitGroup(t, 30, true), splitGroup(t, 30, false)
	assert.InDelta(t, 15_200/0.8/1000, needOf(t, on, "X"), 1e-9, "X keeps its full need")
	assert.Equal(t, off.Roles, on.Roles, "the roles are as with no split claim")
	assert.Equal(t, off.Budget, on.Budget)
	assert.Equal(t, IntegerShareTargets(off.Roles, off.Budget), IntegerShareTargets(on.Roles, on.Budget))
}

// A held role keeps what it holds and has no split claim: it is sized on its
// demand before the hold, as before.
func TestShareSplit_AHeldRoleHasNone(t *testing.T) {
	x := shareReq("X", "ns", 15_200, 2)
	x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: 4_100}
	x.CompositeSignal.Result.RoleDemand = map[string]float64{domain.RoleBoth: 15_200}
	x.CompositeSignal.Result.HeldRoleDemand = map[string]float64{domain.RoleBoth: 15_200}
	groups := BuildShareGroups([]ModelScalingRequest{x, shareReq("Y", "ns", 3_300, 4)},
		[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: 6, Used: 6}}}},
		ShareGroupOptions{ClusterIsQuota: true})
	require.Len(t, groups, 1)
	assert.InDelta(t, 15_200/0.8/1000, needOf(t, groups[0], "X"), 1e-9)
}

// A split claim that is not under the demand, or not a finite number, is no
// claim.
func TestShareSplit_AClaimNotUnderTheDemandIsIgnored(t *testing.T) {
	for _, s := range []float64{15_200, 20_000, math.NaN(), math.Inf(-1)} {
		x := shareReq("X", "ns", 15_200, 2)
		x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: s}
		groups := BuildShareGroups([]ModelScalingRequest{x, shareReq("Y", "ns", 3_300, 4)},
			[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: 6, Used: 6}}}},
			ShareGroupOptions{ClusterIsQuota: true})
		require.Len(t, groups, 1)
		assert.InDelta(t, 15_200/0.8/1000, needOf(t, groups[0], "X"), 1e-9, "split claim %v", s)
	}
}
