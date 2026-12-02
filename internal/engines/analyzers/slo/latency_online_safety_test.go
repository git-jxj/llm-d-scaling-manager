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
	require.Equal(t, 2, m.anchorFleet[tpotMeanKey])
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
	// Excluded, three Ready: the anchors are not read, and nothing is asked.
	at := next.Add(30 * time.Second)
	got = a.observeOnline(three, readFleet(three), three.RouterLatency, slo, excluded, at)
	assert.Zero(t, got.tpotAsk, "three Ready, anchors last read on two: nothing asked")
	assert.Equal(t, 2, m.anchorFleet[tpotMeanKey])
	// Not excluded: the anchors read on three, but the fleet has stood for
	// no router window yet, so its readings still hold the two-pod fleet.
	at = at.Add(15 * time.Second)
	got = a.observeOnline(three, readFleet(three), three.RouterLatency, slo, nil, at)
	assert.Equal(t, 3, m.anchorFleet[tpotMeanKey], "read on three")
	assert.Zero(t, got.tpotAsk, "a fleet changed 15 s ago asks nothing")
	// Six minutes on, the fleet of three has stood long enough for an ask.
	for i := 1; i <= 25; i++ {
		a.observeOnline(three, readFleet(three), three.RouterLatency, slo, nil, at.Add(time.Duration(i)*15*time.Second))
	}
	f := m.fleets[constants.SLOObjectiveTPOT]
	assert.Equal(t, 3, f.n)
	assert.GreaterOrEqual(t, at.Add(25*15*time.Second).Sub(f.since), onlineFleetSettle)
}

// The accelerators the retag test moves between.
const (
	baseAccel = "accel-a"
	newAccel  = "accel-b"
)

// tpotMeanKey is the router's TPOT mean anchor's key.
var tpotMeanKey = constants.SLOObjectiveTPOT + "|" + constants.SLOStatisticMean

// The anchor an ask reads is the one whose fleet stamp counts: a cycle that
// reads the TTFT mean but not the objective's percentile (too few requests
// for it) stamps the mean only, so a percentile anchor read on another
// fleet does not ask.
func TestOnlineLatency_TheStampIsTheAnchorsOwn(t *testing.T) {
	a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
	slo := policy(50*time.Millisecond, 2*time.Second).SLO
	t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
	input := lightLoadCycle()
	a.observeOnline(input, readFleet(input), input.RouterLatency, slo, nil, t0)
	// Three prefill pods, and a router histogram too thin for a percentile
	// while its count still reads the mean.
	three := lightLoadCycle()
	pod := three.ReplicaMetrics[0]
	pod.PodName = "p-c"
	three.ReplicaMetrics = append(three.ReplicaMetrics, pod)
	thin := *three.RouterLatency
	thin.TTFTBuckets = []domain.LatencyBucket{{UpperBound: 0.1, Rate: 0.001}, {UpperBound: math.Inf(1), Rate: 0.001}}
	a.observeOnline(three, readFleet(three), &thin, slo, nil, t0.Add(15*time.Second))
	m := a.online[reportModel("ns", "m")]
	assert.Equal(t, 3, m.anchorFleet[m.anchorKey(constants.SLOObjectiveTTFT, constants.SLOStatisticMean)], "the mean read on three")
	assert.Equal(t, 2, m.anchorFleet[m.anchorKey(constants.SLOObjectiveTTFT, constants.SLOStatisticP90)], "the p90 last read on two")
	m.source = onlineSourceEngine
	assert.Equal(t, constants.SLOObjectiveTTFT+"|"+constants.SLOStatisticMean+"|engine",
		m.anchorKey(constants.SLOObjectiveTTFT, constants.SLOStatisticMean), "the engines' anchors are their own")
}

// A fleet that has settled is not enough: the anchor the ask reads must have
// been read on it. Three decode pods settle for six minutes while the router
// reads too few requests for a TPOT mean, so the TPOT anchor still stands
// from two pods (and within its age): nothing is asked, where the same
// figures read on three would ask for four.
func TestOnlineLatency_AnAnchorReadOnAnotherFleetDoesNotAsk(t *testing.T) {
	a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
	t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
	two := lightLoadCycle()
	a.observeOnline(two, readFleet(two), two.RouterLatency, policy(50*time.Millisecond, 2*time.Second).SLO, nil, t0)
	m := a.online[reportModel("ns", "m")]
	require.Equal(t, 2, m.anchorFleet[tpotMeanKey])

	three := lightLoadCycle()
	pod := three.ReplicaMetrics[2]
	pod.PodName = "d-c"
	three.ReplicaMetrics = append(three.ReplicaMetrics, pod)
	thin := *three.RouterLatency
	thin.TPOTCountRate = 0.0001
	var now time.Time
	for i := 1; i <= 26; i++ {
		now = t0.Add(time.Duration(i) * 15 * time.Second)
		a.observeOnline(three, readFleet(three), &thin, policy(50*time.Millisecond, 2*time.Second).SLO, nil, now)
	}
	require.Equal(t, 2, m.anchorFleet[tpotMeanKey], "the case: the TPOT mean last read on two")
	require.GreaterOrEqual(t, now.Sub(m.fleets[constants.SLOObjectiveTPOT].since), onlineFleetSettle, "the case: three settled")
	// A slope and a batch, so more pods read less; the target between the
	// upper bound at three pods and at four.
	next := now.Add(15 * time.Second)
	for x := 2; x <= 30; x++ {
		m.itl.Observe(now, float64(x), 0.006+0.0003*float64(x))
	}
	m.batch.Observe(now, 10)
	p := onlineStat{constants.SLOStatisticMean, 0}
	cur, ok := m.at(constants.SLOObjectiveTPOT, p, 3, 3, next)
	require.True(t, ok)
	up, ok := m.at(constants.SLOObjectiveTPOT, p, 4, 3, next)
	require.True(t, ok)
	require.Less(t, up.hi, cur.hi)
	slo := policy(time.Duration((cur.hi+up.hi)/2*float64(time.Second)), 0).SLO
	got := a.observeOnline(three, readFleet(three), &thin, slo, nil, next)
	assert.Zero(t, got.tpotAsk, "the anchor was read on two pods: nothing asked")
}

// A cycle with no router reading anchors the engines' means under their own
// keys and publishes the means only: the router's anchor neither moves nor
// ages on it.
func TestOnlineLatency_AnEngineCycleKeepsItsOwnAnchors(t *testing.T) {
	a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
	input := lightLoadCycle()
	fleet := readFleet(input)
	slo := policy(50*time.Millisecond, 2*time.Second).SLO
	t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
	for i := range 4 {
		a.observeOnline(input, fleet, input.RouterLatency, slo, nil, t0.Add(time.Duration(i)*15*time.Second))
	}
	m := a.online[reportModel("ns", "m")]
	router := *m.anchors[tpotMeanKey]
	got := a.observeOnline(input, fleet, nil, slo, nil, t0.Add(time.Minute))
	assert.Equal(t, onlineSourceEngine, got.source)
	assert.Equal(t, router.Readings(), m.anchors[tpotMeanKey].Readings(), "the router's anchor is not read")
	assert.Equal(t, router.At(), m.anchors[tpotMeanKey].At())
	require.Contains(t, m.anchors, tpotMeanKey+"|engine")
	for _, p := range got.predicted {
		assert.Equal(t, constants.SLOStatisticMean, p.Statistic, "an engine cycle publishes means only")
	}
	assert.NotEmpty(t, got.predicted)
}

// A role whose engines change forgets that role's parameters through the
// cycle itself: a new decode accelerator forgets the ITL line and its
// prior, and keeps the prefill work; a new prefill accelerator the reverse.
func TestOnlineLatency_ARetagInTheCycleForgetsItsRole(t *testing.T) {
	a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
	slo := policy(50*time.Millisecond, 2*time.Second).SLO
	t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
	withAccel := func(variant, accel string) domain.AnalyzerInput {
		in := lightLoadCycle()
		for i := range in.VariantStates {
			in.VariantStates[i].AcceleratorName = baseAccel
			if in.VariantStates[i].VariantName == variant {
				in.VariantStates[i].AcceleratorName = accel
			}
		}
		return in
	}
	seed := func(m *onlineModel, at time.Time) {
		m.itl.Observe(at, 5, 0.03)
		m.work.Observe(at, 1000, 0.04)
		m.slopePrior, m.slopePriorAt = 0.001, at
	}
	in := withAccel("", "")
	a.observeOnline(in, readFleet(in), in.RouterLatency, slo, nil, t0)
	m := a.online[reportModel("ns", "m")]
	seed(m, t0)

	in = withAccel("d1", newAccel)
	a.observeOnline(in, readFleet(in), in.RouterLatency, slo, nil, t0.Add(15*time.Second))
	_, itlOK := m.itl.Fit(t0.Add(15*time.Second), 0, 0)
	_, workOK := m.work.Fit(t0.Add(15*time.Second), 0, 0)
	assert.False(t, itlOK, "the decode side forgotten")
	assert.Zero(t, m.slopePrior)
	assert.True(t, workOK, "the prefill side kept")

	seed(m, t0.Add(30*time.Second))
	in = withAccel("p1", newAccel)
	in.VariantStates[1].AcceleratorName = newAccel // d1 stays as last cycle
	a.observeOnline(in, readFleet(in), in.RouterLatency, slo, nil, t0.Add(45*time.Second))
	_, itlOK = m.itl.Fit(t0.Add(45*time.Second), 0, 0)
	_, workOK = m.work.Fit(t0.Add(45*time.Second), 0, 0)
	assert.True(t, itlOK, "the decode side kept")
	assert.False(t, workOK, "the prefill side forgotten")
}

// A cycle's rows share the weight of the fresh minute it adds: two prefill
// pods read at a cycle's share of a quarter hold a quarter of a reading
// between them, not two, and one at a share of nothing hold nothing.
func TestOnlineLatency_TheCycleWeighsItsRows(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
	var prefillRows []domain.ReplicaMetrics
	for _, rm := range lightLoadCycle().ReplicaMetrics {
		if rm.VariantName == "p1" {
			rm.AvgInputTokensRecent = 1000 // the effective prompt the work is read on
			prefillRows = append(prefillRows, rm)
		}
	}
	require.Len(t, prefillRows, 2)
	m := newOnlineModel()
	m.observeParams(nil, prefillRows, nil, false, 0.25, t0)
	f, ok := m.work.Fit(t0, 0, 0)
	require.True(t, ok, "the light load's prefill rows read their work, with no settle view")
	assert.InDelta(t, 0.25, f.NEff, 1e-12, "two rows, a quarter of a minute between them")
	l, _ := m.load.Fit(t0, 0, 0)
	assert.InDelta(t, 0.25, l.NEff, 1e-12)
	m.observeParams(nil, prefillRows, nil, false, 0, t0)
	g, _ := m.work.Fit(t0, 0, 0)
	assert.InDelta(t, f.NEff, g.NEff, 1e-12, "a share of nothing adds nothing")
}

// Off from the constructor, the analyzer holds no online state at all.
func TestOnlineLatency_OffHoldsNothing(t *testing.T) {
	a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
	input := lightLoadCycle()
	got := a.observeOnline(input, readFleet(input), input.RouterLatency, policy(50*time.Millisecond, 2*time.Second).SLO, nil,
		time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC))
	assert.Nil(t, got)
	assert.Empty(t, a.online)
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
