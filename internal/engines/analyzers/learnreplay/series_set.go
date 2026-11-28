package learnreplay

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SeriesWant is what a replay collects beside its state, in its own pass
// (StatesRead): the series of the model (SeriesFrom), and with Latency each
// cycle's latency (SeriesWithLatencyFrom), with Mixture the rank mixture's
// cycles (MixtureSeriesFrom), with Decode the TPOT distribution's
// (DecodeSeriesFrom).
type SeriesWant struct {
	Latency, Mixture, Decode bool
}

// maxSeriesPairs bounds the pairs of variants a SeriesSet collects: past
// it, a recording of that many variants is read again by each reader, as
// before.
const maxSeriesPairs = 16

// The names a SeriesSet keeps the series of a variant not yet seen under:
// no variant has a NUL in its name.
const (
	unseenPrefill = "\x00prefill"
	unseenDecode  = "\x00decode"
)

// SeriesSet is every series a plan of one model may read from a recording,
// collected in the replay's pass: one per pair of a prefill and a decode
// variant the recording names, since which pair a plan prices is known only
// from the state at the replay's end. Each cycle is read as SeriesFrom,
// MixtureSeriesFrom and DecodeSeriesFrom read it, from the input the replay
// decoded, so that a pair's series is theirs.
//
// A variant name is compared by those readers only with the rows and states
// of one side: a prefill name with prefill rows, a decode name with every
// other row. So before a name is first seen on its side, its series are those
// of a name never seen (unseenPrefill, unseenDecode); they are copied from
// those when it is.
type SeriesSet struct {
	ns, model string
	want      SeriesWant
	// prefill and decode are the names of each side, first seen first: the
	// prefill side has every prefill variant too (""), and both an unseen
	// name.
	prefill, decode []string
	pairs           map[SeriesVariants]*pairSeries
	// decodes is the TPOT distribution's cycles of each decode name; they
	// read no prefill name.
	decodes map[string][]whatif.DecodeCycle
	// over says the recording names more pairs than maxSeriesPairs: none
	// is kept.
	over bool
	err  error
}

// pairSeries is one pair's series.
type pairSeries struct {
	samples []CycleSample
	latency []CycleLatency
	mixture []whatif.MixtureCycle
}

// newSeriesSet is an empty set of the series of ns/model.
func newSeriesSet(ns, model string, want SeriesWant) *SeriesSet {
	s := &SeriesSet{ns: ns, model: model, want: want, prefill: []string{"", unseenPrefill}, decode: []string{unseenDecode},
		pairs: map[SeriesVariants]*pairSeries{}, decodes: map[string][]whatif.DecodeCycle{}}
	for _, p := range s.prefill {
		s.pairs[SeriesVariants{Prefill: p, Decode: unseenDecode}] = &pairSeries{}
	}
	return s
}

// observe reads one saturation Analyze input, of any model, read at at.
func (s *SeriesSet) observe(in domain.AnalyzerInput, at time.Time) {
	if s.over || in.Namespace != s.ns || in.ModelID != s.model {
		return
	}
	roles := rolesOf(in)
	for _, vs := range in.VariantStates {
		s.see(vs.VariantName, domain.CanonicalRole(vs.Role) == domain.RolePrefill)
	}
	for _, rm := range in.ReplicaMetrics {
		s.see(rm.VariantName, domain.CanonicalRole(roles[rm.VariantName]) == domain.RolePrefill)
	}
	if s.over {
		return
	}
	for v, p := range s.pairs {
		p.samples = append(p.samples, sampleOf(in, at, v))
		if s.want.Latency {
			p.latency = append(p.latency, latencyOf(in, at, v))
		}
		if s.want.Mixture {
			p.mixture = append(p.mixture, mixtureCycleOf(in, at, v))
		}
	}
	if s.want.Decode {
		for _, d := range s.decode {
			s.decodes[d] = append(s.decodes[d], decodeCycleOf(in, at, SeriesVariants{Decode: d}))
		}
	}
}

// see notes name, on the prefill side or the decode side, before the cycle
// it is in is read: a name first seen on its side takes the series of the
// unseen name of that side so far.
func (s *SeriesSet) see(name string, prefillSide bool) {
	side := &s.decode
	if prefillSide {
		side = &s.prefill
	}
	if slices.Contains(*side, name) {
		return
	}
	if (len(s.prefill)+b2i(prefillSide))*(len(s.decode)+b2i(!prefillSide)) > maxSeriesPairs {
		s.over, s.pairs, s.decodes = true, nil, nil
		return
	}
	*side = append(*side, name)
	if prefillSide {
		for _, d := range s.decode {
			s.pairs[SeriesVariants{Prefill: name, Decode: d}] = s.pairs[SeriesVariants{Prefill: unseenPrefill, Decode: d}].clone()
		}
		return
	}
	for _, p := range s.prefill {
		s.pairs[SeriesVariants{Prefill: p, Decode: name}] = s.pairs[SeriesVariants{Prefill: p, Decode: unseenDecode}].clone()
	}
	s.decodes[name] = slices.Clone(s.decodes[unseenDecode])
}

// b2i is 1 for true.
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// clone is p with series of its own, the cycles shared.
func (p *pairSeries) clone() *pairSeries {
	return &pairSeries{samples: slices.Clone(p.samples), latency: slices.Clone(p.latency), mixture: slices.Clone(p.mixture)}
}

// fail records the error a reader of the series met past the replay's end,
// the first one; nothing is read after it.
func (s *SeriesSet) fail(err error) {
	if s.err == nil {
		s.err = err
	}
}

// pair is v's series, false where the set does not hold them: more pairs
// than it keeps, or a name the recording never gave the model on its side,
// which a plan never prices.
func (s *SeriesSet) pair(v SeriesVariants) (*pairSeries, bool) {
	if s == nil || s.over {
		return nil, false
	}
	p, ok := s.pairs[v]
	return p, ok && v.Prefill != unseenPrefill && v.Decode != unseenDecode
}

// Series is SeriesWithLatencyFrom's samples and latency of v, the latency
// nil unless asked for (SeriesWant.Latency), and the error the series' read
// met; ok is false where the set does not hold v (pair), and v is then read
// on its own pass.
func (s *SeriesSet) Series(v SeriesVariants) (samples []CycleSample, latency []CycleLatency, ok bool, err error) {
	p, ok := s.pair(v)
	if !ok {
		return nil, nil, false, nil
	}
	if s.err != nil {
		return nil, nil, true, s.err
	}
	return p.samples, p.latency, true, nil
}

// Mixture is MixtureSeriesFrom's cycles of v, as Series is.
func (s *SeriesSet) Mixture(v SeriesVariants) ([]whatif.MixtureCycle, bool, error) {
	p, ok := s.pair(v)
	if !ok || !s.want.Mixture {
		return nil, false, nil
	}
	if s.err != nil {
		return nil, true, s.err
	}
	return p.mixture, true, nil
}

// Decode is DecodeSeriesFrom's cycles of v, as Series is.
func (s *SeriesSet) Decode(v SeriesVariants) ([]whatif.DecodeCycle, bool, error) {
	if _, ok := s.pair(v); !ok || !s.want.Decode {
		return nil, false, nil
	}
	if s.err != nil {
		return nil, true, s.err
	}
	return s.decodes[v.Decode], true, nil
}
