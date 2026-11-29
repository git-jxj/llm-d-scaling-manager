package learnreplay

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// Issue llm-d-incubation/llm-d-scaling-manager#556: with saturation.SwitchStartKeepsAdmittedStarts on, as
// the planner sets it, the state carries the lead's other terms: the
// recorded interval, the p90 of the starts admitted, and the settle a new
// replica waits. Off, it carries none, and the start is as before.
func TestPlannerSwitches_TheStartLeadIsRead(t *testing.T) {
	rec := readGoldenRecording(t, startSeedFixture)
	at := func(on bool) *State {
		t.Helper()
		sw := map[string]map[string]bool{PackageSaturation: {saturation.SwitchStartKeepsAdmittedStarts: on}}
		st, err := StateAt(context.Background(), rec, Options{Switches: sw}, StateQuery{})
		require.NoError(t, err)
		return st
	}
	off, on := at(false), at(true)
	assert.True(t, PlannerSwitches()[PackageSaturation][saturation.SwitchStartKeepsAdmittedStarts], "on in the planner")
	assert.Nil(t, off.StartLead, "off, no lead terms")
	require.NotNil(t, on.StartLead)
	assert.Equal(t, off.RoleStartSeconds, on.RoleStartSeconds, "the start the analyzer sizes on does not move")
	assert.Equal(t, config.DefaultOptimizationInterval.Seconds(), on.StartLead.DetectionSeconds)
	assert.Equal(t, saturation.JoinedReplicaWindow.Seconds(), on.StartLead.WarmUpSeconds)
	require.NotEmpty(t, on.StartLead.RoleStartQuantileSeconds, "the golden admits starts")
	for role, q := range on.StartLead.RoleStartQuantileSeconds {
		assert.Greater(t, q, 0.0, role)
	}
}
