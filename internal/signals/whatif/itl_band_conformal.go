package whatif

import "math"

// The ITL band's conformal calibration (issue
// llm-d-incubation/llm-d-scaling-manager#558; saturation.SwitchITLBandConformal).
//
// A TPOT priced on one ITL line is banded by a block bootstrap of the fit
// window (BootstrapLines, BandAnswer). That band is the window's own
// sampling noise. It does not see the model's error at another load or on
// another day, and on a fleet of more decode pods than the ITL window holds
// readings it has one cycle to draw and no width at all. On held-out
// recordings it held 0.13 to 0.34 of measured figures, against 0.80
// nominal.
//
// The calibration widens the band at each edge by e^q, q a conformal
// quantile of held-out scores, per class cell of the class table's axes,
// stored as data in the shared envelope (EstimateBandRow, source
// EstimateITLBand) and read through the same lookup as every estimate's band
// (Envelope.EstimateBand). The score of a measured m against a figure v
// banded [lo, hi] is ln(lo/m) where m <= v and ln(m/hi) above it, so the
// band at q holds m exactly when the score is at most q, and always holds
// its figure. A figure with no band is banded [v, v]. The rows are computed
// offline, recording-weighted leave one recording out, by the study's
// scorer (the pre-registration the rows cite in the envelope). The planner
// and, when it bands a TPOT, the controller read the same rows.

// ITLBandCalibration is the row an ITL band of a TPOT of statistic (mean,
// p90, ...) on a fleet of class is calibrated by: its class cell's, else
// pooled (EstimateBand). ok is false where none is calibrated.
func (e Envelope) ITLBandCalibration(statistic string, class ModelClass) (EstimateBandRow, bool) {
	return e.EstimateBand(EstimateITLBand, "", EstimateTPOT, statistic, class)
}

// CalibrateITLBand widens a's band, an answer a TPOT of statistic on a
// fleet of class was priced at, by its calibrated row: [min(v, lo e^-q),
// max(v, hi e^q)], v a.Value and [lo, hi] its bootstrap band, [v, v] with
// none. The band names the row (Interval.Calibration). The value, its
// flags and its basis do not move. An answer whose value is not a time
// above 0, or with no row calibrated, comes back unchanged.
func (e Envelope) CalibrateITLBand(a Answer, statistic string, class ModelClass) Answer {
	v := a.Value
	if !(v > 0) || math.IsInf(v, 0) {
		return a
	}
	r, ok := e.ITLBandCalibration(statistic, class)
	if !ok {
		return a
	}
	lo, hi, blocks := v, v, 0
	if a.Band != nil {
		lo, hi, blocks = min(a.Band.Lo, v), max(a.Band.Hi, v), a.Band.Blocks
	}
	a.Band = &Interval{Lo: min(v, lo*math.Exp(-r.Q)), Hi: max(v, hi*math.Exp(r.Q)), Blocks: blocks, Calibration: &r}
	return a
}
