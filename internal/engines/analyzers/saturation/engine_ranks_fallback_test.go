package saturation

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// rankParams is a vLLM decode engine of eight data-parallel ranks on one
// pod, each rank capped at 256 sequences.
func rankParams() *capacity.EngineParams {
	return &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, EffectiveMaxBatchedTokens: 8192, MaxNumSeqs: 256,
		DataParallelSize: 8, TensorParallelSize: 1}
}

// rankCapacity is the per-replica capacity Analyze prices one decode pod of
// eight ranks at, its row reporting ranks engine ranks (0: the collector
// read no cache_config_info series to count them).
func rankCapacity(t *testing.T, ranks int, params *capacity.EngineParams) int64 {
	t.Helper()
	store := capacity.NewStore()
	store.Update("test-ns", "test-model", "decode-v", capacity.Record{EngineParams: params}, time.Now())
	a := NewSaturationAnalyzer(store)
	// Eight ranks of 640,000 tokens; 20% used, nothing waiting.
	rm := makeReplicaMetrics("dp8-0", "decode-v", 1_024_000, 5_120_000, 0, 1000, 1000)
	rm.EngineRanks = ranks
	states := []domain.VariantReplicaState{{VariantName: "decode-v", Role: domain.RoleDecode, AcceleratorName: "H200",
		CurrentReplicas: 1, GPUsPerReplica: 8, PodGPUs: []int{8}}}
	res, err := a.Analyze(context.Background(), makeAnalyzerInput([]domain.ReplicaMetrics{rm}, states))
	require.NoError(t, err)
	for _, vc := range res.VariantCapacities {
		if vc.VariantName == "decode-v" {
			return int64(vc.PerReplicaCapacity)
		}
	}
	t.Fatalf("no decode-v capacity in the result")
	return 0
}

// A row with a KV capacity and no rank count (a recording captured before the
// collector read the count: the live collector reads both from one series)
// is priced at the ranks its flags run on one pod, as the variant is with no
// replica (flagRanks), not at one rank: one rank capped eight ranks' cache
// at 256 sequences and priced the pod at an eighth of its k2.
func TestEngineRanks_AMissingCountReadsTheFlags(t *testing.T) {
	counted := rankCapacity(t, 8, rankParams())
	require.Positive(t, counted, "premise: the counted pod is priced")
	assert.Equal(t, counted, rankCapacity(t, 0, rankParams()),
		"a pod of eight ranks with no count was priced as one rank")

	// Premise: a one-rank engine is one rank either way, and a counted
	// figure is what the flags would say (eight ranks here), so the
	// fallback adds nothing the count does not.
	one := rankParams()
	one.DataParallelSize = 1
	assert.Equal(t, rankCapacity(t, 1, one), rankCapacity(t, 0, one))
	assert.Greater(t, counted, rankCapacity(t, 1, rankParams()), "premise: eight ranks price above one")
}

// Where the flags do not say what one pod runs, a missing count stays one
// rank, the safe side (zeroReplicaRanks): SGLang here, a multi-pod replica
// with no local size stated in TestEngineRanks_TheRule.
func TestEngineRanks_AMissingCountStaysOneWhereTheFlagsCannotSay(t *testing.T) {
	sglang := rankParams()
	sglang.Engine = inferenceengine.EngineSGLang
	assert.Equal(t, rankCapacity(t, 1, sglang), rankCapacity(t, 0, sglang), "SGLang")
}

// The learned batch cap is per rank at the ranks the row is priced at: a
// plateau of eight ranks holding 16 sequences each with no count was divided
// by one rank, learned as 128 a rank, and priced at eight times that.
func TestEngineRanks_AMissingCountLearnsTheCapPerRank(t *testing.T) {
	learned := func(ranks int) int64 {
		params := defaultedParams()
		params.Engine, params.DataParallelSize, params.TensorParallelSize = inferenceengine.EngineVLLM, 8, 1
		rig := batchCapRig(params, batchCapPolicy, nil)
		rm := capRow("r0", 16, 8, 3, false)
		rm.EngineRanks = ranks
		states := []domain.VariantReplicaState{{VariantName: "v", AcceleratorName: "H200", CurrentReplicas: 1,
			GPUsPerReplica: 8, PodGPUs: []int{8}}}
		for range 4 {
			_, err := rig.analyze([]domain.ReplicaMetrics{rm}, states, 12, propCycle)
			require.NoError(t, err)
		}
		return rig.learnedCap()
	}
	require.Equal(t, int64(16), learned(8), "premise: a counted pod learns its cap per rank")
	assert.Equal(t, int64(16), learned(0), "a pod with no count learned its whole running count as one rank's cap")
}

// A pod priced at eight ranks with no count is held to the same admission
// as a counted one: with its busiest rank's KV unread it may be loaded
// unevenly, so it teaches no cap (the uneven-ranks rule), where at one rank
// it learned its whole running count.
func TestEngineRanks_AMissingCountWithNoBusiestRankLearnsNothing(t *testing.T) {
	params := defaultedParams()
	params.Engine, params.DataParallelSize, params.TensorParallelSize = inferenceengine.EngineVLLM, 8, 1
	rig := batchCapRig(params, batchCapPolicy, nil)
	rm := capRow("r0", 16, 8, 3, false)
	rm.EngineRanks, rm.MaxRankKvCacheUsage = 0, 0
	states := []domain.VariantReplicaState{{VariantName: "v", AcceleratorName: "H200", CurrentReplicas: 1,
		GPUsPerReplica: 8, PodGPUs: []int{8}}}
	for range 4 {
		_, err := rig.analyze([]domain.ReplicaMetrics{rm}, states, 12, propCycle)
		require.NoError(t, err)
	}
	assert.Zero(t, rig.learnedCap())
}
