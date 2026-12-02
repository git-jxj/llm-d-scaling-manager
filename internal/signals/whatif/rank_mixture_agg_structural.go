package whatif

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// The aggregated model's structural level (RankMixtureOptions.AggStructural),
// off by default and QueueRankMixtureAgg's only. On an aggregated pod most of
// a TTFT outside the engine queue is work a whole-prompt token costs (the
// router's render call and the engine's own tokenisation), and v2agg's Z
// fits that work as lines between steps in the step's mean prompt, which take
// the fit window's mix and load into their intercepts. The level replaces
// those lines' mean, at a step, by
//
//	T = F + hop + Q + c_u u + c_c c        (AggStructuralOn)
//
//	F    the fixed latency: the fit window's median of the router's mean
//	     less every other term;
//	hop  the step's measured router request-processing mean, or the fit
//	     window's median where the step records none;
//	Q    the step's measured engine queue, the pods' mean queue time
//	     weighted by their rates;
//	u, c each pod's uncached (computed) and cached (whole prompt less
//	     computed) prompt tokens a request;
//	c_*  seconds a token.
//
// The costs are fitted by a regression across the pods within each step, one
// intercept per step: each pod's engine TTFT less its queue time against its
// u and c, weighted by its rate. Only how the pods of one step differ sets a
// cost; nothing that moves every pod of a step together (its load, its hour,
// its mix) does. Each cost is fitted only where its n_eff over the fit window
// is at least MinAggStructuralNEff, a pod's reading counted once a cycle the
// step pools (MixtureStep.Cycles), as switch F counts it, and a cost fitted
// under 0 is not
// identified: either abstains the model, with the reason.
//
// AggStructuralLoad adds a cost that grows with the tokens the pod's CPU is
// asked for, c_l lambda L^2 (L = u + c, lambda the pod's rate), fitted in the
// same regression, and F becomes a line in the pods' mean rate a pod, its
// slope the fit window's least-squares slope of the residuals, held at 0
// where it is negative.
//
// In AggStructuralOn and AggStructuralLoad, v2agg's draws still give the
// per-request shape: at a step the mean is moved onto the level and every
// quantile by the same ratio. AggStructuralSpread keeps AggStructuralOn's
// level and draws the shape from the step's own measured spread instead
// (rank_mixture_agg_spread.go). The level reads the step's measured hop and
// queue, which no other rate has: a step priced at any rate but its own is
// refused.

// AggStructuralMode is the aggregated model's structural level, if any.
type AggStructuralMode string

// The structural level's modes.
const (
	// AggStructuralOff prices v2agg's own level (the default).
	AggStructuralOff AggStructuralMode = ""
	// AggStructuralOn prices the structural level with a fixed F.
	AggStructuralOn AggStructuralMode = "on"
	// AggStructuralLoad adds the CPU-load cost and F's rate slope.
	AggStructuralLoad AggStructuralMode = "load"
	// AggStructuralSpread is AggStructuralOn's level with a tail drawn from
	// the step's measured spread, and its own fit-window checks in place of
	// v2agg's.
	AggStructuralSpread AggStructuralMode = "spread"
	// AggStructuralTail is AggStructuralOn's level with a tail drawn from
	// the step's router processing and the engines' own TTFT histogram
	// (rank_mixture_agg_tail.go), and AggStructuralSpread's own checks.
	AggStructuralTail AggStructuralMode = "tail"
	// AggStructuralCPU is AggStructuralTail with a whole-prompt CPU cost
	// that grows with the pods' request rate in the level.
	AggStructuralCPU AggStructuralMode = "cpu"
)

// ParseAggStructuralMode is the mode s names; "off" and "" are off.
func ParseAggStructuralMode(s string) (AggStructuralMode, error) {
	switch s {
	case "", "off":
		return AggStructuralOff, nil
	case string(AggStructuralOn), string(AggStructuralLoad), string(AggStructuralSpread), string(AggStructuralTail),
		string(AggStructuralCPU):
		return AggStructuralMode(s), nil
	}
	return AggStructuralOff, fmt.Errorf("unknown structural level %q: want off, on, load, spread, tail or cpu", s)
}

// OwnSpread says the mode prices its own spread, so its own fit-window
// checks replace v2agg's on v2agg's line (identifiedAgg).
func (m AggStructuralMode) OwnSpread() bool {
	return m == AggStructuralSpread || m == AggStructuralTail || m == AggStructuralCPU
}

// RankMixtureAggStructural is on every TTFT the aggregated model priced at its
// structural level (RankMixtureOptions.AggStructural).
const RankMixtureAggStructural Flag = "RankMixtureAggStructural"

// MinAggStructuralNEff is the least n_eff over the fit window at which a cost
// of the structural level is fitted (switch F's gate).
const MinAggStructuralNEff = 500.0

// minAggStructuralPods is the fewest serving pods a step needs to enter the
// within-step regression.
const minAggStructuralPods = 6

// aggLoadScale puts the CPU-load regressor lambda L^2 near the other two's
// magnitude, so the normal equations stay well conditioned.
const aggLoadScale = 1e-6

// AggStructural is the structural level fitted on a window.
type AggStructural struct {
	Mode AggStructuralMode `json:"mode"`
	// CU, CC and CL are the costs: seconds an uncached token, a cached
	// token, and (AggStructuralLoad) a unit of aggLoadScale lambda L^2.
	CU float64 `json:"cu"`
	CC float64 `json:"cc"`
	CL float64 `json:"cl,omitempty"`
	// NEff is each cost's n_eff over the fit window, in CU, CC, CL's order.
	NEff []float64 `json:"nEff"`
	// F0 and F1 are the fixed latency, seconds, and its slope in the pods'
	// mean rate a pod (AggStructuralLoad), seconds a request a second.
	F0 float64 `json:"f0"`
	F1 float64 `json:"f1,omitempty"`
	// Hop is the fit window's median router request-processing mean, the
	// hop a step that records none is priced at.
	Hop float64 `json:"hop"`
	// Rows and Steps are the pod rows and the steps the regression read.
	Rows  int `json:"rows"`
	Steps int `json:"steps"`
	// D is AggStructuralCPU's whole-prompt CPU cost, seconds a token a
	// request a second of the pod's rate (the level's d z); DOrigin says F
	// fitted under 0 and was held at 0, d refitted through the origin;
	// DUnidentified why d is 0 where z did not spread.
	D             float64 `json:"d,omitempty"`
	DOrigin       bool    `json:"dOrigin,omitempty"`
	DUnidentified string  `json:"dUnidentified,omitempty"`
	// Rest is AggStructuralTail's and AggStructuralCPU's part outside both
	// clocks in the tail's draws: the fit window's median of the router's
	// mean less its request processing and the engines' TTFT, seconds,
	// held at 0 or above.
	Rest float64 `json:"rest,omitempty"`
	// SelfMean and SelfP90 are the own fit-window checks of the modes that
	// price their own spread (OwnSpread): the median, over the fit steps,
	// of its mean over the router's measured mean and of its p90 over the
	// router's measured p90; 0 in the other modes.
	SelfMean float64 `json:"selfMean,omitempty"`
	SelfP90  float64 `json:"selfP90,omitempty"`
	// Unidentified is why the level is not identified; empty where it is.
	Unidentified string `json:"unidentified,omitempty"`
}

// aggPodRow is one serving pod of a step as the level reads it.
type aggPodRow struct {
	w, y float64
	x    [3]float64
}

// aggRowsOf is st's serving pods with a measured TTFT.
func aggRowsOf(st MixtureStep, load bool) []aggPodRow {
	var rows []aggPodRow
	for _, r := range st.Ranks {
		if !(r.Rate > 0) || !(r.TTFT > 0) || !(r.Prompt > 0) || r.Computed < 0 || !Finite(r.TTFT) {
			continue
		}
		q := max(r.QueueTime, 0)
		cached := max(r.Prompt-r.Computed, 0)
		row := aggPodRow{w: r.Rate, y: r.TTFT - q, x: [3]float64{min(r.Computed, r.Prompt), cached}}
		if load {
			row.x[2] = aggLoadScale * r.Rate * r.Prompt * r.Prompt
		}
		rows = append(rows, row)
	}
	return rows
}

// queueMean is st's pods' mean queue time, weighted by their rates.
func queueMean(st MixtureStep) float64 {
	var s, w float64
	for _, r := range st.Ranks {
		if r.Rate > 0 && r.QueueTime >= 0 && Finite(r.QueueTime) {
			s += r.Rate * r.QueueTime
			w += r.Rate
		}
	}
	if w > 0 {
		return s / w
	}
	return 0
}

// ratePerPod is st's mean rate a serving pod.
func ratePerPod(st MixtureStep) float64 {
	n := 0
	for _, r := range st.Ranks {
		if r.Rate > 0 {
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return st.Rate / float64(n)
}

// tokenTerm is the costs' seconds at st: each pod's c_u u + c_c c (+ c_l x_l),
// weighted by its rate. ok is false where st has no serving pod.
func (a AggStructural) tokenTerm(st MixtureStep) (float64, bool) {
	rows := aggRowsOf(st, a.Mode == AggStructuralLoad)
	var s, w float64
	for _, r := range rows {
		s += r.w * (a.CU*r.x[0] + a.CC*r.x[1] + a.CL*r.x[2])
		w += r.w
	}
	if !(w > 0) {
		return 0, false
	}
	return s / w, true
}

// hopOf is st's measured hop, the fit window's where it records none.
func (a AggStructural) hopOf(st MixtureStep) float64 {
	if st.RouterProcessingMean > 0 && Finite(st.RouterProcessingMean) {
		return st.RouterProcessingMean
	}
	return a.Hop
}

// Level is the structural TTFT mean at st, seconds; ok is false where st has
// no serving pod to read the tokens of.
func (a AggStructural) Level(st MixtureStep) (float64, bool) {
	tok, ok := a.tokenTerm(st)
	if !ok {
		return 0, false
	}
	return a.F0 + a.F1*ratePerPod(st) + a.hopOf(st) + queueMean(st) + tok + a.D*cpuLoad(st), true
}

// cpuLoad is AggStructuralCPU's z at st: its serving pods' request rate
// times their whole prompt, weighted by rate (tokens a second a pod, the
// work its API server and front end are asked for); 0 with no serving pod.
func cpuLoad(st MixtureStep) float64 {
	var s, w float64
	for _, r := range aggRowsOf(st, false) {
		s += r.w * r.w * (r.x[0] + r.x[1])
		w += r.w
	}
	if !(w > 0) {
		return 0
	}
	return s / w
}

// FitAggStructural fits the structural level in mode on the fit window's
// steps. The returned level carries Unidentified where a cost or F could not
// be fitted; err is only for a mode that is off.
func FitAggStructural(steps []MixtureStep, mode AggStructuralMode) (AggStructural, error) {
	if mode == AggStructuralOff {
		return AggStructural{}, errors.New("the structural level is off")
	}
	load := mode == AggStructuralLoad
	k := 2
	if load {
		k = 3
	}
	a := AggStructural{Mode: mode, NEff: make([]float64, k)}
	var xtx [3][3]float64
	var xty [3]float64
	var sqDev, lev, wsum [3]float64
	var nw float64
	var hops []float64
	for _, st := range steps {
		if st.RouterProcessingMean > 0 && Finite(st.RouterProcessingMean) {
			hops = append(hops, st.RouterProcessingMean)
		}
		rows := aggRowsOf(st, load)
		if len(rows) < minAggStructuralPods {
			continue
		}
		var w, my float64
		var mx [3]float64
		for _, r := range rows {
			w += r.w
			my += r.w * r.y
			for j := range k {
				mx[j] += r.w * r.x[j]
			}
		}
		my /= w
		for j := range k {
			mx[j] /= w
		}
		c := float64(max(st.Cycles, 1))
		for _, r := range rows {
			var d [3]float64
			for j := range k {
				d[j] = r.x[j] - mx[j]
				sqDev[j] += c * r.w * d[j] * d[j]
				lev[j] += c * r.w * r.x[j]
				wsum[j] += c * r.w
			}
			for i := range k {
				xty[i] += r.w * d[i] * (r.y - my)
				for j := range k {
					xtx[i][j] += r.w * d[i] * d[j]
				}
			}
			nw += c
		}
		a.Rows += len(rows)
		a.Steps++
	}
	if len(hops) > 0 {
		a.Hop = medianOf(hops)
	}
	if a.Steps == 0 {
		a.Unidentified = fmt.Sprintf("no fit step has %d serving pods with a measured TTFT", minAggStructuralPods)
		return a, nil
	}
	meanW := wsum[0] / nw
	var why []string
	for j := range k {
		level := lev[j] / wsum[j]
		if level > 0 && meanW > 0 {
			a.NEff[j] = sqDev[j] / (meanW * level * level)
		}
		if a.NEff[j] < MinAggStructuralNEff {
			why = append(why, fmt.Sprintf("the %s cost's n_eff %.3g under %g", aggCostNames[j], a.NEff[j], MinAggStructuralNEff))
		}
	}
	coef, ok := solveSmall(xtx, xty, k)
	if !ok {
		why = append(why, "the within-step regression is singular")
	} else {
		a.CU, a.CC = coef[0], coef[1]
		if load {
			a.CL = coef[2]
		}
		for j := range k {
			if !(coef[j] > 0) {
				why = append(why, fmt.Sprintf("the %s cost fitted at %.3g, not above 0", aggCostNames[j], coef[j]))
			}
		}
	}
	if len(why) > 0 {
		a.Unidentified = strings.Join(why, "; ")
		return a, nil
	}
	a.fitFixed(steps)
	if mode == AggStructuralTail || mode == AggStructuralCPU {
		a.Rest = fitRest(steps)
	}
	if mode.OwnSpread() && a.Unidentified == "" {
		a.selfCheck(steps)
	}
	return a, nil
}

// fitRest is the tail's part outside both clocks: the fit window's median,
// over the steps that read all three, of the router's mean TTFT less its
// request processing (the hop) and the engines' mean TTFT, held at 0 or
// above.
func fitRest(steps []MixtureStep) float64 {
	var rs []float64
	for _, st := range steps {
		if st.RouterMean > 0 && st.PrefillTTFT > 0 && st.RouterProcessingMean > 0 && Finite(st.RouterProcessingMean) {
			rs = append(rs, st.RouterMean-st.RouterProcessingMean-st.PrefillTTFT)
		}
	}
	if len(rs) == 0 {
		return 0
	}
	return max(medianOf(rs), 0)
}

// aggCostNames is each cost's name in words, in AggStructural's order.
var aggCostNames = [3]string{"uncached-token", "cached-token", "CPU-load"}

// fitFixed sets F0 (and F1 in AggStructuralLoad) on the fit window's
// residuals: each step's router mean less hop, queue and the token term.
func (a *AggStructural) fitFixed(steps []MixtureStep) {
	var xs, rs []float64
	for _, st := range steps {
		tok, ok := a.tokenTerm(st)
		if !ok || !(st.RouterMean > 0) {
			continue
		}
		xs = append(xs, ratePerPod(st))
		rs = append(rs, st.RouterMean-a.hopOf(st)-queueMean(st)-tok)
	}
	if len(rs) == 0 {
		a.Unidentified = "no fit step has a router mean to fit the fixed latency on"
		return
	}
	if a.Mode == AggStructuralLoad && len(xs) > 2 {
		a.F1 = max(slope(xs, rs), 0)
	}
	if a.Mode == AggStructuralCPU {
		a.fitCPU(steps)
		return
	}
	adj := make([]float64, len(rs))
	for i := range rs {
		adj[i] = rs[i] - a.F1*xs[i]
	}
	a.F0 = medianOf(adj)
}

// fitCPU sets AggStructuralCPU's d and F on the residuals fitFixed reads,
// r = router mean - hop - queue - token term, against z (cpuLoad): d the
// least-squares slope of r on z, held at 0 or above, F the median of
// r - d z. An F under 0 is no latency: F is then 0 and d the least-squares
// slope through the origin, held at 0 or above. Where z's CV over the fit
// steps is under MinComputedCV, d is 0 and named.
func (a *AggStructural) fitCPU(steps []MixtureStep) {
	var zs, rs []float64
	for _, st := range steps {
		tok, ok := a.tokenTerm(st)
		if !ok || !(st.RouterMean > 0) {
			continue
		}
		zs = append(zs, cpuLoad(st))
		rs = append(rs, st.RouterMean-a.hopOf(st)-queueMean(st)-tok)
	}
	if cv := cvOf(zs); !(cv >= MinComputedCV) {
		a.D, a.DUnidentified = 0, fmt.Sprintf("the pods' prompt tokens a second did not spread over the fit window (CV %.3g, under %g): no load term", cv, MinComputedCV)
		a.F0 = medianOf(rs)
		return
	}
	a.D = max(slope(zs, rs), 0)
	adj := make([]float64, len(rs))
	for i := range rs {
		adj[i] = rs[i] - a.D*zs[i]
	}
	a.F0 = medianOf(adj)
	if a.F0 >= 0 {
		return
	}
	var zr, zz float64
	for i := range zs {
		zr += zs[i] * rs[i]
		zz += zs[i] * zs[i]
	}
	a.F0, a.DOrigin = 0, true
	a.D = 0
	if zz > 0 {
		a.D = max(zr/zz, 0)
	}
}

// slope is the least-squares slope of ys on xs, 0 where xs do not spread.
func slope(xs, ys []float64) float64 {
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(len(xs))
	my /= float64(len(ys))
	var sxx, sxy float64
	for i := range xs {
		sxx += (xs[i] - mx) * (xs[i] - mx)
		sxy += (xs[i] - mx) * (ys[i] - my)
	}
	if !(sxx > 0) {
		return 0
	}
	return sxy / sxx
}

// solveSmall solves the k x k system a x = b by Gaussian elimination with
// partial pivoting; ok is false where a is singular.
func solveSmall(a [3][3]float64, b [3]float64, k int) ([]float64, bool) {
	for c := range k {
		p := c
		for r := c + 1; r < k; r++ {
			if math.Abs(a[r][c]) > math.Abs(a[p][c]) {
				p = r
			}
		}
		if !(math.Abs(a[p][c]) > 1e-300) {
			return nil, false
		}
		a[c], a[p] = a[p], a[c]
		b[c], b[p] = b[p], b[c]
		for r := c + 1; r < k; r++ {
			f := a[r][c] / a[c][c]
			for j := c; j < k; j++ {
				a[r][j] -= f * a[c][j]
			}
			b[r] -= f * b[c]
		}
	}
	x := make([]float64, k)
	for r := k - 1; r >= 0; r-- {
		s := b[r]
		for j := r + 1; j < k; j++ {
			s -= a[r][j] * x[j]
		}
		x[r] = s / a[r][r]
		if !Finite(x[r]) {
			return nil, false
		}
	}
	return x, true
}
