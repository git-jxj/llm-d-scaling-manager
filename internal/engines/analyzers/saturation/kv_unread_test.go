package saturation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// kvUnreadRows is three decode replicas of v: two read at 200,000 tokens in
// use, and p2, whose KV the collector did not read (no finite series, or a
// pod where no rank reported one): it reads zero and is not known.
func kvUnreadRows() []domain.ReplicaMetrics {
	rows := []domain.ReplicaMetrics{
		makeReplicaMetrics("p0", "v", 200_000, 1_000_000, 0, 1000, 500),
		makeReplicaMetrics("p1", "v", 200_000, 1_000_000, 0, 1000, 500),
		makeReplicaMetrics("p2", "v", 0, 1_000_000, 0, 1000, 500),
	}
	for i := range rows {
		rows[i].Ready = true
		rows[i].KvCacheUsageKnown = i < 2
	}
	return rows
}

// A replica whose KV was not read is held as pending, not counted as an
// empty replica: the variant is priced on its two read replicas, so its
// supply is theirs and the third is anticipated supply only. Counted as
// supply against no demand, it read a third more spare than the fleet
// has and released a replica the load still needs. An idle replica that
// was read (known, zero in use) is counted as before, and so is a variant
// none of whose replicas was read: there is nothing to set it against.
func TestKvUnread_HeldAsPending(t *testing.T) {
	analyze := func(rows []domain.ReplicaMetrics) domain.VariantCapacity {
		t.Helper()
		a := NewSaturationAnalyzer(capacity.NewStore())
		states := decodeVariants("v")
		states[0].CurrentReplicas = len(rows)
		res, err := a.Analyze(context.Background(), makeAnalyzerInput(rows, states))
		require.NoError(t, err)
		require.Len(t, res.VariantCapacities, 1)
		return res.VariantCapacities[0]
	}
	require.True(t, kvUnreadRows()[2].KvUnread(), "premise")
	got := analyze(kvUnreadRows())
	assert.Equal(t, 2, got.ReplicaCount, "the unread replica is not supply")
	assert.Equal(t, 1, got.PendingReplicas, "it is held as pending")
	assert.InDelta(t, 400_000, got.TotalDemand, 1, "demand is the read replicas'")

	idle := kvUnreadRows()
	idle[2].KvCacheUsageKnown = true
	require.False(t, idle[2].KvUnread(), "premise: read and empty")
	assert.Equal(t, 3, analyze(idle).ReplicaCount, "a read, idle replica is supply")

	none := kvUnreadRows()
	for i := range none {
		none[i].KvCacheUsageKnown, none[i].KvCacheUsage, none[i].TokensInUse = false, 0, 0
	}
	assert.Equal(t, 3, analyze(none).ReplicaCount, "none read: priced as they are")
}

// KvUnread is a row with no KV reading and nothing in use to say otherwise.
func TestKvUnread_TheRow(t *testing.T) {
	rm := domain.ReplicaMetrics{}
	assert.True(t, rm.KvUnread())
	rm.KvCacheUsageKnown = true
	assert.False(t, rm.KvUnread(), "read and empty")
	rm = domain.ReplicaMetrics{KvCacheUsage: 0.1}
	assert.False(t, rm.KvUnread(), "a fill was read")
	rm = domain.ReplicaMetrics{TokensInUse: 5}
	assert.False(t, rm.KvUnread(), "tokens in use were read")
}
