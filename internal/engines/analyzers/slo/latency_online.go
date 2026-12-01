package slo

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// SwitchOnlineLatency is the replay switch for the online latency learner
// (llm-d-incubation/llm-d-scaling-manager#169): on, the analyzer publishes a
// TTFT and a TPOT for every model it judges, every cycle a recent router (or,
// with none, engine) reading stands, whether or not a model of its own priced
// one, and may size a variant its own model left with no data.
//
//   - The figure at the running fleet is the anchor: an exponentially
//     weighted mean (onlineAnchorTau) of ln of the measured figure, per
//     statistic, with a band from the recent dispersion of the readings
//     about it (whatif.OnlineAnchor), published under learner "online" with
//     reason "anchored". It needs no fitted line, so a light load, where
//     every pod sits below the ITL band, publishes too.
//   - The load-invariant parameters are learned online from the same rows
//     (whatif.OnlineLine, recursive least squares with forgetting,
//     onlineParamTau): the decode batch's ITL line, ITL = α + β·n, n the
//     batch per decode pod (prefill.DecodeBatch); and the prefill pod's
//     unshared work on its effective prompt, S = s0 + c·P, read where its
//     engine queue was empty (prefill.QueueFreeWork). The request mix (P)
//     is an input, not a parameter.
//   - A figure at another pod count is the anchor plus the model's delta: β
//     times the change in the batch per pod for a TPOT, the processor-sharing
//     sojourn S/(1 − λS) at the new load per pod less at the current one for
//     a TTFT. A slope not identified (too few readings, too little batch
//     spread) is the last identified one, as a prior with its band doubled
//     (reason slope-prior); with none, no slope is assumed: more pods read at
//     most the anchor, fewer pods have no upper bound.
//   - Sizing, only where the analyzer's own model left a variant no-data:
//     the least pod count whose band's upper bound meets the target. A count
//     below the running one only where every term is identified and the load
//     per pod asked lies inside the range learned; otherwise a variant the
//     upper bound meets the target at its running count stays no-data, so
//     an anchored or prior-only figure never holds or shrinks a fleet.
//
// Off from the constructor; the planner's replay turns it on
// (learnreplay.PlannerSwitches), so a replay of a recording runs the same
// learner over the same cycles. The analyzer only observes (the engine
// excludes slo from the composite), so on it moves this analyzer's series
// and its own demand and target series, never a replica count.
const SwitchOnlineLatency = "slo-online-latency"

const (
	// onlineAnchorTau is the anchor's forgetting time constant: four 15 s
	// cycles, over router readings that are themselves 5-minute windows.
	onlineAnchorTau = time.Minute
	// onlineParamTau is the parameters' forgetting time constant, the joint
	// window's retention (prefill.JointWindow).
	onlineParamTau = time.Hour
	// onlineAnchorMaxAge is how long an anchor not read again is published:
	// two router windows.
	onlineAnchorMaxAge = 10 * time.Minute
	// onlineBandLag is how far ahead a figure's band is calibrated, its
	// readings scored against the anchor as it stood one router window
	// before (whatif.OnlineAnchor.Lag): the router's windows of 15 s cycles
	// overlap, so a band read cycle on cycle holds the next cycle and not
	// the next window (on the client day 41 % of TTFT p90 figures five
	// minutes on, where it reads 80 % at this lag). onlineBandTau is the
	// forgetting of that spread: half an hour of windows.
	onlineBandLag = time.Duration(defaultRouterWindowSeconds) * time.Second
	onlineBandTau = 30 * time.Minute
	// onlineBandFloor is the least anchor band, in log units: 5 %.
	onlineBandFloor = 0.05
	// onlineMinEff is the fewest effective readings a slope is identified
	// from, and onlineMinSpread the least relative spread of x
	// (prefill.JointWindow's spread rule).
	onlineMinEff    = 10
	onlineMinSpread = 0.1
	// onlineMaxAskFactor bounds the pod counts searched, as the prefill ask
	// does (maxPrefillAskFactor).
	onlineMaxAskFactor = maxPrefillAskFactor
)

// The reasons of an online figure: the published one is anchored; a sized
// one names what its delta rests on.
const (
	onlineReasonAnchored   = "anchored"
	onlineReasonModel      = "model"
	onlineReasonSlopePrior = "slope-prior"
	onlineReasonBound      = "bound"
)

// reasonOnlineSized is the Reason of a variant sized by the online learner.
const reasonOnlineSized = "slo-online"

// onlineModel is one model's online latency state, keyed namespace|model.
type onlineModel struct {
	// anchors is each measured figure's anchor, by objective|statistic.
	anchors map[string]*whatif.OnlineAnchor
	// itl is the decode batch's ITL line, x the batch per pod; work the
	// prefill pod's unshared work on its effective prompt; load the same
	// work on the load per prefill pod, read only for the range of loads
	// learned.
	itl, work, load whatif.OnlineLine
	// batch and lambda are the operating point's batch per decode pod and
	// request rate per prefill pod, anchors of their own.
	batch, lambda whatif.OnlineAnchor
	// prompt is the operating point's effective prompt.
	prompt whatif.OnlineAnchor
	// slopePrior is the last identified β and when.
	slopePrior   float64
	slopePriorAt time.Time
	// tag is the engines the parameters were learned on: a change forgets
	// them.
	tag  string
	seen time.Time
}

func newOnlineModel() *onlineModel {
	m := &onlineModel{anchors: map[string]*whatif.OnlineAnchor{}}
	m.resetParams()
	m.batch.Tau, m.lambda.Tau, m.prompt.Tau = onlineAnchorTau, onlineAnchorTau, onlineAnchorTau
	return m
}

func (m *onlineModel) resetParams() {
	m.itl = whatif.OnlineLine{Tau: onlineParamTau}
	m.work = whatif.OnlineLine{Tau: onlineParamTau}
	m.load = whatif.OnlineLine{Tau: onlineParamTau}
	m.slopePrior, m.slopePriorAt = 0, time.Time{}
}

func (m *onlineModel) anchor(objective, statistic string) *whatif.OnlineAnchor {
	k := objective + "|" + statistic
	a := m.anchors[k]
	if a == nil {
		a = &whatif.OnlineAnchor{Tau: onlineAnchorTau, Lag: onlineBandLag, VarTau: onlineBandTau}
		m.anchors[k] = a
	}
	return a
}

// onlineCycle is what one cycle's online pass read and gave, for its log
// line and the sizing.
type onlineCycle struct {
	ttftVariant, tpotVariant string
	source                   string
	predicted                []metrics.SLOPrediction
	tpotAsk, ttftAsk         int
	tpotReason, ttftReason   string
}

// onlineStat is a statistic the online learner anchors: its name and
// quantile (0 the mean).
type onlineStat struct {
	name string
	q    float64
}

// onlineStats is the statistics anchored for an objective: the published
// ones, and the TTFT objective's own percentile where it is another.
func onlineStats(objective string, slo *config.SLOPolicy) []onlineStat {
	out := []onlineStat{{constants.SLOStatisticMean, 0}, {constants.SLOStatisticP90, 0.9}, {constants.SLOStatisticP95, 0.95}}
	if objective == constants.SLOObjectiveTTFT && slo != nil && slo.TTFT != nil {
		if p := slo.TTFTPercentile(); p != 90 && p != 95 && p > 0 && p < 100 {
			out = append(out, onlineStat{"p" + strconv.Itoa(p), float64(p) / 100})
		}
	}
	return out
}

// routerFigure is the router's measured figure of objective at statistic s
// over its window, as the planner reads a step's (whatif.LatencyHistOf): the
// mean from the histogram's sum and count, a percentile from its buckets,
// each from at least minSamples requests.
func routerFigure(rl *domain.RouterLatency, objective string, s onlineStat) (float64, bool) {
	if rl == nil || !(rl.WindowSeconds > 0) {
		return 0, false
	}
	buckets, sum, count := rl.TTFTBuckets, rl.TTFTSumRate, rl.TTFTCountRate
	if objective == constants.SLOObjectiveTPOT {
		buckets, sum, count = rl.TPOTBuckets, rl.TPOTSumRate, rl.TPOTCountRate
	}
	if s.q == 0 {
		if count*rl.WindowSeconds < minSamples(0) || !(sum > 0) {
			return 0, false
		}
		return sum / count, true
	}
	h, ok := whatif.LatencyHistOf(buckets)
	if !ok || h.Total*rl.WindowSeconds < minSamples(int(math.Round(s.q*100))) {
		return 0, false
	}
	v := h.Quantile(s.q)
	return v, v > 0 && !math.IsInf(v, 0)
}

// onlineVariants is the model's TTFT variant (its one serving prefill
// variant on P/D, its one serving variant otherwise) and its TPOT variant
// (its one serving generating variant), "" where not exactly one serves.
func onlineVariants(fleet fleetReading) (ttft, tpot string) {
	var prefills, generating []string
	for _, vs := range fleet.variants {
		if fleet.ready[vs.VariantName] == 0 {
			continue
		}
		if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
			prefills = append(prefills, vs.VariantName)
		} else {
			generating = append(generating, vs.VariantName)
		}
	}
	if len(generating) == 1 {
		tpot = generating[0]
	}
	switch {
	case fleet.disaggregated && len(prefills) == 1:
		ttft = prefills[0]
	case !fleet.disaggregated:
		ttft = tpot
	}
	return ttft, tpot
}

// servingRows is the Ready, non-pool rows of variant.
func servingRows(input domain.AnalyzerInput, variant string) []domain.ReplicaMetrics {
	var out []domain.ReplicaMetrics
	for _, rm := range input.ReplicaMetrics {
		if rm.VariantName == variant && rm.Ready && !rm.FromWarmPool {
			out = append(out, rm)
		}
	}
	return out
}

// observeOnline folds the cycle into the model's online state and returns
// the cycle's figures at the running fleet, and the asks the sizing reads;
// nil with the switch off. excluded names the objectives whose window a
// transient excludes: their anchors are not read this cycle.
func (a *Analyzer) observeOnline(input domain.AnalyzerInput, fleet fleetReading, rl *domain.RouterLatency,
	slo *config.SLOPolicy, excluded map[string]bool, now time.Time) *onlineCycle {
	if !a.onlineLatency {
		return nil
	}
	out := &onlineCycle{source: "router"}
	out.ttftVariant, out.tpotVariant = onlineVariants(fleet)
	var ttftRows, tpotRows []domain.ReplicaMetrics
	if out.ttftVariant != "" {
		ttftRows = servingRows(input, out.ttftVariant)
	}
	if out.tpotVariant != "" {
		tpotRows = servingRows(input, out.tpotVariant)
	}
	st := &prefill.Settle{View: a.settleView(), Model: utils.GetNamespacedKey(input.Namespace, input.ModelID)}
	sglang := out.ttftVariant != "" && a.sglang(input, []string{out.ttftVariant})
	var tag strings.Builder
	for _, v := range []string{out.ttftVariant, out.tpotVariant} {
		for _, vs := range fleet.variants {
			if vs.VariantName == v {
				tag.WriteString(vs.AcceleratorName + "|" + a.engineParams(input.Namespace, input.ModelID, v).ArgsTag() + "|")
			}
		}
	}
	// With no router reading, the engines' means stand for the mean.
	engine := map[string]float64{}
	if rl == nil {
		out.source = "engine"
		if v, ok := meanITL(tpotRows); ok {
			engine[constants.SLOObjectiveTPOT] = v
		}
		if fleet.disaggregated {
			p, pOK := decodeEngineTTFT(ttftRows)
			d, dOK := decodeEngineTTFT(tpotRows)
			if pOK && dOK {
				engine[constants.SLOObjectiveTTFT] = p + d
			}
		} else if v, ok := decodeEngineTTFT(ttftRows); ok {
			engine[constants.SLOObjectiveTTFT] = v
		}
	}

	key := reportModel(input.Namespace, input.ModelID)
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.online[key]
	if m == nil {
		m = newOnlineModel()
		a.online[key] = m
	}
	m.seen = now
	if t := tag.String(); t != "" && t != m.tag {
		if m.tag != "" {
			m.resetParams()
		}
		m.tag = t
	}
	// The parameters, from every row that reads.
	var batchSum float64
	batchN := 0
	for _, rm := range tpotRows {
		if k, itlv, ok := prefill.DecodeBatch(rm, st, now); ok {
			m.itl.Observe(now, k, itlv)
			batchSum += k
			batchN++
		}
	}
	if batchN > 0 {
		m.batch.Observe(now, batchSum/float64(batchN))
	}
	var lamSum, promptSum float64
	lamN := 0
	for _, rm := range ttftRows {
		if s, rho, p, ok := prefill.QueueFreeWork(rm, st, now, sglang); ok && s > 0 {
			m.work.Observe(now, p, s)
			m.load.Observe(now, rho/s, s)
			lamSum += rho / s
			promptSum += p
			lamN++
		}
	}
	if lamN > 0 {
		m.lambda.Observe(now, lamSum/float64(lamN))
		m.prompt.Observe(now, promptSum/float64(lamN))
	}
	if f, ok := m.itl.Fit(now, onlineMinEff, onlineMinSpread); ok && f.Identified && f.Slope > 0 {
		m.slopePrior, m.slopePriorAt = f.Slope, now
	}

	// The anchors, and the figures at the running fleet.
	for _, objective := range []string{constants.SLOObjectiveTTFT, constants.SLOObjectiveTPOT} {
		variant := out.ttftVariant
		if objective == constants.SLOObjectiveTPOT {
			variant = out.tpotVariant
		}
		if variant == "" {
			continue
		}
		for _, s := range onlineStats(objective, slo) {
			if rl == nil && s.q != 0 {
				continue
			}
			an := m.anchor(objective, s.name)
			if !excluded[objective] {
				if rl != nil {
					if v, ok := routerFigure(rl, objective, s); ok {
						an.Observe(now, v)
					}
				} else if v, ok := engine[objective]; ok {
					an.Observe(now, v)
				}
			}
			v, ok := an.Value()
			if !ok || now.Sub(an.At()) > onlineAnchorMaxAge {
				continue
			}
			q := an.Q(onlineBandFloor)
			out.predicted = append(out.predicted, metrics.SLOPrediction{Objective: objective, Variant: variant,
				Statistic: s.name, Learner: learn.Online, Seconds: v,
				Band: &metrics.SLOPredictionBand{Lower: v * math.Exp(-q), Upper: v * math.Exp(q),
					Calibration: whatif.EstimateCalibratedOwnFit, Reason: onlineReasonAnchored}})
		}
	}

	// The asks, against each objective's target.
	if slo != nil && slo.TPOT != nil && out.tpotVariant != "" {
		out.tpotAsk, out.tpotReason = m.ask(constants.SLOObjectiveTPOT, onlineStat{constants.SLOStatisticMean, 0},
			slo.TPOT.Target.Seconds(), fleet.ready[out.tpotVariant], now)
	}
	if slo != nil && slo.TTFT != nil && out.ttftVariant != "" {
		p := slo.TTFTPercentile()
		out.ttftAsk, out.ttftReason = m.ask(constants.SLOObjectiveTTFT, onlineStat{"p" + strconv.Itoa(p), float64(p) / 100},
			slo.TTFT.Target.Seconds(), fleet.ready[out.ttftVariant], now)
	}
	return out
}

// onlineExcludes says a window excluded for reason (noteTransient) is not
// read into the anchors: one that covered a starting replica or a fleet at
// zero waited out capacity the running fleet does not describe. A window
// excluded only because the analyzer did not watch the cycle before
// (constants.SLOExcludedUnobserved) is still what the router measured.
func onlineExcludes(reason string) bool {
	return reason != "" && reason != constants.SLOExcludedUnobserved
}

// meanITL is the rows' mean ITL, request-rate weighted where every row
// reads a rate.
func meanITL(rows []domain.ReplicaMetrics) (float64, bool) {
	var sum, w float64
	for _, rm := range rows {
		if !rm.AvgITLKnown || !(rm.AvgITL > 0) || math.IsInf(rm.AvgITL, 0) {
			continue
		}
		wt := 1.0
		if rm.RequestRateKnown && rm.RequestRate > 0 && whatif.Finite(rm.RequestRate) {
			wt = rm.RequestRate
		}
		sum += wt * rm.AvgITL
		w += wt
	}
	if !(w > 0) {
		return 0, false
	}
	return sum / w, true
}

// onlineFigure is a figure at another pod count: its value and band, and
// what its delta rests on (onlineReasonModel, SlopePrior or Bound). hi is
// +Inf where no upper bound holds. inRange says the load per pod asked lies
// inside the range the parameters were learned over.
type onlineFigure struct {
	value, lo, hi float64
	reason        string
	inRange       bool
}

// at is the figure of objective at statistic s on n pods of the role whose
// running count is n0. Locked.
func (m *onlineModel) at(objective string, s onlineStat, n, n0 int, now time.Time) (onlineFigure, bool) {
	an := m.anchors[objective+"|"+s.name]
	if an == nil || n < 1 || n0 < 1 {
		return onlineFigure{}, false
	}
	A, ok := an.Value()
	if !ok || now.Sub(an.At()) > onlineAnchorMaxAge {
		return onlineFigure{}, false
	}
	eq := math.Exp(an.Q(onlineBandFloor))
	// The delta scales with the statistic as the anchors stand: a tail
	// stretches with its mean.
	ratio := 1.0
	if s.q != 0 {
		if mean := m.anchors[objective+"|"+constants.SLOStatisticMean]; mean != nil {
			if mv, ok := mean.Value(); ok && mv > 0 {
				ratio = A / mv
			}
		}
	}
	if n == n0 {
		return onlineFigure{value: A, lo: A / eq, hi: A * eq, reason: onlineReasonAnchored, inRange: true}, true
	}
	// A one-sided bound where no delta is known: more pods read at most
	// the anchor, fewer have no upper bound.
	bound := func() (onlineFigure, bool) {
		if n > n0 {
			return onlineFigure{value: A, lo: 0, hi: A * eq, reason: onlineReasonBound}, true
		}
		return onlineFigure{value: A, lo: A / eq, hi: math.Inf(1), reason: onlineReasonBound}, true
	}
	scale := float64(n0) / float64(n)
	var dlo, dmid, dhi float64
	reason := onlineReasonModel
	inRange := false
	switch objective {
	case constants.SLOObjectiveTPOT:
		k0, ok := m.batch.Value()
		if !ok {
			return bound()
		}
		dk := k0*scale - k0
		f, fitOK := m.itl.Fit(now, onlineMinEff, onlineMinSpread)
		beta, se := 0.0, 0.0
		switch {
		case fitOK && f.Identified:
			beta, se = max(0, f.Slope), f.SlopeSE
			k := k0 * scale
			inRange = k >= f.XMean-2*f.XSD && k <= f.XMean+2*f.XSD
		case m.slopePrior > 0:
			beta, se, reason = m.slopePrior, m.slopePrior, onlineReasonSlopePrior
		default:
			return bound()
		}
		b0, b1 := max(0, beta-whatif.OnlineZ80*se), beta+whatif.OnlineZ80*se
		dmid = beta * dk * ratio
		dlo, dhi = min(b0*dk, b1*dk)*ratio, max(b0*dk, b1*dk)*ratio
	case constants.SLOObjectiveTTFT:
		lam0, ok := m.lambda.Value()
		if !ok {
			return bound()
		}
		f, fitOK := m.work.Fit(now, onlineMinWorkReadings, onlineMinSpread)
		if !fitOK || f.NEff < onlineMinWorkReadings {
			return bound()
		}
		S, se := f.Mean, f.MeanSE
		if f.Identified {
			if p, ok := m.prompt.Value(); ok {
				if v := f.Intercept + f.Slope*p; v > 0 {
					S = v
				}
			}
		}
		lam := lam0 * scale
		sojourn := func(s, l float64) float64 {
			if l*s >= 1 {
				return math.Inf(1)
			}
			return s / (1 - l*s)
		}
		delta := func(s float64) float64 { return sojourn(s, lam) - sojourn(s, lam0) }
		s0, s1 := max(0, S-whatif.OnlineZ80*se), S+whatif.OnlineZ80*se
		dmid = delta(S) * ratio
		dlo, dhi = min(delta(s0), delta(s1))*ratio, max(delta(s0), delta(s1))*ratio
		if lf, ok := m.load.Fit(now, onlineMinWorkReadings, 0); ok {
			inRange = lam >= lf.XMean-2*lf.XSD && lam <= lf.XMean+2*lf.XSD && lf.NEff >= onlineMinEff
		}
	default:
		return onlineFigure{}, false
	}
	v := A + dmid
	lo, hi := max(0, A+dlo)/eq, (A+dhi)*eq
	if math.IsNaN(v) || math.IsInf(v, 0) || !(v > 0) {
		return onlineFigure{value: A, lo: lo, hi: math.Inf(1), reason: reason}, true
	}
	return onlineFigure{value: v, lo: lo, hi: hi, reason: reason, inRange: inRange}, true
}

// onlineMinWorkReadings is the fewest effective queue-free readings the
// prefill pod's unshared work is read from: the joint window's
// (prefill.MinJointReadings).
const onlineMinWorkReadings = prefill.MinJointReadings

// ask is the least pod count of the role, running n0, whose figure of
// objective at statistic s has its upper bound at or under target, and
// what it rests on; 0 where none is asked. A count above n0 rests on the
// upper bound alone; one at or below n0 only on terms all identified
// (onlineReasonModel) with the load per pod inside the range learned, so an
// anchored, prior or bound figure never holds or shrinks a fleet. Locked.
func (m *onlineModel) ask(objective string, s onlineStat, target float64, n0 int, now time.Time) (int, string) {
	if !(target > 0) || n0 < 1 {
		return 0, ""
	}
	cur, ok := m.at(objective, s, n0, n0, now)
	if !ok {
		return 0, ""
	}
	if cur.hi > target {
		for n := n0 + 1; n <= onlineMaxAskFactor*n0; n++ {
			if f, ok := m.at(objective, s, n, n0, now); ok && f.hi <= target {
				return n, f.reason
			}
		}
		return 0, ""
	}
	// Met at the running count: a smaller count only on an identified
	// model inside the range learned.
	least := 0
	for n := n0 - 1; n >= 1; n-- {
		f, ok := m.at(objective, s, n, n0, now)
		if !ok || f.reason != onlineReasonModel || !f.inRange || f.hi > target {
			break
		}
		least = n
	}
	if least == 0 {
		return 0, ""
	}
	return least, onlineReasonModel
}

// sizeOnline sets the online asks on the variants the analyzer's own model
// left no-data: decode (or the serving variant) at its demand over the TPOT
// ask, prefill at the arrival rate over the TTFT ask, as sizePrefill does;
// an aggregated variant both objectives ask for takes the larger.
func sizeOnline(result *domain.AnalyzerResult, c *onlineCycle, arrival float64) {
	if c == nil {
		return
	}
	for i := range result.VariantCapacities {
		vc := &result.VariantCapacities[i]
		if vc.Reason != domain.ReasonNoData {
			continue
		}
		ask := 0
		if vc.VariantName == c.tpotVariant && vc.TotalDemand > 0 && whatif.Finite(vc.TotalDemand) {
			ask = c.tpotAsk
		}
		prefillRole := domain.CanonicalRole(vc.Role) == domain.RolePrefill
		if vc.VariantName == c.ttftVariant && !prefillRole {
			ask = max(ask, c.ttftAsk)
		}
		switch {
		case prefillRole && vc.VariantName == c.ttftVariant && c.ttftAsk > 0 && arrival > 0 && whatif.Finite(arrival):
			vc.TotalDemand = arrival
			vc.PerReplicaCapacity = arrival / float64(c.ttftAsk)
			if result.RoleDemand == nil {
				result.RoleDemand = map[string]float64{}
			}
			result.RoleDemand[domain.RolePrefill] = arrival
		case !prefillRole && ask > 0 && vc.TotalDemand > 0 && whatif.Finite(vc.TotalDemand):
			vc.PerReplicaCapacity = vc.TotalDemand / float64(ask)
		default:
			continue
		}
		vc.Reason = reasonOnlineSized
		if vc.ObservedReplicas > 0 {
			vc.Utilization = vc.TotalDemand / (float64(vc.ObservedReplicas) * vc.PerReplicaCapacity)
		}
	}
}

// logOnline is the online learner's line in the cycle log.
func logOnline(logger logr.Logger, input domain.AnalyzerInput, c *onlineCycle) {
	log := logger.V(logging.VERBOSE)
	if c == nil || !log.Enabled() {
		return
	}
	figures := make([]string, 0, len(c.predicted))
	for _, p := range c.predicted {
		figures = append(figures, p.Objective+"/"+p.Statistic+"="+strconv.FormatFloat(p.Seconds, 'g', 4, 64))
	}
	slices.Sort(figures)
	log.Info("slo-online",
		"modelID", input.ModelID, "namespace", input.Namespace, "source", c.source,
		"ttftVariant", c.ttftVariant, "tpotVariant", c.tpotVariant, "figures", figures,
		"ttftAsk", c.ttftAsk, "ttftAskReason", c.ttftReason, "tpotAsk", c.tpotAsk, "tpotAskReason", c.tpotReason)
}
