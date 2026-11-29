package whatifapi

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// EstimateNone is an estimate's source where no source could read one: it
// carries no value, only why each refused.
const EstimateNone = "none"

// The calibrations an estimate's band names (EstimateBand.Calibration).
const (
	// EstimateCalibratedClass is a band calibrated on held-out figures of
	// the figure's own statistic and topology.
	EstimateCalibratedClass = "class"
	// EstimateCalibratedPooled is one calibrated on a pool wider than the
	// figure's class: its class had too few recording clusters
	// (whatif.MinCalibrationClusters).
	EstimateCalibratedPooled = "pooled"
	// EstimateCalibratedOwnFit is a trend's band from the trend's own steps,
	// each left out in turn: no calibration covers it, and the steps are of
	// one recording, so it may hold less than it says.
	EstimateCalibratedOwnFit = "own-fit"
)

// trendKey is one trend: a latency family (whatif.EstimateTTFT,
// EstimateTPOT) at one statistic of backtestStats.
type trendKey struct {
	family string
	q      float64
}

// trendSet is a source's measured trends (whatif.FitTrend), by family and
// statistic, fitted on its own steps, or why each was not; pd says the
// fleet is P/D, which sets the role a TTFT's load is per pod of.
type trendSet struct {
	trends map[trendKey]whatif.Trend
	why    map[trendKey]string
	pd     bool
}

// trendsOf is the trends of e's cycles idx, laid out in steps as a
// backtest's test (layoutOf) and excluded as its steps are (excludedOf),
// each judged step's measured statistic (measuredOf, from source) against
// its load per pod (loadPerPod). A statistic is read only where it is
// comparable, finite, and over as many requests as a backtest scores
// (minRequestsFor).
func trendsOf(e *inputsEntry, idx []int, step, settle time.Duration, source string, pd bool) *trendSet {
	ts := &trendSet{trends: map[trendKey]whatif.Trend{}, why: map[trendKey]string{}, pd: pd}
	keys := make([]trendKey, 0, 2*len(backtestStats))
	for _, family := range []string{whatif.EstimateTTFT, whatif.EstimateTPOT} {
		for _, q := range backtestStats {
			keys = append(keys, trendKey{family, q})
		}
	}
	idx = slices.Clone(idx)
	if len(idx) == 0 || len(e.latency) != len(e.series) {
		for _, k := range keys {
			ts.why[k] = "the source carries no measured latency to read a trend from"
		}
		return ts
	}
	slices.SortStableFunc(idx, func(a, b int) int { return e.series[a].At.Compare(e.series[b].At) })
	points := map[trendKey][]whatif.TrendPoint{}
	steps, changes, first := layoutOf(e, idx, step, 0, source)
	for _, st := range steps {
		if st.anchor < 0 || len(st.window) == 0 {
			continue
		}
		in := stepInputsOf(seriesAt(e.series, st.window), 0)
		if !(in.rate > 0) {
			continue
		}
		if why, _ := excludedOf(e, in, st, changes, first, settle, pd); why != "" {
			continue
		}
		m := measuredOf(e.latency[st.anchor], source, st.windowSeconds, pd)
		for i, q := range backtestStats {
			add := func(family string, v *float64, why string, requests float64) {
				x, ok := loadPerPod(family, pd, in.rate, in.prefill, in.decode)
				if !ok || v == nil || math.IsInf(*v, 0) || why != "" || requests < minRequestsFor(q) {
					return
				}
				k := trendKey{family, q}
				points[k] = append(points[k], whatif.TrendPoint{X: x, Y: *v})
			}
			add(whatif.EstimateTTFT, m.ttft[i], m.ttftWhy[i], m.requests)
			add(whatif.EstimateTPOT, m.tpot[i], m.tpotWhy[i], m.tpotRequests)
		}
	}
	for _, k := range keys {
		t, why, ok := whatif.FitTrend(points[k])
		if ok {
			ts.trends[k] = t
		} else {
			ts.why[k] = why
		}
	}
	return ts
}

// loadPerPod is a step's load per pod for a latency family: a P/D TTFT's
// over its prefill pods, any other over its decode pods (an aggregated
// pod serves both roles). ok is false with no pod of that role.
func loadPerPod(family string, pd bool, rate float64, prefill, decode int) (float64, bool) {
	pods := decode
	if family == whatif.EstimateTTFT && pd {
		pods = prefill
	}
	if pods <= 0 || !(rate >= 0) {
		return 0, false
	}
	return rate / float64(pods), true
}

// attach sets every latency figure of the backtest step s its estimate.
func (ts *trendSet) attach(s *BacktestStep) {
	for i := range s.TTFT {
		q, _ := parseStatistic("", s.TTFT[i].Statistic)
		x, ok := loadPerPod(whatif.EstimateTTFT, ts.pd, s.Rate, s.Prefill, s.Decode)
		s.TTFT[i].Predicted.Estimate = ts.estimate(s.TTFT[i].Predicted, whatif.EstimateTTFT, q, x, ok, s.Prefill, shareOrZero(s.KneeShare))
	}
	for i := range s.TPOT {
		q, _ := parseStatistic("", s.TPOT[i].Statistic)
		x, ok := loadPerPod(whatif.EstimateTPOT, ts.pd, s.Rate, s.Prefill, s.Decode)
		s.TPOT[i].Predicted.Estimate = ts.estimate(s.TPOT[i].Predicted, whatif.EstimateTPOT, q, x, ok, s.Prefill, 0)
	}
}

// estimate is f's estimate, a figure of family at statistic q, at load per
// pod x (xOK false where the fleet has no pod of the role) on a fleet of
// prefill pods: f's own value where the model priced it, else the trend's,
// else nothing, each with why the sources above it refused, and the band
// calibrated for its source and class in the envelope
// (whatif.Envelope.EstimateBand, classOf), or the trend's own. share is
// the rate over the fleet's knee (0 where none priced): a TTFT the
// planner's own model priced at whatif.NearKneeShare of it or more is
// nearKnee's.
func (ts *trendSet) estimate(f Figure, family string, q, x float64, xOK bool, prefill int, share float64) *Estimate {
	env := whatif.DefaultEnvelope()
	stat := whatif.StatisticName(q)
	class := ts.classOf(f, prefill)
	if f.Value != nil && family == whatif.EstimateTTFT && share >= whatif.NearKneeShare &&
		!slices.Contains(f.Flags, string(whatif.RankMixtureTTFT)) {
		return nearKnee(env, f, stat, class)
	}
	if f.Value != nil {
		e := &Estimate{Value: ptr(*f.Value), Unit: unitSeconds, Source: string(whatif.EstimateModel)}
		if r, ok := env.EstimateBand(whatif.EstimateModel, "", family, stat, class); ok {
			e.Band = bandOf(*f.Value, r.Q, "", calibrationOf(r, stat), r.Clusters)
		} else {
			e.Reason = noBandWords
		}
		return e
	}
	var reasons []string
	e := &Estimate{Unit: unitSeconds, Source: EstimateNone}
	if f.Refused != nil {
		e.ModelRefused = f.Refused.Reason
		reasons = append(reasons, "the model refused it ("+f.Refused.Reason+")")
	} else {
		reasons = append(reasons, "the model priced no figure")
	}
	t, ok := ts.trends[trendKey{family, q}]
	switch {
	case !ok:
		why := ts.why[trendKey{family, q}]
		if why == "" {
			why = fmt.Sprintf("the source's %s %s is not read", stat, strings.ToUpper(family))
		}
		reasons = append(reasons, "no trend: "+why)
	case !xOK:
		reasons = append(reasons, "no trend: the fleet has no pod of the role its load is per pod of")
	default:
		v, src, side, why, ok := t.At(x)
		if !ok {
			reasons = append(reasons, "no trend: "+why)
			break
		}
		e.Value, e.Source, e.Bound = ptr(v), string(src), string(side)
		reasons = append(reasons, fmt.Sprintf("read off the source's own %d measured steps against load per pod", t.Points))
		if why != "" {
			reasons = append(reasons, why)
		}
		if r, ok := env.EstimateBand(src, side, family, stat, class); ok {
			e.Band = bandOf(v, r.Q, side, calibrationOf(r, stat), r.Clusters)
		} else if oq, ok := t.OwnQuantile(); ok {
			e.Band = bandOf(v, oq, side, EstimateCalibratedOwnFit, 0)
		} else {
			reasons = append(reasons, noBandWords)
		}
	}
	e.Reason = strings.Join(reasons, "; ")
	return e
}

// nearKneeWords is the reason of an estimate near the knee.
var nearKneeWords = fmt.Sprintf("near an uncertain knee (at %g or more of the knee the model's queue term is not reliable)", whatif.NearKneeShare)

// nearKnee is the estimate of a TTFT f the planner's own model priced near
// its knee (whatif.EstimateNearKnee), of statistic stat and class: its
// value with the band calibrated for the source, else a bound from below
// at its no-queue floor, else its value with no band.
func nearKnee(env whatif.Envelope, f Figure, stat string, class map[string]string) *Estimate {
	e := &Estimate{Value: ptr(*f.Value), Unit: unitSeconds, Source: string(whatif.EstimateNearKnee), Reason: nearKneeWords}
	if r, ok := env.EstimateBand(whatif.EstimateNearKnee, "", whatif.EstimateTTFT, stat, class); ok {
		e.Band = bandOf(*f.Value, r.Q, "", calibrationOf(r, stat), r.Clusters)
		return e
	}
	if f.Floor != nil && *f.Floor > 0 {
		e.Value, e.Bound = ptr(*f.Floor), string(whatif.AtLeast)
		e.Reason += "; no band calibrated for it: at least its no-queue floor"
		if r, ok := env.EstimateBand(whatif.EstimateNearKnee, whatif.AtLeast, whatif.EstimateTTFT, stat, class); ok {
			e.Band = bandOf(*f.Floor, r.Q, whatif.AtLeast, calibrationOf(r, stat), r.Clusters)
		}
		return e
	}
	e.Reason += "; " + noBandWords
	return e
}

// shareOrZero is a knee share, 0 where none priced.
func shareOrZero(s *float64) float64 {
	if s == nil {
		return 0
	}
	return *s
}

// noBandWords is the reason of an estimate with no band.
var noBandWords = fmt.Sprintf("no band: fewer than %d recording clusters calibrate one for it", whatif.MinCalibrationClusters)

// calibrationOf is what the row r calibrates a figure of statistic stat
// on: a cell of its class at its statistic, or a pool.
func calibrationOf(r whatif.EstimateBandRow, stat string) string {
	if r.Axis != "" && r.Statistic == stat {
		return EstimateCalibratedClass
	}
	return EstimateCalibratedPooled
}

// classOf is the class axes the planner reads off the figure f on a fleet
// of prefill pods (whatif.AxisRole, AxisVP, AxisPrefillPods), with the
// class matrix's values: V_P learned where f is priced without
// VPLowerBound, a lower bound queued where priced with it, never queued
// where refused with it; no V where refused without it.
func (ts *trendSet) classOf(f Figure, prefill int) map[string]string {
	c := map[string]string{whatif.AxisRole: "agg"}
	if !ts.pd {
		return c
	}
	c[whatif.AxisRole] = "pd"
	lb := string(whatif.VPLowerBound)
	switch {
	case f.Value != nil && slices.Contains(f.Flags, lb):
		c[whatif.AxisVP] = "lb-queued"
	case f.Value != nil:
		c[whatif.AxisVP] = "learned"
	case f.Refused != nil && slices.Contains(f.Refused.Flags, lb):
		c[whatif.AxisVP] = "lb-never"
	}
	switch {
	case prefill == 1:
		c[whatif.AxisPrefillPods] = "single"
	case prefill > 1:
		c[whatif.AxisPrefillPods] = "multi"
	}
	return c
}

// bandOf is the band of value v at log quantile q (whatif.EstimateBounds),
// on the wire.
func bandOf(v, q float64, side whatif.BoundSide, calibration string, clusters int) *EstimateBand {
	lo, hi := whatif.EstimateBounds(v, q, side)
	b := &EstimateBand{Lo: lo, Spread: math.Exp(q) - 1, Coverage: whatif.EstimateCoverage, Calibration: calibration, Clusters: clusters}
	if !math.IsInf(hi, 1) {
		b.Hi = ptr(hi)
	}
	return b
}

// entryTrends is e's own measured trends over every cycle it holds
// (trendsOf, at the backtest's default step and settle, from the router's
// latency where any cycle holds it): one pass over its cycles, read again
// for each plan, which the plans' cache keeps.
func entryTrends(e *inputsEntry) *trendSet {
	idx := make([]int, len(e.series))
	for i := range idx {
		idx[i] = i
	}
	source := MeasuredEngine
	if len(e.latency) == len(e.series) && slices.ContainsFunc(e.latency, func(l LatencySample) bool {
		return l.Router != nil && len(l.Router.TTFTBuckets) > 0
	}) {
		source = MeasuredRouter
	}
	return trendsOf(e, idx, DefaultBacktestStep, DefaultBacktestSettle, source, e.doc.Fleet.Prefill != nil)
}

// estimate sets the plan's TTFT and TPOT at its rate their estimates, at
// the fleet k prices, read off the source's own trends (entryTrends);
// share is the rate over the lower knee, 0 where none priced.
func (p *planner) estimate(out *PlanResponse, k Knobs, rate, share float64) {
	ts := entryTrends(p.e)
	f := &out.TTFT.Line.AtRate.Figure
	x, ok := loadPerPod(whatif.EstimateTTFT, ts.pd, rate, k.Prefill, k.Decode)
	f.Estimate = ts.estimate(*f, whatif.EstimateTTFT, k.TTFTPercentile, x, ok, k.Prefill, share)
	if t := out.TPOT; t != nil {
		x, ok := loadPerPod(whatif.EstimateTPOT, ts.pd, rate, k.Prefill, k.Decode)
		t.AtRate.Figure.Estimate = ts.estimate(t.AtRate.Figure, whatif.EstimateTPOT, k.TPOTPercentile, x, ok, k.Prefill, 0)
	}
}
