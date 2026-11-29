package learnreplay

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The line of a decode variant by its running sequences
// (saturation.SwitchITLSequenceAxis; itl.SequenceLine, whatif.SequenceAxis).
//
// Each steady reading of a variant that is not prefill, at any fill, is kept
// by the running sequences n it read (rowSequences), with its fill and its
// ITL per accepted token (the step's ITL over the tokens it emits, as the
// analyzer's line is, saturation.SwitchITLPerToken). An aggregated reading
// also keeps the prompt tokens its pod computed a second and the engine's
// prefill time a computed token (saturation.SwitchITLAggregatedPrefillShare).

// noteSequences keeps one steady reading of rm at fill k, of a variant of
// role, on the sequence axis; drafts is the variant's k, as rowSequences reads
// it (0: none known).
func (l *lineSamples) noteSequences(rm domain.ReplicaMetrics, role string, k float64, drafts int) {
	if rm.ITLState() != domain.ITLFinite || !(rm.AvgITL > 0) || math.IsInf(rm.AvgITL, 0) {
		return
	}
	n := rowSequences(rm, drafts)
	if !(n > 0) || math.IsInf(n, 0) {
		return
	}
	t := rm.AvgITL
	if rm.SpecAcceptedPerStepKnown && rm.SpecAcceptedPerStep >= 0 && !math.IsInf(rm.SpecAcceptedPerStep, 0) {
		t /= 1 + rm.SpecAcceptedPerStep
	}
	r := itl.SequenceReading{Sequences: n, Fill: k, ITLSec: t}
	if domain.CanonicalRole(role) == domain.RoleBoth && rm.PrefillComputedTokenRateKnown {
		r.PrefillRead, r.PrefillTokenRate = true, rm.PrefillComputedTokenRate
		if rm.AvgPrefillTimeKnown && rm.AvgPrefillTime > 0 && rm.RequestRateKnown && rm.RequestRate > 0 && rm.PrefillComputedTokenRate > 0 {
			// The prompt tokens a request made the pod compute.
			if ieff := rm.PrefillComputedTokenRate / rm.RequestRate; ieff > 0 && !math.IsInf(ieff, 0) {
				r.PrefillSecPerToken = rm.AvgPrefillTime / ieff
			}
		}
	}
	s := l.sequences[rm.VariantName]
	if s == nil {
		s = &itl.SequenceReadings{}
		l.sequences[rm.VariantName] = s
	}
	s.Note(r)
}

// sequenceLineOf is v's line by sequences where on asks for it, the zero
// value otherwise; rowWeighted weights each group's mean by its readings
// (saturation.SwitchITLLineRowWeighted, itl.SequenceReadings.RowWeighted).
func (l *lineSamples) sequenceLineOf(variant string, on, rowWeighted bool) itl.SequenceLine {
	s := l.sequences[variant]
	if !on || s == nil {
		return itl.SequenceLine{}
	}
	s.RowWeighted = rowWeighted
	return s.Fit()
}
