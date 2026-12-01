package learnreplay

import (
	"maps"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// ControllerSample is what the controller published for a cycle's counted
// variants (domain.ControllerReading), by role. A figure is read only where
// every counted variant of its kind carried it: a sum over the variants
// that published one would read low, so a partial reading is no reading.
type ControllerSample struct {
	// PrefillSuggested and DecodeSuggested are X summed over each role's
	// counted variants (llmsm_replicas_suggested); SuggestedRead says every
	// counted variant carried one. Without it both say nothing.
	PrefillSuggested, DecodeSuggested int
	SuggestedRead                     bool
	// PrefillProvided and DecodeProvided are Y, likewise
	// (llmsm_replicas_provided), and ProvidedRead whether they were read.
	PrefillProvided, DecodeProvided int
	ProvidedRead                    bool
	// PrefillShort and DecodeShort are the part of X minus Y each reason
	// accounts for, summed over the role's variants (llmsm_replicas_short);
	// nil where no variant was held below X.
	PrefillShort, DecodeShort map[string]int
	// TTFTSeconds and TPOTSeconds are the latency the slo analyzer
	// predicted at the running replicas, by statistic: the worst counted
	// variant's (llmsm_slo_predicted_*_seconds, learner slo). Nil where none
	// carried one.
	TTFTSeconds, TPOTSeconds map[string]float64
}

// controllerCount sums the controller's readings of a cycle's counted
// variants into a ControllerSample.
type controllerCount struct {
	s                                 ControllerSample
	states, suggested, provided, read int
}

// add counts one counted variant of role with its reading r (nil: none).
func (c *controllerCount) add(role string, r *domain.ControllerReading) {
	c.states++
	if r == nil {
		return
	}
	c.read++
	if r.SuggestedSet {
		c.suggested++
		if role == domain.RolePrefill {
			c.s.PrefillSuggested += max(r.Suggested, 0)
		} else {
			c.s.DecodeSuggested += max(r.Suggested, 0)
		}
	}
	if r.ProvidedSet {
		c.provided++
		if role == domain.RolePrefill {
			c.s.PrefillProvided += max(r.Provided, 0)
		} else {
			c.s.DecodeProvided += max(r.Provided, 0)
		}
	}
	short := &c.s.DecodeShort
	if role == domain.RolePrefill {
		short = &c.s.PrefillShort
	}
	for reason, n := range r.Short {
		if *short == nil {
			*short = map[string]int{}
		}
		(*short)[reason] += n
	}
	c.s.TTFTSeconds = worstOf(c.s.TTFTSeconds, r.TTFTSeconds)
	c.s.TPOTSeconds = worstOf(c.s.TPOTSeconds, r.TPOTSeconds)
}

// worstOf is into with each statistic of from raised to from's where it is
// higher.
func worstOf(into, from map[string]float64) map[string]float64 {
	if len(from) == 0 {
		return into
	}
	if into == nil {
		return maps.Clone(from)
	}
	for k, v := range from {
		if w, ok := into[k]; !ok || v > w {
			into[k] = v
		}
	}
	return into
}

// sample is the cycle's ControllerSample, nil where no counted variant
// carried a reading. X and Y are read only where every counted variant
// carried them, and the short reasons and the latency only where every
// counted variant carried a reading: a variant with none may be the one
// held short, or the worst.
func (c *controllerCount) sample() *ControllerSample {
	if c.read == 0 {
		return nil
	}
	s := c.s
	if c.read != c.states {
		s.PrefillShort, s.DecodeShort, s.TTFTSeconds, s.TPOTSeconds = nil, nil, nil, nil
	}
	if s.SuggestedRead = c.suggested == c.states; !s.SuggestedRead {
		s.PrefillSuggested, s.DecodeSuggested = 0, 0
	}
	if s.ProvidedRead = c.provided == c.states; !s.ProvidedRead {
		s.PrefillProvided, s.DecodeProvided = 0, 0
	}
	return &s
}

// ControllerSampleOf is the ControllerSample of a cycle's input whose
// variant states carry the controller's readings (VariantState.Controller),
// counted over the variants v names as Series counts the recorded ones:
// the same roles, and X and Y read only where every counted variant
// carried them. The controller replay reads its own decisions so.
func ControllerSampleOf(in domain.AnalyzerInput, v SeriesVariants) *ControllerSample {
	return sampleOf(in, time.Time{}, v).Controller
}
