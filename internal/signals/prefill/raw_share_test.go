package prefill

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// f_raw is the busiest serving pod over the mean, a pod with no usable rate
// counting as one that computed nothing; fewer than two pods, or no rate on
// any, read none.
func TestRawShareOf(t *testing.T) {
	row := func(pod string, rate float64, known bool) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{VariantName: "pre", PodName: pod, Ready: true,
			PrefillComputedTokenRate: rate, PrefillComputedTokenRateKnown: known}
	}
	notReady := row("p9", 9000, true)
	notReady.Ready = false
	got, ok := RawShareOf([]domain.ReplicaMetrics{row("p0", 3000, true), row("p1", 1000, true),
		row("p2", math.Inf(1), true), row("p3", 5000, false), notReady}, nil, time.Time{})
	require.True(t, ok)
	assert.InDelta(t, 3000*4/4000.0, got, 1e-12, "an infinite and an unread rate count as pods that computed nothing")

	_, ok = RawShareOf([]domain.ReplicaMetrics{row("p0", 3000, true)}, nil, time.Time{})
	assert.False(t, ok, "one pod")
	_, ok = RawShareOf([]domain.ReplicaMetrics{row("p0", 0, true), row("p1", math.NaN(), true)}, nil, time.Time{})
	assert.False(t, ok, "no rate on any")

	var s RawShare
	assert.True(t, s.Add(row("p0", 10, true)))
	assert.False(t, s.Add(row("p1", -1, true)))
	assert.Equal(t, RawShare{Pods: 2, Rated: 1, Sum: 10, Busiest: 10}, s)
}

// The window keeps the last n shares at one pod count: a new count restarts
// it, and a cycle with no share leaves it as it is.
func TestShareWindow(t *testing.T) {
	var w ShareWindow
	w.Note(2, 1.8, true, 3)
	w.Note(1, 0, false, 3)
	assert.Zero(t, w.Len(), "a new count restarts the window, even with no share")
	assert.Equal(t, 1, w.Pods())
	w.Note(2, 1.2, true, 3)
	w.Note(2, 0, false, 3)
	w.Note(2, 1.5, true, 3)
	largest, least, full := w.Read(3)
	assert.Equal(t, []any{1.5, 1.2, false}, []any{largest, least, full})
	w.Note(2, 1.1, true, 3)
	w.Note(2, 1.3, true, 3)
	largest, least, full = w.Read(3)
	assert.Equal(t, []any{1.5, 1.1, true}, []any{largest, least, full}, "the oldest, 1.2, aged out")
}
