package whatif

import (
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The per-resource table of the shared knee (docs/proposals/shared-knee.md,
// "The resources", and its exposure, step 6). Each resource a replica or a
// request-path pod spends is read as five figures in its own unit: what is
// used now, the full capacity, the degradation onset below it, the use over
// the capacity, and the headroom left to the onset. Each also carries the
// request rate per replica (or per pod) at which it reaches its onset,
// which is the limit it hands the shared minimum (KneeOfResources).
//
// One learner reads every onset (OnsetOf): the use at which the cost per
// unit of use, a latency or a stall share, starts rising above what it was
// at low use. One fit reads every use against the load (UseFit): use =
// Base + PerRate x request rate, so the planner projects the use at any
// replica count. Nothing here is a lab figure: every capacity and onset is
// read from the fleet's own series, and a resource without them is not
// seen, never a default.

// The resources the table names beside the decode and prefill bounds.
const (
	// BoundKVTier is the prefill knee lowered by the CPU KV tier's hit at
	// the rate priced (TierKnee).
	BoundKVTier Bound = "kv tier"
	// BoundKVTransfer is the knee set by the KV transfer bandwidth.
	BoundKVTransfer Bound = "kv transfer"
	// BoundCPU is the knee set by a pod's CPU against its limit.
	BoundCPU Bound = "cpu"
	// BoundMemory is the knee set by a pod's memory against its limit.
	BoundMemory Bound = "memory"
	// BoundCompute is the rate the engine's compute and latency set: the
	// service rate mu the controller prices a replica at, where no other
	// resource caps it.
	BoundCompute Bound = "compute"
	// BoundFlowControl is the router's flow-control pool, an EPP row
	// reported beside the others; the flow-control onset the TTFT pricing
	// reads caps the fleet rate, not this row.
	BoundFlowControl Bound = "flow control"
)

// The components a resource row belongs to: the engine and the pods on the
// request path (domain.ContainerComponent), the keys the TTFT breakdown
// shares.
const (
	ComponentEngine       = domain.ComponentEngine
	ComponentEPP          = domain.ComponentEPP
	ComponentGateway      = domain.ComponentGateway
	ComponentCoordinator  = domain.ComponentCoordinator
	ComponentTokenizer    = domain.ComponentTokenizer
	ComponentRoutingProxy = domain.ComponentRoutingProxy
)

// UsePoint is one reading of a resource: its use, in the resource's unit,
// the request rate per pod it was read at, and the cost per unit of use
// there (a time per byte, a throttled share, a latency), NaN where none was
// read.
type UsePoint struct {
	Use, Rate, Cost float64
}

// OnsetMinPoints is the fewest points on each side of an onset: the low
// baseline and the points past the rise. Stated, not measured.
const OnsetMinPoints = 5

// OnsetRise is how far the cost must rise above its low-use baseline to be
// an onset: 10%, or OnsetRiseAbs for a cost whose baseline is zero (a
// throttled share, a transmit wait). Stated, not measured.
const (
	OnsetRise    = 0.10
	OnsetRiseAbs = 0.01
)

// OnsetMaxGap is the most the use may grow from where an onset is read to
// the first point whose own cost rose, for the onset to be located there:
// a factor of two, one doubling of the load. Stated, not measured.
const OnsetMaxGap = 2

// Onset is where a resource's cost per unit starts rising with its use.
type Onset struct {
	// Value is the use at the onset; with Reached false, the most use read
	// with no rise, the onset being at least that ("not reached, at least
	// X"): the most use read, or, where the cost rose only past a gap in
	// the use (OnsetMaxGap), the most read below the gap.
	Value float64
	// Reached says a rise was read: Value is measured. Seen says any point
	// was read at all.
	Reached, Seen bool
	// Baseline is the median cost of the lowest-use points.
	Baseline float64
}

// Limit is the onset as a limit in the shared minimum's terms: measured
// where it was reached, a lower bound where not, not seen with no point.
func (o Onset) Limit(by Bound) Limit {
	switch {
	case !o.Seen:
		return NotSeen(by)
	case o.Reached:
		return Limit{By: by, Value: o.Value, Source: LimitMeasured}
	}
	return Limit{By: by, Value: o.Value, Source: LimitLowerBound}
}

// OnsetOf reads the onset from points (docs/proposals/shared-knee.md, the
// degradation onset): the baseline is the median cost of the lowest third of
// the points by use, at least OnsetMinPoints of them; the onset is the
// lowest use from which the median cost of every window of OnsetMinPoints
// points above it exceeds the baseline by OnsetRise (OnsetRiseAbs over a
// zero baseline). It reads at most OnsetMinPoints/2 points under the first
// risen one: the safe side. Points with no finite cost or use are
// left out. Where no rise is read, the onset is not reached and is at least
// the most use read. Where the first point whose own cost rose is more than
// OnsetMaxGap above the use the window starts at, the rise is not located:
// the onset is not reached, at least the most use read below that point, so
// a lower bound is never reported as measured.
func OnsetOf(points []UsePoint) Onset {
	var ps []UsePoint
	for _, p := range points {
		if Finite(p.Use) && p.Use >= 0 && Finite(p.Cost) && p.Cost >= 0 {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 {
		return Onset{}
	}
	slices.SortStableFunc(ps, func(a, b UsePoint) int {
		switch {
		case a.Use < b.Use:
			return -1
		case a.Use > b.Use:
			return 1
		}
		return 0
	})
	out := Onset{Seen: true, Value: ps[len(ps)-1].Use}
	nLow := max(len(ps)/3, OnsetMinPoints)
	if len(ps) < nLow+OnsetMinPoints {
		return out
	}
	low := make([]float64, nLow)
	for i := range low {
		low[i] = ps[i].Cost
	}
	out.Baseline = median(low)
	rise := out.Baseline * (1 + OnsetRise)
	if out.Baseline == 0 {
		rise = OnsetRiseAbs
	}
	// Windows of OnsetMinPoints points by use, walked from the top down: the
	// onset is the lowest window from which every window to the most use
	// read has its median past the rise, so a spike at one point is none,
	// and a rise that falls back is none either.
	onset := -1
	window := make([]float64, OnsetMinPoints)
	for i := len(ps) - OnsetMinPoints; i >= nLow; i-- {
		for j := range window {
			window[j] = ps[i+j].Cost
		}
		if !(median(window) > rise) {
			break
		}
		onset = i
	}
	if onset < 0 {
		return out
	}
	// The rise is located only where a point whose own cost rose lies
	// within OnsetMaxGap of the use the onset is read at. Past a gap in the
	// use (points read at low load and again only far above it), the window
	// starts at a point that never rose: the onset is somewhere in the gap,
	// and that point says only how far the cost was read flat.
	first := onset
	for first < len(ps)-1 && !(ps[first].Cost > rise) {
		first++
	}
	if first > onset && !(ps[first].Use <= ps[onset].Use*OnsetMaxGap) {
		out.Value = ps[first-1].Use
		return out
	}
	out.Value, out.Reached = ps[onset].Use, true
	return out
}

// UseFit is a resource's use against the request rate a pod carries:
// Use = Base + PerRate x rate, least squares over the points. OK is false
// with fewer than OnsetMinPoints points, rates that do not vary, or a slope
// that is not positive and at least UseFitMinT standard errors (a use that
// does not grow with load, or noise about a flat one, has no rate at which
// it fills).
type UseFit struct {
	Base, PerRate float64
	Points        int
	OK            bool
}

// UseFitMinT is the least slope a use fit takes, in its standard errors.
// Stated, not measured: two.
const UseFitMinT = 2

// FitUse fits use against rate over points with a finite use and rate.
func FitUse(points []UsePoint) UseFit {
	var ps []UsePoint
	var n, sx, sy, sxx, sxy float64
	for _, p := range points {
		if !Finite(p.Use) || !Finite(p.Rate) || p.Rate < 0 {
			continue
		}
		ps = append(ps, p)
		n++
		sx += p.Rate
		sy += p.Use
		sxx += p.Rate * p.Rate
		sxy += p.Rate * p.Use
	}
	out := UseFit{Points: int(n)}
	den := n*sxx - sx*sx
	if n < OnsetMinPoints || !(den > 0) {
		return out
	}
	out.PerRate = (n*sxy - sx*sy) / den
	out.Base = (sy - out.PerRate*sx) / n
	var sse float64
	for _, p := range ps {
		r := p.Use - out.At(p.Rate)
		sse += r * r
	}
	se := math.Sqrt(sse / (n - 2) / (den / n))
	out.OK = out.PerRate > 0 && Finite(out.PerRate) && Finite(out.Base) && out.PerRate >= UseFitMinT*se
	return out
}

// At is the use the fit projects at rate.
func (f UseFit) At(rate float64) float64 { return f.Base + f.PerRate*rate }

// ResourceModel is what a resource's rows are read from, at any rate: its
// stated or learned capacity and onset, and its use against the load
// (docs/proposals/shared-knee.md, step 6). The controller reads it at the
// cycle's rate, the planner at a what-if's; both call RowAt.
type ResourceModel struct {
	Component string
	Resource  Bound
	Unit      string
	// Full and Onset are the capacity and the degradation onset, in Unit.
	Full, Onset Limit
	// Fit is the use against a pod's request rate; Now the use read last,
	// at NowRate.
	Fit          UseFit
	Now, NowRate float64
	// Pods is, for a request-path component, the pods that carried its load
	// at the last reading (an engine row's is 0: one pod a replica).
	Pods int
	// Basis says what the figures rest on.
	Basis string
}

// perPodRate is the rate one pod of m's component carries when the fleet
// carries fleetRate over replicas replicas: an engine pod's share of the
// replicas, a request-path pod's share of its component's pods.
func (m ResourceModel) perPodRate(fleetRate float64, replicas int) float64 {
	if m.Component != ComponentEngine {
		return fleetRate / float64(max(m.Pods, 1))
	}
	return fleetRate / float64(max(replicas, 1))
}

// fleetPods is the pods of m's component that carry the fleet's rate at
// replicas replicas.
func (m ResourceModel) fleetPods(replicas int) int {
	if m.Component != ComponentEngine {
		return max(m.Pods, 1)
	}
	return max(replicas, 1)
}

// RowsAt is every model's row when the fleet carries fleetRate requests a
// second over replicas replicas of the variant: the planner's what-if at any
// replica count, and the controller's at its own. A row's use and knee are
// one pod's.
func RowsAt(models []ResourceModel, fleetRate float64, replicas int) []ResourceRow {
	rows := make([]ResourceRow, len(models))
	for i, m := range models {
		rows[i] = m.RowAt(m.perPodRate(fleetRate, replicas))
	}
	return rows
}

// FleetKneeOf is the shared knee of the models' rows (RowsAt) in requests a
// second over the fleet at replicas replicas: each row's knee times the pods
// that carry it, an engine row's over the replicas, a request-path row's
// over its own pods, which do not scale with the replicas. FloorOf: a lower
// bound never sets it (KneeOfResources). Divide by replicas for a replica's.
func FleetKneeOf(models []ResourceModel, rows []ResourceRow, replicas int) Least {
	limits := make([]Limit, len(rows))
	for i, r := range rows {
		l := r.Knee
		if l.seen() {
			l.Value *= float64(models[i].fleetPods(replicas))
		}
		limits[i] = l
	}
	return FloorOf(limits...)
}

// RowAt is the model's row at rate per pod: the use the fit projects there
// (the last reading, at its own rate, where the fit is not OK), and the
// knee at the onset (NewResourceRow).
func (m ResourceModel) RowAt(rate float64) ResourceRow {
	use := m.Now
	if m.Fit.OK && Finite(rate) && rate >= 0 && rate != m.NowRate {
		use = m.Fit.At(rate)
	}
	return NewResourceRow(m.Component, m.Resource, m.Unit, use, m.Full, m.Onset, m.Fit, m.Basis)
}

// MemoryCliffMargin is the share of a container's memory limit a memory
// row keeps free: its onset is the limit less this, a hard cap, since past
// the limit the pod is killed rather than slowed. Stated, not measured: 5%.
// MemoryWarnHeadroom is the headroom under which a memory row is flagged
// (MemoryNearLimit): 15%.
const (
	MemoryCliffMargin  = 0.05
	MemoryWarnHeadroom = 0.15
)

// MemoryNearLimit flags a memory row whose headroom to its cliff is under
// MemoryWarnHeadroom.
const MemoryNearLimit Flag = "MemoryNearLimit"

// MemoryOnset is the memory row's onset for a stated limit: the limit less
// MemoryCliffMargin, stated; not seen without a limit.
func MemoryOnset(limit float64, known bool) Limit {
	if !known || !(limit > 0) || !Finite(limit) {
		return NotSeen(BoundMemory)
	}
	return Limit{By: BoundMemory, Value: limit * (1 - MemoryCliffMargin), Source: LimitStated}
}

// RateAt is the rate at which the fit's use reaches use, NaN where the fit
// is not OK; 0 where the base alone is at or past it.
func (f UseFit) RateAt(use float64) float64 {
	if !f.OK || !Finite(use) {
		return math.NaN()
	}
	return max((use-f.Base)/f.PerRate, 0)
}

// ResourceRow is one resource of one component, in the resource's unit
// (Unit), as the planner's API and the controller's log line carry it.
type ResourceRow struct {
	Component string
	Resource  Bound
	Unit      string
	// Use is the use now, or at the rate a what-if prices (UseFit.At).
	Use float64
	// Full is the capacity: stated by the engine's or the pod's
	// configuration, measured where it saturated, or a lower bound.
	Full Limit
	// Onset is where degradation starts below Full (OnsetOf): measured where
	// reached, a lower bound where not.
	Onset Limit
	// Utilization is Use over Full, NaN where Full is not seen; Headroom is
	// 1 - Use / Onset, the share of the onset left, NaN where the onset is
	// not seen. A lower-bound onset gives a headroom that is at least this.
	Utilization float64
	Headroom    float64
	// Knee is the request rate a replica (or a pod) carries at the onset,
	// the limit this row hands the shared minimum, with the onset's source;
	// not seen where no fit converts the use to a rate.
	Knee Limit
	// Basis says, in words, what the figures rest on, and Flags what the
	// row warns of (MemoryNearLimit).
	Basis string
	Flags []Flag
}

// NewResourceRow fills Utilization and Headroom from use, full and onset,
// and the knee from the fit: the rate at which the fitted use reaches the
// onset, of the onset's source.
func NewResourceRow(component string, by Bound, unit string, use float64, full, onset Limit, fit UseFit, basis string) ResourceRow {
	r := ResourceRow{Component: component, Resource: by, Unit: unit, Use: use, Full: full, Onset: onset,
		Utilization: math.NaN(), Headroom: math.NaN(), Knee: NotSeen(by), Basis: basis}
	if full.seen() && full.Value > 0 && Finite(use) {
		r.Utilization = use / full.Value
	}
	if onset.seen() && onset.Value > 0 && Finite(use) {
		r.Headroom = 1 - use/onset.Value
	}
	if onset.seen() {
		if k := fit.RateAt(onset.Value); Finite(k) {
			// A stated onset (a limit less a margin) reaches a rate only
			// through the fit: the knee is derived. A measured or
			// lower-bound onset keeps its source.
			src := onset.Source
			if src == LimitStated {
				src = LimitDerived
			}
			r.Knee = Limit{By: by, Value: k, Source: src}
		}
	}
	if by == BoundMemory && r.Headroom < MemoryWarnHeadroom {
		r.Flags = append(r.Flags, MemoryNearLimit)
	}
	return r
}

// KneeOfResources is the shared knee over rows' knees and the knees the
// caller computes beside them (compute, GPU KV, batch): the minimum over the
// measured, stated and derived ones (FloorOf), so a lower bound read while
// the resource never saturated never sets the knee, which would price the
// fleet at the most it ever carried. Lower bounds are still in the result's
// AtLeast reading: AtLeastOf names the lowest of them, for the "at least"
// marker and the runner-up.
func KneeOfResources(rows []ResourceRow, others ...Limit) Least {
	return FloorOf(kneeLimits(rows, others)...)
}

// AtLeastOf is the lowest lower-bound knee over rows and others, OK false
// where none was read.
func AtLeastOf(rows []ResourceRow, others ...Limit) Least {
	var lbs []Limit
	for _, l := range kneeLimits(rows, others) {
		if l.Source == LimitLowerBound {
			lbs = append(lbs, l)
		}
	}
	return LeastOf(lbs...)
}

// kneeLimits is others, then each row's knee.
func kneeLimits(rows []ResourceRow, others []Limit) []Limit {
	limits := slices.Clone(others)
	for _, r := range rows {
		limits = append(limits, r.Knee)
	}
	return limits
}
