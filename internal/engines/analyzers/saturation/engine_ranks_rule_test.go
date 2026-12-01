package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The rule a row with no rank count is priced at (cycle.engineRanks): its
// count where read, else the flags' ranks on one pod, one where they cannot
// say what one pod runs.
func TestEngineRanks_TheRule(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	c := &cycle{a: a, podsByVariant: map[string]int{"v": 2}, gpusByVariant: map[string]int{"v": 8}}
	rm := domain.ReplicaMetrics{VariantName: "v"}
	assert.Equal(t, 1, c.engineRanks(rm, domain.RoleDecode, rankParams()), "a two-pod group with no local size")
	assert.Equal(t, 1, c.engineRanks(rm, domain.RolePrefill, rankParams()), "prefill keeps the flags' cap")
	assert.Equal(t, 1, c.engineRanks(rm, domain.RoleDecode, nil), "no flags")

	local := rankParams()
	local.DataParallelSizeLocal = 4
	assert.Equal(t, 4, c.engineRanks(rm, domain.RoleDecode, local), "a two-pod group with its local size stated")

	// Pods unknown (no pod requests a GPU): the ranks only where the GPUs
	// are exactly data x tensor x pipeline parallel.
	c.podsByVariant["v"] = 0
	assert.Equal(t, 8, c.engineRanks(rm, domain.RoleDecode, rankParams()), "pods unknown, GPUs = DP x TP x PP")
	c.gpusByVariant["v"] = 1
	assert.Equal(t, 1, c.engineRanks(rm, domain.RoleDecode, rankParams()), "pods unknown, GPUs not the ranks'")

	rm.EngineRanks = 4
	assert.Equal(t, 4, c.engineRanks(rm, domain.RoleDecode, rankParams()), "a counted row is its count")
	rm.EngineRanks = -1
	c.podsByVariant["v"], c.gpusByVariant["v"] = 1, 8
	assert.Equal(t, 8, c.engineRanks(rm, domain.RoleDecode, rankParams()), "a negative count is no count")
}

// The live fallback is a fix and reads no switch: with the zero-replica
// replay switch off, a zero-replica estimate is one rank, and a live row
// with no count is still priced at its flags' ranks.
func TestEngineRanks_TheFallbackReadsNoSwitch(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	a.zeroReplicaDP = false
	c := &cycle{a: a, podsByVariant: map[string]int{"v": 1}, gpusByVariant: map[string]int{"v": 8}}
	assert.Equal(t, int64(1), a.zeroReplicaRanks(domain.RoleDecode, rankParams(), 1, 8),
		"premise: the switch gates the zero-replica estimate")
	assert.Equal(t, 8, c.engineRanks(domain.ReplicaMetrics{VariantName: "v"}, domain.RoleDecode, rankParams()))
}
