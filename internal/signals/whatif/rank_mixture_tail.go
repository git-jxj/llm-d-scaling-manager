package whatif

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// This file holds five switches on v2's tail (rank_mixture.go), each off
// by default and each v2's only: the variant QueueRankMixtureNLLine does
// not read them. The structural TTFT and its level, the other two, are in
// rank_mixture_structural.go.
//
// Measured shape (RankMixtureOptions.MeasuredShape). v2's non-queue part is
// deterministic in the whole prompt, Z = A0 + Spread Beta L, and the spread
// is calibrated to the fit window's p90: the spread of the prompt law then
// stands for every spread Z has, and Z reads as wide as the prompt law is.
// With the switch, Z's shape is drawn from its measured parts as the variant
// draws it without its modes (FitZParts and fitSigmas, drawParts): the
// engine's pre-queue overhead, the decode engine's first token and the
// router's remainder, each a line in the prompt, the overhead and the decode
// part lognormal about their lines. The draws are centred on their own
// weighted mean and priced at v2's level, A0 + Spread Beta times the step's
// mean prompt, so at any A0 and spread the step's mean is v2's, and only the
// shape moves (RankMixtureDraws.Stats). A0 and the spread are v2's fit, made
// before the shape is set.
//
// P90 closure (RankMixtureOptions.FitP90Closure). The spread is bisected so
// that the self-check folds' median p90 ratio is 1, and A0 is then refitted
// in sample on the whole window; nothing re-checks the window's own p90
// after that, and it is left off 1 (RankMixtureFit.FitP90). The closure runs
// after the bisection, on the window's own steps:
//
//   - with v2's shape, A0 and the spread are solved together on the window,
//     the median mean residual 0 and the median p90 ratio 1 (spreadFor on
//     the window as one fold), the spread held at the SpreadFloor;
//   - A0 is held at or above its measured floor, the fixed latency the fit
//     window measures outside the prefill queue and service: the prefill
//     engine's pre-queue overhead at a prompt of no tokens plus the router's
//     remainder there, the hop (the two intercepts FitZParts reads). Where
//     A0 is raised to it, the spread is re-solved so that the window's mean
//     holds, down to the SpreadFloor;
//   - with the measured shape, the spread moves only the level, so the
//     window's p90 is closed by the shape's scale (RankMixture.ShapeScale),
//     which moves no mean.

// KV-wait mean (RankMixtureOptions.KVWaitMean). v2's KV-deferral wait, an
// atom at 0 and an exponential, is read off each step's queue-time histogram
// at two edges, P(q > 0.3 s) and P(q > 1 s) (FitKVDeferral). Nothing holds
// its mean to the queue time the engines measured, and on production days
// it prices that mean at 2-3x. With the switch, each step's wait is fitted
// to its measured mean queue time (the prefill ranks' QueueTime, weighted
// by their rates) and to P(q > 0.3 s): the mean p m is the measured mean,
// and p exp(-0.3/m) the edge (kvMeanEdge). Where no such wait meets both
// (a mean under 0.3 e P(q > 0.3 s)), the mean is held first, at m = 0.3 s.
// The lines in the ranks' mean
// utilization are then fitted as before. The measured mean includes the
// limited-PS admission wait, a few per cent of requests, which the model
// prices on its own, so the queue's mean reads a little high, not low.

// Per-request slope (RankMixtureOptions.PerRequestSlope). v2's prompt slope,
// Spread Beta, is fitted between steps: how the steps' mean TTFT moves with
// their mean prompt (FitBeta, then the spread's bisection). Each request's
// Z is then priced at that slope on its own prompt, drawn from its step's
// histogram, so the step's prompt spread passes into its TTFT spread at the
// between-step slope. On production days the measured TTFT spread follows
// the steps' prompt spread far less steeply than that. With the switch,
// the between-step slope sets the level only, A0 + Spread Beta times the
// step's mean prompt, and a request's prompt moves its Z about that mean at
// the per-request slope k (RankMixtureDraws.Stats): the step's mean is v2's
// by construction, at any A0 and spread. k is read from the within-step
// relation on the fit window: over its steps, the measured router TTFT's
// p90 less its mean against the step's own prompt histogram's p90 less its
// mean, with the uncached (computed) tokens' histogram's p90 less its mean
// held as a second regressor where every step records it. k is the slope
// in [0, Spread Beta] at which the model's own TTFT spread, on the same
// steps and regressors, follows the prompt spread as the measured one does
// (fitPerRequestSlope): queueing spreads the TTFT too, so the slope is read
// through the model, not off the measured relation alone. Where the
// relation is not read (too few steps, prompt spreads that do not vary,
// Spread Beta 0), k is Spread Beta, v2's, and the fit says why. With the
// measured shape the parts are drawn at the step's mean prompt and k alone
// moves Z with the prompt; with the p90 closure the spread sets the level
// only, as with the measured shape, and the window's p90 is closed by the
// shape's scale, which multiplies k's term (and the parts' shape).

// Slowest pod (RankMixtureOptions.SlowestPod, #482). The router's p90 and
// p95 are read over the pooled mixture of the ranks, each rank's load set
// by its share. On production P/D the slowest pod's engine TTFT sits well
// above the rate-weighted pool, and the busiest pod by rate is not the
// slow one, so the pooled shares do not carry it. With the switch, the
// fit window's per-pod series (each rank's mean TTFT and rate) give the
// slowest pod's excess over the pool, as a share of the router's mean,
// the median over its steps (fitSlowestPod). The quantiles are then read
// over the draws of the model's slowest rank, the one whose mean is
// highest, shifted up so that its mean sits that share of the pooled
// mean above the pool where the model's own rank spread leaves it under
// that (RankMixtureDraws.slowest). The mean stays the pooled one, and the
// fit (the spread, A0, the p90 closure) is the pooled mixture's: only the
// priced quantiles move.

// The flags of the switches.
const (
	// RankMixtureMeasuredShape is on every TTFT v2 priced with its
	// non-queue part's shape drawn from the measured parts
	// (RankMixtureSwitches.MeasuredShape).
	RankMixtureMeasuredShape Flag = "RankMixtureMeasuredShape"
	// RankMixtureFitP90Closed is on every TTFT v2 priced from a fit whose
	// own p90 gap was closed after the spread's bisection, A0 floored at
	// the measured fixed latency (RankMixtureSwitches.FitP90Closure).
	RankMixtureFitP90Closed Flag = "RankMixtureFitP90Closed"
	// RankMixtureKVWaitMean is on every TTFT v2 priced with its KV-deferral
	// wait fitted to the measured queue-time mean
	// (RankMixtureSwitches.KVWaitMean).
	RankMixtureKVWaitMean Flag = "RankMixtureKVWaitMean"
	// RankMixturePerRequestSlope is on every TTFT v2 priced with each
	// request's prompt moving its Z at the slope read within steps, the
	// between-step slope setting the level only
	// (RankMixtureSwitches.PerRequestSlope).
	RankMixturePerRequestSlope Flag = "RankMixturePerRequestSlope"
	// RankMixtureSlowestPod is on every TTFT v2 priced with its quantiles
	// read at the slowest pod (RankMixtureSwitches.SlowestPod).
	RankMixtureSlowestPod Flag = "RankMixtureSlowestPod"
)

// SlowestPodFit is the slowest pod's diagnostics (RankMixtureOptions
// SlowestPod): Excess is the slowest pod's engine TTFT less the
// rate-weighted pool's, a share of the router's mean, the median over
// Steps steps that read two ranks or more; Off says why it was not read.
type SlowestPodFit struct {
	Excess float64
	Steps  int
	Off    string
}

// fitSlowestPod reads the slowest pod's excess on steps (above).
func fitSlowestPod(steps []MixtureStep) SlowestPodFit {
	var xs []float64
	for _, st := range steps {
		if !(st.RouterMean > 0) {
			continue
		}
		var tw, w float64
		slow, n := math.Inf(-1), 0
		for _, r := range st.Ranks {
			if r.usable() && r.TTFT > 0 && Finite(r.TTFT) {
				tw += r.Rate * r.TTFT
				w += r.Rate
				slow = max(slow, r.TTFT)
				n++
			}
		}
		if n < 2 {
			continue
		}
		xs = append(xs, (slow-tw/w)/st.RouterMean)
	}
	f := SlowestPodFit{Steps: len(xs)}
	if len(xs) < minSlopeSteps {
		f.Off = fmt.Sprintf("%d steps read two ranks' TTFT and the router's mean, under %d", len(xs), minSlopeSteps)
		return f
	}
	f.Excess = max(medianOf(xs), 0)
	return f
}

// rank is the draws of rank r alone (Per draws each, in the shares'
// order).
func (d RankMixtureDraws) rank(r int) RankMixtureDraws {
	lo, hi := r*d.Per, min((r+1)*d.Per, len(d.QP))
	s := d
	s.QP, s.L, s.W = d.QP[lo:hi], d.L[lo:hi], d.W[lo:hi]
	if d.Z != nil {
		s.Z = d.Z[lo:hi]
	}
	if d.ZShape != nil {
		s.ZShape = d.ZShape[lo:hi]
	}
	return s
}

// slowest is Stats with its quantiles read at the slowest pod (above):
// over the draws of the rank whose mean is highest, shifted up by
// excess times the pooled mean less that rank's own excess over it, held
// at 0 or above. The mean is the pooled one. With one rank, or the draws
// not split by rank, it is Stats.
func (d RankMixtureDraws) slowest(a0, sb, excess float64, qs ...float64) (mean float64, quantiles []float64) {
	if d.Per <= 0 || len(d.QP) < 2*d.Per {
		return d.Stats(a0, sb, qs...)
	}
	mean, _ = d.Stats(a0, sb)
	slow, slowMean := 0, math.Inf(-1)
	for r := 0; r*d.Per < len(d.QP); r++ {
		if m, _ := d.rank(r).Stats(a0, sb); m > slowMean {
			slow, slowMean = r, m
		}
	}
	_, quantiles = d.rank(slow).Stats(a0, sb, qs...)
	shift := max(excess*mean-(slowMean-mean), 0)
	for i := range quantiles {
		quantiles[i] += shift
	}
	return mean, quantiles
}

// PerRequestSlopeFit is the per-request slope's diagnostics
// (RankMixtureOptions.PerRequestSlope): Slope is the slope priced, seconds
// a whole-prompt token, before the p90 closure's scale (RankMixture
// ShapeScale); Between is Spread Beta, v2's between-step slope it replaces
// per request; Measured is the measured relation, the slope of the router
// TTFT's p90 less mean on the step prompt's p90 less mean, seconds a token,
// on Steps steps; Uncached says the uncached tokens' spread was held as a
// second regressor; AtBound says the model's relation did not meet the
// measured one inside [0, Between], and Slope is that bound. Off says why
// the relation was not read; Slope is then Between.
type PerRequestSlopeFit struct {
	Slope, Between, Measured float64
	Steps                    int
	Uncached, AtBound        bool
	Off                      string
}

// minSlopeSteps is the fewest steps the per-request slope's relation is
// read on.
const minSlopeSteps = 8

// weightedMean is xs' mean at weights w; 0 where w sums to nothing.
func weightedMean(xs, w []float64) float64 {
	var s, tw float64
	for i := range xs {
		s += xs[i] * w[i]
		tw += w[i]
	}
	if !(tw > 0) {
		return 0
	}
	return s / tw
}

// filled is n copies of v.
func filled(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// histSpread is a cumulative histogram's p90 less its mean, as cumHist
// draws them; ok is false where it holds nothing.
func histSpread(b map[float64]float64) (float64, bool) {
	h, ok := newCumHist(b)
	if !ok {
		return 0, false
	}
	var mean, prev float64
	for i, c := range h.cum {
		mean += (c - prev) * h.bucketMean(i)
		prev = c
	}
	return h.ppf(0.9) - mean, true
}

// partialSlope is the least-squares slope of y on x, with u held as a
// second regressor where u is not nil (both residualized on u first).
func partialSlope(x, y, u []float64) (float64, bool) {
	if u != nil {
		ax, bx, ok1 := olsLine(u, x)
		ay, by, ok2 := olsLine(u, y)
		if !ok1 || !ok2 {
			return 0, false
		}
		rx, ry := make([]float64, len(x)), make([]float64, len(y))
		for i := range x {
			rx[i], ry[i] = x[i]-ax-bx*u[i], y[i]-ay-by*u[i]
		}
		x, y = rx, ry
	}
	_, b, ok := olsLine(x, y)
	return b, ok
}

// fitPerRequestSlope reads the per-request slope (above) on steps, drawn as
// all with the slope on, at the between-step slope between (Spread Beta).
func fitPerRequestSlope(steps []MixtureStep, all []pricedStep, between float64) PerRequestSlopeFit {
	f := PerRequestSlopeFit{Slope: between, Between: between, Uncached: true}
	var idx []int
	var x, y, u []float64
	for i, st := range steps {
		p := all[i]
		if p.priceError || !(p.mean > 0) || !(p.p90 > 0) || !p.d.SlopeOn {
			continue
		}
		xs, ok := histSpread(st.Prompt)
		if !ok {
			continue
		}
		us, okU := histSpread(st.Computed)
		f.Uncached = f.Uncached && okU
		idx, x, y, u = append(idx, i), append(x, xs), append(y, p.p90-p.mean), append(u, us)
	}
	f.Steps = len(idx)
	if !f.Uncached {
		u = nil
	}
	switch {
	case !(between > 0):
		f.Off = "v2's between-step prompt slope is 0"
		return f
	case len(idx) < minSlopeSteps:
		f.Off = fmt.Sprintf("%d steps read the router's p90 and mean and the prompt histogram, under %d", len(idx), minSlopeSteps)
		return f
	case cvOf(x) < MinPromptSpreadCV:
		f.Off = "the steps' prompt spreads do not vary"
		return f
	}
	measured, ok := partialSlope(x, y, u)
	if !ok && u != nil {
		u, f.Uncached = nil, false
		measured, ok = partialSlope(x, y, u)
	}
	if !ok {
		f.Off = "the measured relation is not read"
		return f
	}
	f.Measured = measured
	pred := make([]float64, len(idx))
	model := func(k float64) (float64, bool) {
		for j, i := range idx {
			d := all[i].d
			d.Slope, d.ShapeScale = k, 1
			mean, q := d.Stats(0, 0, 0.9)
			pred[j] = q[0] - mean
		}
		return partialSlope(x, pred, u)
	}
	lo, hi := 0.0, between
	blo, ok1 := model(lo)
	bhi, ok2 := model(hi)
	switch {
	case !ok1 || !ok2 || !(bhi > blo):
		f.Off = "the model's spread does not follow the prompt spread"
		return f
	case measured <= blo:
		f.Slope, f.AtBound = lo, true
		return f
	case measured >= bhi:
		f.Slope, f.AtBound = hi, true
		return f
	}
	for range spreadIterations {
		mid := (lo + hi) / 2
		b, ok := model(mid)
		if !ok {
			f.Off = "the model's spread does not follow the prompt spread"
			f.Slope = between
			return f
		}
		if b < measured {
			lo = mid
		} else {
			hi = mid
		}
	}
	f.Slope = (lo + hi) / 2
	return f
}

// setPerRequestSlope reads the per-request slope on steps, drawn as all
// with it on (RankMixture.PerRequestSlopeOn), sets it on m and on all's
// draws, and records the fit in diag.
func (m *RankMixture) setPerRequestSlope(steps []MixtureStep, all []pricedStep, diag *RankMixtureFit) {
	f := fitPerRequestSlope(steps, all, m.Spread*m.Beta)
	m.PerRequestSlope = f.Slope
	for i := range all {
		all[i].d.Slope = f.Slope
	}
	diag.PerRequestSlope = &f
}

// MaxShapeScale bounds the measured shape's scale the p90 closure solves
// for; the bisection runs over [0, MaxShapeScale].
const MaxShapeScale = 4.0

// FitP90Closure is the p90 closure's diagnostics: the window's median p90
// ratio before it (FitP90Before; RankMixtureFit.FitP90 is the ratio after),
// the floor on A0, seconds, and whether A0 was raised to it (A0Floored);
// A0FloorAboveMean says the spread reached the SpreadFloor before the
// window's mean held at the floor, so the window's mean reads high. The
// spread is RankMixture.Spread and the shape's scale RankMixture.ShapeScale.
type FitP90Closure struct {
	FitP90Before     float64
	A0Floor          float64
	A0Floored        bool
	A0FloorAboveMean bool
	// ScaleAtBound says the shape's scale did not close the p90 inside
	// [0, MaxShapeScale], and is that bound.
	ScaleAtBound bool
}

// centred is each request's Z drawn from the parts at its prompt l, less the
// draws' mean at weights w, and the prompts' mean at w; nil where w sums to
// nothing.
func (p *ZParts) centred(l, w []float64) (zc []float64, lMean float64) {
	z := drawParts(l, []ZPart{p.Overhead, p.Decode, p.Remainder})
	var zw, lw, tw float64
	for i := range z {
		zw += z[i] * w[i]
		lw += l[i] * w[i]
		tw += w[i]
	}
	if !(tw > 0) {
		return nil, 0
	}
	zm := zw / tw
	for i := range z {
		z[i] -= zm
	}
	return z, lw / tw
}

// measuredParts is Z's parts measured on steps' clean steps, as the variant
// fits them (FitZParts on cleanFitSteps at m's service line).
func measuredParts(steps []MixtureStep, m RankMixture) (ZParts, []MixtureStep, error) {
	clean, _, _ := cleanFitSteps(steps, m.S0, m.V)
	p, _, err := FitZParts(clean)
	return p, clean, err
}

// measureShape sets m's measured shape (RankMixture.Shape) from steps: the
// parts and their spreads as the variant fits them (measuredParts,
// fitSigmas, at m's queue), scale 1.
func (m *RankMixture) measureShape(steps []MixtureStep) error {
	parts, clean, err := measuredParts(steps, *m)
	if err != nil {
		return err
	}
	nl := *m
	nl.Parts = &parts
	nl.fitSigmas(clean)
	m.Shape, m.ShapeScale = &parts, 1
	return nil
}

// closeFitP90 closes the fit window's own p90 gap on m, fitted on steps and
// drawn as all, and floors A0 (the p90 closure, above); it sets diag's
// FitP90 to the window's ratio after it and diag.Closure.
func (m *RankMixture) closeFitP90(steps []MixtureStep, all []pricedStep, o RankMixtureOptions, diag *RankMixtureFit) error {
	c := &FitP90Closure{FitP90Before: diag.FitP90}
	parts := m.Shape
	if parts == nil {
		p, _, err := measuredParts(steps, *m)
		if err != nil {
			return err
		}
		parts = &p
	}
	c.A0Floor = parts.Overhead.A + parts.Remainder.A
	s, a0 := m.Spread, m.A0
	// With the measured shape or the per-request slope the spread sets the
	// level only, and the shape's scale closes the p90.
	shaped := m.Shape != nil || m.PerRequestSlopeOn
	if !shaped {
		if sc, _, ok := spreadFor([]fold{{ps: all}}); ok {
			s = sc
			if s < o.SpreadFloor {
				s, diag.SpreadFloored = o.SpreadFloor, true
			}
			if a, ok := a0Of(all, s); ok {
				a0 = a
			}
		}
	}
	if a0 < c.A0Floor {
		c.A0Floored = true
		var held bool
		s, held = spreadAtA0(all, c.A0Floor, o.SpreadFloor, s)
		c.A0FloorAboveMean = !held
		a0 = c.A0Floor
	}
	m.Spread, m.A0 = s, a0
	if shaped {
		k, atBound, ok := scaleFor(all, a0, s)
		if ok {
			m.ShapeScale, c.ScaleAtBound = k, atBound
		}
	}
	diag.FitP90, _ = medianP90(scaled(all, m.ShapeScale, shaped), a0, s)
	diag.Closure = c
	return nil
}

// spreadAtA0 is the spread in [lo, hi] at which the window's in-sample A0
// (a0Of) is a0, so that the window's mean holds at that A0: a0Of falls as
// the spread rises. held is false where even lo leaves it under a0; lo is
// then returned.
func spreadAtA0(all []pricedStep, a0, lo, hi float64) (s float64, held bool) {
	f := func(s float64) (float64, bool) {
		v, ok := a0Of(all, s)
		return v - a0, ok
	}
	if v, ok := f(lo); !ok || v < 0 {
		return lo, false
	}
	if v, ok := f(hi); !ok || v >= 0 {
		return hi, true
	}
	for range spreadIterations {
		mid := (lo + hi) / 2
		v, ok := f(mid)
		if !ok {
			return lo, false
		}
		if v >= 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2, true
}

// scaled is all with the measured shape's scale set to k where on, else all.
func scaled(all []pricedStep, k float64, on bool) []pricedStep {
	if !on {
		return all
	}
	out := make([]pricedStep, len(all))
	for i, p := range all {
		p.d.ShapeScale = k
		out[i] = p
	}
	return out
}

// scaleFor is the measured shape's scale in [0, MaxShapeScale] at which the
// window's median p90 ratio is 1, at A0 a0 and spread s; atBound says it is
// a bound, not a solution.
func scaleFor(all []pricedStep, a0, s float64) (k float64, atBound, ok bool) {
	f := func(k float64) (float64, bool) { return medianP90(scaled(all, k, true), a0, s) }
	lo, hi := 0.0, MaxShapeScale
	flo, ok1 := f(lo)
	fhi, ok2 := f(hi)
	switch {
	case !ok1 || !ok2:
		return 0, false, false
	case flo > 1:
		return lo, true, true
	case fhi < 1:
		return hi, true, true
	}
	for range spreadIterations {
		mid := (lo + hi) / 2
		v, ok := f(mid)
		if !ok {
			return 0, false, false
		}
		if v < 1 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2, false, true
}

// kvMeanEdge is the atom-and-exponential wait with mean mu and
// P(q > kvEdgeLo) = s: p m = mu and p exp(-kvEdgeLo/m) = s, m the larger root
// (at least kvEdgeLo), p held at 1. ok is false where no such wait exists.
func kvMeanEdge(mu, s float64) (p, m float64, ok bool) {
	if !(mu > 0) || !(s > 0) || !Finite(mu) || !Finite(s) {
		return 0, 0, false
	}
	// s/mu = exp(-a/m)/m, which falls from its top 1/(a e) at m = a.
	r := s / mu
	f := func(m float64) float64 { return math.Exp(-kvEdgeLo/m)/m - r }
	lo, hi := kvEdgeLo, 1e4
	if f(lo) < 0 {
		// r above the top: the widest a wait this tail can be is at m = a.
		return min(mu/lo, 1), lo, true
	}
	if f(hi) > 0 {
		return 0, 0, false
	}
	for range 60 {
		mid := math.Sqrt(lo * hi)
		if f(mid) > 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	m = math.Sqrt(lo * hi)
	return min(mu/m, 1), m, true
}

// FitKVDeferralMean is FitKVDeferral with each step's wait fitted to its
// measured mean queue time and P(q > kvEdgeLo) (kvMeanEdge) in place of the
// two edges; each is then a line in the ranks' mean utilization, as there.
func FitKVDeferralMean(steps []MixtureStep, s0, v float64, ranks int) (KVDeferral, error) {
	var rhos, ps, ms []float64
	for _, st := range steps {
		total, ok1 := st.Queue[math.Inf(1)]
		lo, ok2 := st.Queue[kvEdgeLo]
		if !ok1 || !ok2 || !(total > 0) || ranks == 0 {
			continue
		}
		var qw, w float64
		for _, r := range st.Ranks {
			if r.Rate > 0 && r.QueueTime >= 0 && Finite(r.QueueTime) {
				qw += r.Rate * r.QueueTime
				w += r.Rate
			}
		}
		if !(w > 0) {
			continue
		}
		p, m, ok := kvMeanEdge(qw/w, 1-lo/total)
		if !ok {
			continue
		}
		rhos = append(rhos, st.Rate/float64(ranks)*(s0+st.xbar()/v))
		ps = append(ps, p)
		ms = append(ms, m)
	}
	p0, p1, ok := olsLine(rhos, ps)
	m0, m1, ok2 := olsLine(rhos, ms)
	if !ok || !ok2 {
		return KVDeferral{}, errors.New("the queue-time means and histograms do not read the 0.3 s edge over two utilizations")
	}
	return KVDeferral{P0: p0, P1: p1, M0: m0, M1: m1, RhoLo: slices.Min(rhos), RhoHi: slices.Max(rhos), Known: true}, nil
}
