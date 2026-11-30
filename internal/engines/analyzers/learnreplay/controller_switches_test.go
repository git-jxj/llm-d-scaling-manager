package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
)

// Every name the controller's LLMSM_ANALYZER_SWITCHES accepts has a row in
// the switch registry: a switch no run drives is not one an operator may
// turn on.
func TestControllerAnalyzerSwitches_EveryNameHasARow(t *testing.T) {
	names := steadystate.AnalyzerSwitchNames()
	require.NotEmpty(t, names)
	rows := mergedRows()
	for _, name := range names {
		_, ok := rows[name]
		require.True(t, ok, "LLMSM_ANALYZER_SWITCHES accepts %s, which has no row in replaySwitches or earlierSeams", name)
	}
}

// The planner's recipe can be listed: every saturation and slo switch
// PlannerSwitches turns on is a name the controller accepts, so a passive
// controller can run with the planner's switches on.
func TestControllerAnalyzerSwitches_ThePlannerRecipeIsAccepted(t *testing.T) {
	names := steadystate.AnalyzerSwitchNames()
	on := 0
	for _, pkg := range []string{PackageSaturation, PackageSLO} {
		for name, set := range PlannerSwitches()[pkg] {
			if !set {
				continue
			}
			on++
			require.Contains(t, names, name, "%s is on in PlannerSwitches and not accepted by LLMSM_ANALYZER_SWITCHES", name)
		}
	}
	require.Positive(t, on)
}
