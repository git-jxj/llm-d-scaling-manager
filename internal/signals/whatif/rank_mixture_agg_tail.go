package whatif

import "math/rand/v2"

// AggStructuralTail's and AggStructuralCPU's tail. AggStructuralSpread
// rebuilds the engine side of a request from the step's token histograms
// at the fitted costs and its queue histogram: only the spread the token
// counts explain, which reads the router's p90 short. These modes read the
// engine side whole, from the aggregated pods' own engine TTFT histogram
// (MixtureStep.PrefillTTFTHist, pooled across the step's pods and cycles),
// which holds every engine-side spread a request sees (pre-queue work,
// queue, prefill and the decode steps it shares) whatever its cause. At a
// step, aggSpreadDraws requests are drawn on stratified uniforms u_i:
//
//	h_i  the router's request processing, from its histogram at u_i;
//	e_i  the engines' TTFT, from their pooled histogram at the same u_i;
//	T_i  = Rest + h_i + e_i.
//
// The two are comonotone: both grow with the same request's whole prompt,
// and the comonotone sum is the top of their dependence, taken for the p90
// safety rule rather than fitted. The draws are scaled by the level over
// their mean, so the mean is the level and only the shape is drawn. A step
// with no router-processing histogram draws its hop at the level's hop; a
// step with no engine TTFT histogram is refused.

// tailDraws is the requests' TTFTs at st, seconds, scaled onto level; why is
// the refusal where st has no engine TTFT histogram.
func (a AggStructural) tailDraws(st MixtureStep, level float64) (ts []float64, why string) {
	he, oke := newTimeHist(st.PrefillTTFTHist)
	if !oke {
		return nil, "the step records no engine TTFT histogram on its aggregated pods to draw the tail from"
	}
	hh, okh := newTimeHist(st.RouterProcessingHist)
	hop := a.hopOf(st)
	rng := rand.New(rand.NewPCG(aggSpreadSeed, uint64(aggSpreadDraws)))
	ts = make([]float64, aggSpreadDraws)
	var sum float64
	for i := range ts {
		u := (float64(i) + rng.Float64()) / aggSpreadDraws
		h := hop
		if okh {
			h = hh.ppf(u)
		}
		ts[i] = a.Rest + h + he.ppf(u)
		sum += ts[i]
	}
	mean := sum / aggSpreadDraws
	if !(mean > 0) || !Finite(mean) {
		return nil, "the tail's draws have no positive mean at this step"
	}
	r := level / mean
	for i := range ts {
		ts[i] *= r
	}
	return ts, ""
}
