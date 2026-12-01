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
	rm.EngineRanks = 4
	assert.Equal(t, 4, c.engineRanks(rm, domain.RoleDecode, rankParams()), "a counted row is its count")
}
