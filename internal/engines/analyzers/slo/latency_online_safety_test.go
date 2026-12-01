package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// Where the work's upper end saturates a prefill pod at the running load
// and at the asked one (lam0·s1 >= 1) while its mean does not (lam·S < 1),
// the delta at the upper end is Inf less Inf: NaN, which Go's min and max
// carry and no comparison catches. That figure has no upper bound, and it
// never shrinks the fleet, however far under target it reads.
func TestOnlineLatency_ANaNUpperBoundNeverShrinks(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	m := newOnlineModel()
	p90 := onlineStat{constants.SLOStatisticP90, 0.9}
	for i := range 12 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		m.anchor(constants.SLOObjectiveTTFT, constants.SLOStatisticMean).Observe(at, 0.08)
		m.anchor(constants.SLOObjectiveTTFT, constants.SLOStatisticP90).Observe(at, 0.096)
		m.lambda.Observe(at, 8)
		m.prompt.Observe(at, 1000)
		// Work of mean 0.1 s, alternating 0.01 and 0.19 s: a wide standard
		// error, so S + 1.28 SE saturates a pod at 8 req/s.
		s := 0.01 + 0.18*float64(i%2)
		m.work.Observe(at, 1000, s)
		m.load.Observe(at, 5+4*float64(i)/11, s)
	}
	now := t0.Add(165 * time.Second)
	f, ok := m.at(constants.SLOObjectiveTTFT, p90, 9, 10, now)
	require.True(t, ok)
	require.Equal(t, onlineReasonModel, f.reason, "the case: an identified model")
	require.True(t, f.inRange, "the case: inside the range learned")
	assert.False(t, math.IsNaN(f.hi))
	assert.True(t, math.IsInf(f.hi, 1), "no upper bound")
	assert.False(t, math.IsNaN(f.lo))
	n, _ := m.ask(constants.SLOObjectiveTTFT, p90, 10, 10, now)
	assert.Zero(t, n, "a figure with no upper bound never shrinks the fleet")
}

// A smaller count is priced only on an operating point read within a
// reading window: the batch per decode pod is read only from a pod at its
// batch, so as load rises it stops being read and freezes at the light
// load. Two minutes on, the same identified model no longer shrinks the
// fleet, and its figure at fewer pods is a bound; more pods still read it.
func TestOnlineLatency_AStaleOperatingPointNeverShrinks(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	m := tpotModel(t0, 2, 30)
	fresh := t0.Add(6*time.Minute + 5*time.Second)
	n, _ := m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.060, 2, fresh)
	require.Equal(t, 1, n, "the positive control: read 5 s ago, one pod meets 60 ms")
	stale := t0.Add(8 * time.Minute)
	n, _ = m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.060, 2, stale)
	assert.Zero(t, n, "read 2 minutes ago: no shrink")
	f, ok := m.at(constants.SLOObjectiveTPOT, tpotMean, 1, 2, stale)
	require.True(t, ok)
	assert.Equal(t, onlineReasonBound, f.reason)
	g, ok := m.at(constants.SLOObjectiveTPOT, tpotMean, 3, 2, stale)
	require.True(t, ok)
	assert.Equal(t, onlineReasonModel, g.reason, "more pods: the point is within the anchor's age")
}

// An identified line ages out: three time constants on, the fit no longer
// identifies the slope and the prior has expired, so the figure at fewer
// pods is a bound and nothing shrinks.
func TestOnlineLatency_AnOldFitNoLongerShrinks(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	m := tpotModel(t0, 2, 30)
	m.slopePrior, m.slopePriorAt = 0.001, t0.Add(6*time.Minute)
	later := t0.Add(6*time.Minute + 3*time.Hour)
	// The operating point and the anchor read again now, the line not since.
	m.anchor(constants.SLOObjectiveTPOT, constants.SLOStatisticMean).Observe(later, 0.040)
	m.batch.Observe(later, 10)
	f, ok := m.at(constants.SLOObjectiveTPOT, tpotMean, 1, 2, later)
	require.True(t, ok)
	assert.Equal(t, onlineReasonBound, f.reason, "no slope identified, the prior expired")
	n, _ := m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.060, 2, later)
	assert.Zero(t, n)
}

// An aggregated variant both objectives judge is held or shrunk only where
// both ask: one that gives no verdict leaves the other's ask to grow the
// fleet, never to hold or shrink it.
func TestOnlineLatency_AnAggregatedVariantShrinksOnlyOnBothAsks(t *testing.T) {
	assert.Equal(t, 4, jointAsk(3, 4, 5), "both ask: the larger")
	assert.Zero(t, jointAsk(3, 0, 5), "TPOT alone below the running count: no shrink")
	assert.Zero(t, jointAsk(0, 5, 5), "TTFT alone at the running count: no hold")
	assert.Equal(t, 7, jointAsk(0, 7, 5), "one alone above it: grows")

	result := func() *domain.AnalyzerResult {
		return &domain.AnalyzerResult{VariantCapacities: []domain.VariantCapacity{
			{VariantName: "v", Role: domain.RoleBoth, Reason: domain.ReasonNoData, TotalDemand: 900, ObservedReplicas: 5}}}
	}
	r := result()
	sizeOnline(r, &onlineCycle{ttftVariant: "v", tpotVariant: "v", tpotAsk: 3, tpotTarget: true, ttftTarget: true,
		tpotRunning: 5, ttftRunning: 5}, 2)
	assert.Equal(t, domain.ReasonNoData, r.VariantCapacities[0].Reason, "the TTFT gave no verdict: no shrink")
	r = result()
	sizeOnline(r, &onlineCycle{ttftVariant: "v", tpotVariant: "v", tpotAsk: 3, ttftAsk: 4, tpotTarget: true, ttftTarget: true,
		tpotRunning: 5, ttftRunning: 5}, 2)
	assert.Equal(t, reasonOnlineSized, r.VariantCapacities[0].Reason)
	assert.InDelta(t, 225, r.VariantCapacities[0].PerReplicaCapacity, 1e-9, "900 over 4")
}

// An ask stands only on anchors last read on the fleet running now, in a
// window no transient excludes: a cycle whose window a transient excludes
// asks nothing, nor does one whose running count is not the one its
// anchors were read on (a scale-up just Ready).
func TestOnlineLatency_AsksOnlyOnTheFleetItsAnchorsRead(t *testing.T) {
	a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
	input := lightLoadCycle()
	fleet := readFleet(input)
	t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
	var now time.Time
	for i := range 25 {
		now = t0.Add(time.Duration(i) * 15 * time.Second)
		a.observeOnline(input, fleet, input.RouterLatency, policy(50*time.Millisecond, 2*time.Second).SLO, nil, now)
	}
	m := a.online[reportModel("ns", "m")]
	require.NotNil(t, m)
	require.Equal(t, 2, m.anchorFleet[constants.SLOObjectiveTPOT])
	// A slope learned over batches 2-30 at a running batch of 10 per pod
	// (the light load's rows read none), so more pods read less; then a
	// TPOT target between the upper bound at two decode pods and at three:
	// the running fleet asks for three.
	for x := 2; x <= 30; x++ {
		m.itl.Observe(now, float64(x), 0.006+0.0003*float64(x))
	}
	m.batch.Observe(now, 10)
	p := onlineStat{constants.SLOStatisticMean, 0}
	next := now.Add(15 * time.Second)
	cur, ok := m.at(constants.SLOObjectiveTPOT, p, 2, 2, next)
	require.True(t, ok)
	up, ok := m.at(constants.SLOObjectiveTPOT, p, 3, 2, next)
	require.True(t, ok)
	require.Less(t, up.hi, cur.hi, "more pods read a lower upper bound")
	slo := policy(time.Duration((cur.hi+up.hi)/2*float64(time.Second)), 0).SLO
	got := a.observeOnline(input, fleet, input.RouterLatency, slo, nil, next)
	require.Equal(t, 3, got.tpotAsk, "the positive control")

	excluded := map[string]bool{constants.SLOObjectiveTPOT: true}
	got = a.observeOnline(input, fleet, input.RouterLatency, slo, excluded, next.Add(15*time.Second))
	assert.Zero(t, got.tpotAsk, "a window a transient excludes asks nothing")

	three := lightLoadCycle()
	pod := three.ReplicaMetrics[2]
	pod.PodName = "d-c"
	three.ReplicaMetrics = append(three.ReplicaMetrics, pod)
	got = a.observeOnline(three, readFleet(three), three.RouterLatency, slo, excluded, next.Add(30*time.Second))
	assert.Zero(t, got.tpotAsk, "three Ready, anchors last read on two: nothing asked")
	assert.Equal(t, 2, m.anchorFleet[constants.SLOObjectiveTPOT])
}

// A tag change on one role forgets that role's parameters only, and a cycle
// that resolves no variant of a role forgets nothing.
func TestOnlineLatency_ATagChangeForgetsItsRoleOnly(t *testing.T) {
	tag := ""
	assert.False(t, retag(&tag, "a"), "the first tag forgets nothing")
	assert.False(t, retag(&tag, ""), "no variant resolved: nothing")
	assert.Equal(t, "a", tag)
	assert.False(t, retag(&tag, "a"))
	assert.True(t, retag(&tag, "b"), "another engine: forget")

	m := newOnlineModel()
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	m.itl.Observe(t0, 5, 0.03)
	m.work.Observe(t0, 1000, 0.04)
	m.resetTPOTParams()
	_, ok := m.itl.Fit(t0, 1, 0)
	assert.False(t, ok, "the decode side forgotten")
	_, ok = m.work.Fit(t0, 1, 0)
	assert.True(t, ok, "the prefill side kept")
}

// A cycle's rows weigh the share of a fresh reading window it adds, so the
// effective count is of independent minutes: a 15 s cycle a quarter, the
// first cycle or one after a gap one, and one at the same instant none.
func TestOnlineLatency_ACycleWeighsTheMinuteItAdds(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	assert.Equal(t, 1.0, onlineCycleShare(time.Time{}, t0))
	assert.InDelta(t, 0.25, onlineCycleShare(t0, t0.Add(15*time.Second)), 1e-12)
	assert.Equal(t, 1.0, onlineCycleShare(t0, t0.Add(time.Hour)))
	assert.Zero(t, onlineCycleShare(t0, t0))
	assert.Zero(t, onlineCycleShare(t0, t0.Add(-time.Second)))
}

// A model whose online state and v2 learners are evicted together counts
// once in Evicted.Models; one with online state only counts too.
func TestOnlineLatency_AnEvictedModelCountsOnce(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	a := New(nil, nil)
	a.online[reportModel("ns", "both")] = &onlineModel{seen: t0}
	a.models[reportModel("ns", "both")] = &modelWindow{seen: t0}
	a.online[reportModel("ns", "online")] = &onlineModel{seen: t0}
	ev := a.EvictStale(t0.Add(a.stateTimeout + time.Minute))
	assert.Equal(t, 2, ev.Models, "two models")
	assert.Empty(t, a.online)
	assert.Empty(t, a.models)
}
