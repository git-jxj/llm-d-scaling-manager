package whatif

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The decode class prior (saturation.SwitchDecodeClassPrior): the line a
// decode variant is priced on from its first cycle, with no learned state,
// no line of its own, none to borrow and none its readings fit. The always
// answer rule: a cold start prices decode, with a band, and errs safe.
//
// The prior is one shape number per model class, the slope over the
// intercept of the class's full lines (DecodePrior.Ratio), read off
// the development recordings by a pre-registered calibration; the level is
// the variant's own, the live measurement the line is anchored at
// (itl.PriorAnchor, itl.PriorLine). So no model's line is a constant here:
// only how steeply a class's ITL rises with its fill, over its own floor.
//
// Its two bands are calibrated on the same recordings, each cluster left
// out in turn: Rate, the planner's per-replica rate at a TPOT target on the
// prior line against the full line's (as DecodeFallbackBand), and Mu, the
// ITL at the controller's pricing fill against the full line's, which the
// derived mu is divided by. The controller prices a cold start at the band's
// safe end, mu over Mu.Factor, so its count under-asks only where the full
// line lies outside the band.

// EstimateDecodeClassPrior is the source of a decode figure priced on the
// decode class prior (DecodeClassPriorLine).
const EstimateDecodeClassPrior EstimateSource = "decode-class-prior"

// DecodePrior is one model class's prior: Cell, the decode engine's
// MoE class (the class table's M; "" pools every class), Ratio the median
// over its recording clusters of each cluster's median slope over
// intercept, per unit of fill, and the bands of the figures it prices
// (Rate) and of the controller's derived mu (Mu).
type DecodePrior struct {
	Cell  string
	Ratio float64
	Rate  FallbackBand
	Mu    FallbackBand
}

// DecodeClassPriors is the prior per model class and the pooled one
// (Cell ""), calibrated under a pre-registration on every development
// recording with a full decode line (issue
// llm-d-incubation/llm-d-scaling-manager#638's set). A class of fewer than
// MinCalibrationClusters clusters ships its own figures, its bands marked
// wide (FallbackBand.Wide).
//
// Scored once, 2026-12-04, on 12 recordings in 11 clusters with at least
// 10 sampled cycles of a full decode line (of 62 recordings in 31 clusters
// run). Each band is e to the cluster-weighted 90th percentile of the
// absolute log error; held out, each cluster's figures scored against the
// ratio and factor of the others. The bias, the median log ratio of the
// prior's figure to the full line's, is reported and not re-centred on.
//
//   - moe-ep, 3 clusters (P/D MoE decode with expert parallelism): the
//     clusters' ratios 0.38, 0.65 and 1.69. Held out, the rate band held
//     0.72 and the mu band 0.59: the days differ more than the band
//     says. Wide: three clusters.
//   - unknown, 8 clusters (lab engines whose config was not read, small
//     and 32B dense): ratios 1.1 to 27.7. The rate band, a factor of 5.4,
//     is too wide to plan on; the mu band 1.84 held 0.89 held out.
//   - pooled, 11 clusters: the row a class with none of its own reads
//     (dense and moe-tp: no development recording read its config as
//     either). Rate factor 4.6, wide; mu 1.56, held out 0.88.
var DecodeClassPriors = []DecodePrior{
	{Cell: "moe-ep", Ratio: 0.6478,
		Rate: FallbackBand{Cell: "moe-ep", Factor: 1.95, Coverage: 0.9, Figures: 2971, Recordings: 3, Clusters: 3,
			HeldOutCoverage: 0.717, Bias: 0.059, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior},
		Mu: FallbackBand{Cell: "moe-ep", Factor: 1.41, Coverage: 0.901, Figures: 1200, Recordings: 3, Clusters: 3,
			HeldOutCoverage: 0.587, Bias: 0.05, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior}},
	{Cell: ClassUnknown, Ratio: 3.086,
		Rate: FallbackBand{Cell: ClassUnknown, Factor: 5.394, Coverage: 0.903, Figures: 287, Recordings: 9, Clusters: 8,
			HeldOutCoverage: 0.882, Bias: -0.167, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior},
		Mu: FallbackBand{Cell: ClassUnknown, Factor: 1.838, Coverage: 1.0, Figures: 110, Recordings: 9, Clusters: 8,
			HeldOutCoverage: 0.887, Bias: -0.133, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior}},
	{Cell: "", Ratio: 1.688,
		Rate: FallbackBand{Factor: 4.553, Coverage: 0.903, Figures: 3258, Recordings: 12, Clusters: 11,
			HeldOutCoverage: 0.835, Bias: -0.117, Calibration: EstimateCalibratedPooled, Source: EstimateDecodeClassPrior},
		Mu: FallbackBand{Factor: 1.562, Coverage: 0.97, Figures: 1310, Recordings: 12, Clusters: 11,
			HeldOutCoverage: 0.881, Bias: -0.056, Calibration: EstimateCalibratedPooled, Source: EstimateDecodeClassPrior}},
}

// MoEClassName is an engine's MoE class as the class table names it (M:
// "dense", "moe-tp", "moe-ep", "unknown"), the cell the fallback bands and
// the class priors are keyed by.
func MoEClassName(c capacity.MoEClass) string { return valueOr(moeClassNames[c]) }

// DecodeClassPriorFor is the prior of a decode engine of MoE class moe
// (MoEClassName): its class's row, else the pooled row. ok
// is false where neither is calibrated.
func DecodeClassPriorFor(moe string) (DecodePrior, bool) {
	var pooled DecodePrior
	havePooled := false
	for _, p := range DecodeClassPriors {
		switch {
		case moe != "" && p.Cell == moe:
			return p, true
		case p.Cell == "" && !havePooled:
			pooled, havePooled = p, true
		}
	}
	return pooled, havePooled
}

// DecodeClassPriorLine is the prior's line for a decode variant whose
// readings are readings: through their latest anchor (itl.PriorAnchor) at
// the prior's Ratio. ok is false with no anchor or no line.
func DecodeClassPriorLine(p DecodePrior, readings []itl.Observation) (itl.Model, itl.Observation, bool) {
	anchor, ok := itl.PriorAnchor(readings)
	if !ok {
		return itl.Model{}, itl.Observation{}, false
	}
	m, ok := itl.PriorLine(p.Ratio, anchor)
	return m, anchor, ok
}
