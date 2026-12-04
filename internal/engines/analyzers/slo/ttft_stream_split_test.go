package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchTTFTStreamSplit is planner-only: off from the constructor, so the
// controller prices the TTFT as before, and a replay can turn it on.
func TestTTFT_TheStreamSplitOffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	fields := a.switchFields()
	require.Contains(t, fields, SwitchTTFTStreamSplit)
	assert.False(t, *fields[SwitchTTFTStreamSplit])
	assert.Contains(t, ReplaySwitchNames(), SwitchTTFTStreamSplit)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTStreamSplit: true}))
	assert.True(t, a.ttftStreamSplit)
}

// The policy's end-to-end target reaches the fleet the controller prices,
// at its percentile; none is the zero target.
func TestTTFT_ThePolicysE2ETargetReachesTheFleet(t *testing.T) {
	assert.Equal(t, whatif.E2ETarget{}, e2eTarget(nil))
	assert.Equal(t, whatif.E2ETarget{}, e2eTarget(&config.SLOPolicy{}))
	p := &config.SLOPolicy{E2E: &config.SLOObjective{Target: config.SLODuration{Duration: 20 * time.Second}, Percentile: 95}}
	assert.Equal(t, whatif.E2ETarget{Seconds: 20, Percentile: 0.95}, e2eTarget(p))
	p.E2E.Percentile = 0
	assert.Equal(t, whatif.E2ETarget{Seconds: 20, Percentile: 0.9}, e2eTarget(p))
	fl, _ := ttftFleet(ttftInputs{e2e: e2eTarget(p), pods: 1}, 1)
	assert.Equal(t, e2eTarget(p), fl.E2E)
}
