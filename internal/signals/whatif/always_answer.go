package whatif

import "slices"

// Always answer (slo.SwitchAlwaysAnswer, planner-only): a rate question the
// model refuses is answered anyway, at its band's safe edge, so a sizer
// reading it asks for more replicas, never fewer. The refusal is not lost:
// its reason is a flag (RefusedReason), with AnsweredRefusal beside it, and
// the band is wider than a priced figure's.
//
//   - TargetBelowFloor, TargetNearFloor: no rate at this count is known to
//     meet the target, so the rate is 0, flagged SLOBelowFloor, its band
//     from 0 to the role's at-least rate. A sizer then reads a larger
//     count; where none answers above 0 it reads none in its search.
//   - Any other refusal where the role has an at-least rate (a knee priced
//     from a lower bound of V_P, the served peak, or a figure already at its
//     own safe edge): that rate over AlwaysAnswerFactor, flagged
//     AtLeastFromKnee, its band from that rate over the factor again to the
//     at-least rate itself.
//   - Nothing known: 0, flagged NothingKnown, its band [0, 0].
//
// An InvalidInput refusal is a usage error, not a model's gap: it stands.

// AlwaysAnswerFactor is the factor a stood-in rate is held under its role's
// at-least rate by, and its band's lower side under that again: the TTFT
// fallback's calibrated band (TTFTFallbackBand), the widest a rate figure of
// this package carries.
var AlwaysAnswerFactor = TTFTFallbackBand.Factor

const (
	// AnsweredRefusal is a rate the model refused, answered at the band's
	// safe edge (AnswerRefused); the refusal's reason is a flag beside it.
	AnsweredRefusal Flag = "AnsweredRefusal"
	// SLOBelowFloor is a rate of 0 in place of TargetBelowFloor or
	// TargetNearFloor: no rate at this count is known to meet the target.
	SLOBelowFloor Flag = "SLOBelowFloor"
	// AtLeastFromKnee is a rate held under the role's at-least rate by
	// AlwaysAnswerFactor, in place of a refusal.
	AtLeastFromKnee Flag = "AtLeastFromKnee"
	// NothingKnown is a rate of 0 in place of a refusal with no at-least
	// rate to stand on.
	NothingKnown Flag = "NothingKnown"
)

// RefusedReason is the flag naming the refusal an answer stands in for.
func RefusedReason(r Reason) Flag { return Flag("Refused" + string(r)) }

// AnswerRefused is r where r is not a refusal, or an InvalidInput one; any
// other refusal is answered at its safe edge (see above). atLeast is the
// highest rate the role is known to carry, in the result's unit, 0 where
// none is known. The answer's basis carries atLeast as the TTFT knee where
// ttft is set, so a fleet's operating point reads it.
func AnswerRefused(r Result, atLeast float64, ttft bool) Result {
	u, ok := r.(Unanswerable)
	if !ok || u.Reason == InvalidInput {
		return r
	}
	if !Finite(atLeast) || atLeast < 0 {
		atLeast = 0
	}
	a := Answer{Flags: addFlags(slices.Clone(u.Flags), AnsweredRefusal, RefusedReason(u.Reason))}
	if ttft {
		a.Basis.TTFT = &TTFTBasis{KneeRate: atLeast}
	}
	switch {
	case u.Reason == TargetBelowFloor || u.Reason == TargetNearFloor:
		a.Flags = addFlags(a.Flags, SLOBelowFloor)
		a.Band = &Interval{Lo: 0, Hi: atLeast}
	case atLeast > 0:
		a.Value = atLeast / AlwaysAnswerFactor
		a.Flags = addFlags(a.Flags, AtLeastFromKnee)
		a.Band = &Interval{Lo: a.Value / AlwaysAnswerFactor, Hi: atLeast}
	default:
		a.Flags = addFlags(a.Flags, NothingKnown)
		a.Band = &Interval{}
	}
	return a
}

// AtLeastKneeRate is the prefill role's at-least rate on fl, in requests
// per second: its pods' V_P (else the fallback's, else the fallback's
// served peak) over the busiest pod's prompt work, 0 where neither is known.
func (fl TTFTFleet) AtLeastKneeRate() float64 {
	p := fl.Prefill
	vp := p.VP
	if !(vp > 0) && fl.Fallback != nil {
		vp = fl.Fallback.From.VP
		if !(vp > 0) {
			vp = fl.Fallback.ServedVP
		}
	}
	if !(vp > 0) || p.Replicas < 1 || !(p.PromptTokens > 0) {
		return 0
	}
	r := float64(p.Replicas) * vp / (p.PromptTokens * max(p.Imbalance, 1))
	if !Finite(r) {
		return 0
	}
	return r
}
