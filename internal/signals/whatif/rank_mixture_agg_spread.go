package whatif

import (
	"fmt"
	"math/rand/v2"
	"slices"
)

// AggStructuralSpread's tail. At a step, aggSpreadDraws requests are drawn
// from the step's own per-request histograms, which are pooled across its
// pods and its cycles (MixtureStepOf):
//
//	L_i  the whole prompt, from the prompt-token histogram;
//	h_i  the router's request processing, from its histogram at the same
//	     uniform as L_i (comonotone: both measure the whole-prompt CPU work);
//	x_i  the computed tokens, from the computed-token histogram,
//	     independent of L_i and held at most L_i;
//	q_i  the engine queue, from the queue-time histogram, independent.
//
// Each request's TTFT is F + h_i + q_i + c_u x_i + c_c (L_i - x_i): the
// engine's pre-queue CPU and its prefill spread enter through the per-token
// costs on the request's own tokens. The draws are scaled by the level over
// their mean, so the mean is the level exactly and only the shape is the
// draws'. Nothing about the width is fitted. A step with no router-processing
// histogram draws its hop at the level's hop, without spread; a step with no
// prompt or computed histogram is refused.

// aggSpreadDraws is the requests AggStructuralSpread draws at a step.
const aggSpreadDraws = 4000

// aggSpreadSeed fixes the draws, so a figure is the same on every run.
const aggSpreadSeed = 0xa6505

// spreadDraws is the requests' TTFTs at st, seconds, scaled onto level;
// why is the refusal where st lacks a histogram the draws need.
func (a AggStructural) spreadDraws(st MixtureStep, level float64) (ts []float64, why string) {
	hp, okp := newCumHist(st.Prompt)
	hx, okx := newCumHist(st.Computed)
	if !okp || !okx {
		return nil, "the step records no prompt or computed-token histogram to draw the structural spread from"
	}
	hh, okh := newTimeHist(st.RouterProcessingHist)
	hq, okq := newTimeHist(st.Queue)
	hop := a.hopOf(st)
	rng := rand.New(rand.NewPCG(aggSpreadSeed, uint64(aggSpreadDraws)))
	ts = make([]float64, aggSpreadDraws)
	var sum float64
	for i := range ts {
		u := (float64(i) + rng.Float64()) / aggSpreadDraws
		l := hp.ppf(u)
		x := min(hx.ppf(rng.Float64()), l)
		h := hop
		if okh {
			h = hh.ppf(u)
		}
		var q float64
		if okq {
			q = hq.ppf(rng.Float64())
		}
		ts[i] = a.F0 + h + q + a.CU*x + a.CC*(l-x)
		sum += ts[i]
	}
	mean := sum / aggSpreadDraws
	if !(mean > 0) || !Finite(mean) {
		return nil, "the structural spread's draws have no positive mean at this step"
	}
	r := level / mean
	for i := range ts {
		ts[i] *= r
	}
	return ts, ""
}

// SpreadQuantiles is AggStructuralSpread's quantiles qs at st, seconds, its
// mean being level (Level); why is the refusal where st cannot be drawn.
func (a AggStructural) SpreadQuantiles(st MixtureStep, level float64, qs ...float64) (quantiles []float64, why string) {
	draw := a.spreadDraws
	if a.Mode == AggStructuralTail || a.Mode == AggStructuralCPU {
		draw = a.tailDraws
	}
	ts, why := draw(st, level)
	if why != "" {
		return nil, why
	}
	slices.Sort(ts)
	quantiles = make([]float64, len(qs))
	for i, q := range qs {
		quantiles[i] = sortedQuantile(ts, q)
	}
	return quantiles, ""
}

// sortedQuantile is sampleQuantile on xs already sorted.
func sortedQuantile(s []float64, q float64) float64 {
	h := float64(len(s)-1) * q
	i := int(h)
	if i >= len(s)-1 {
		return s[len(s)-1]
	}
	return s[i] + (h-float64(i))*(s[i+1]-s[i])
}

// selfCheck sets SelfMean and SelfP90 on the fit window's steps: the median
// of the level over the router's measured mean, and of the spread's p90
// over the router's measured p90. A step the level or the spread refuses is
// not read; a check no step reads stays 0, which no bound admits.
func (a *AggStructural) selfCheck(steps []MixtureStep) {
	var means, p90s []float64
	for _, st := range steps {
		level, ok := a.Level(st)
		if !ok || !(level > 0) {
			continue
		}
		if st.RouterMean > 0 {
			means = append(means, level/st.RouterMean)
		}
		if st.RouterP90 > 0 {
			if q, why := a.SpreadQuantiles(st, level, 0.9); why == "" {
				p90s = append(p90s, q[0]/st.RouterP90)
			}
		}
	}
	if len(means) > 0 {
		a.SelfMean = medianOf(means)
	}
	if len(p90s) > 0 {
		a.SelfP90 = medianOf(p90s)
	}
}

// spreadChecks is why AggStructuralSpread's own fit-window checks fail, in
// the words and bounds of v2agg's checks it replaces (identifiedAgg).
func (a AggStructural) spreadChecks() []string {
	var why []string
	if !(a.SelfMean >= MinNLFitMean && a.SelfMean <= MaxNLFitMean) {
		why = append(why, selfCheckFailed("mean", a.SelfMean, MinNLFitMean))
	}
	if !(a.SelfP90 >= MinNLFitP90 && a.SelfP90 <= MaxNLFitMean) {
		why = append(why, selfCheckFailed("p90", a.SelfP90, MinNLFitP90))
	}
	return why
}

// selfCheckFailed is a failed self-check of stat at ratio, in words.
func selfCheckFailed(stat string, ratio, lo float64) string {
	return fmt.Sprintf("the structural spread's own %s on the fit window not priced (median ratio %.3g, outside %g-%g)",
		stat, ratio, lo, MaxNLFitMean)
}
