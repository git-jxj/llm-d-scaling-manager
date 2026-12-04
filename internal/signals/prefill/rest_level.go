package prefill

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The router's rest (DecodeTermCycle.RestLevel): what the router's TTFT
// holds outside both engines' TTFTs, the router's mean less the prefill and
// decode engines' means over its window. On a P/D fleet it is the router's
// own request processing (about linear in the prompt), the hops and the
// decode pod's front, and it is not load-driven: a level that is constant
// within a minute and moves across minutes. It is learned as
//
//	rest(I) = Level + PerToken*I
//
// where PerToken is the router's request processing per prompt token (a
// least-squares line of its processing mean on the window's prompt, held at
// or above zero, 0 where the processing series is not read or the prompts
// do not spread), and Level the exponentially forgetting mean of every
// window's rest less that line, at half-life DecodeTermCycle.RestHalfLife.
// Unlike R (HopFit) no window is gated on the load: a queued prefill pod's
// queue is in both the router's mean and the prefill engine's, and the
// difference is the rest whatever the load. A window with the router holding
// requests is left out: that wait is priced apart.
//
// The rest holds a mix effect besides (knee/front): a request sent with no
// stream gets its first byte only at the end of its generation. A share s of
// non-streamed requests adds s times their generation time to the mean, and
// a hump at it to the tail. s is the router's TTFT observations with no
// streaming-TPOT one, 1 - TPOTCountRate/TTFTCountRate (0 where the TPOT
// count is not read), and the generation time the decode rows' mean output
// tokens times their mean ITL: both are mix inputs, read each window and
// carried at the forgetting weights (Share, OutputTokens), and the level is
// what is left, rest - PerToken*I - s*O*ITL, the streamed requests' fixed
// part (the router's render, the API servers and the network).
//
// Behind a coordinator the router's figure is the end-to-end one the
// collector reads (domain.RouterLatency.TTFTSource: the coordinator's client
// TTFT, or its phases combined), so the rest is that figure less the pods'.
// A decode phase read alone (domain.TTFTSourceDecodePhase) is not end to end:
// it reads low by the prefill phase, and no rest is taken from it.

// DefaultRestHalfLife is the rest level's half-life where the cycle names
// none: five minutes, the controller's.
const DefaultRestHalfLife = 5 * time.Minute

// MinRestWindows is the fewest router windows a rest level is read from.
const MinRestWindows = 5

// minRestPromptSpread is the least ratio of the longest to the shortest
// window prompt for the processing line's slope to be read.
const minRestPromptSpread = 1.1

// Why no rest level was learned.
const (
	// TooFewRestWindows is a rest with fewer than MinRestWindows windows.
	TooFewRestWindows Refusal = "TooFewRestWindows"
	// NonPositiveRest is a rest level not above zero at the windows' mean
	// prompt.
	NonPositiveRest Refusal = "NonPositiveRest"
)

// RestFit is the router's rest as learned (DecodeTermCycle.RestLevel):
// Level + PerToken*I, seconds.
type RestFit struct {
	Level, PerToken float64
	// PromptTokens is the windows' mean prompt at the same forgetting
	// weights, and Low and High the p10 and p90 of the windows' rest less
	// the line, seconds: the spread across minutes, reported.
	PromptTokens, Low, High float64
	// Share is the non-streamed share s and OutputTokens their mean output
	// tokens (the decode rows'), at the forgetting weights; Generation the
	// mean of s*O*ITL the level was taken net of, seconds, reported.
	Share, OutputTokens, Generation float64
	// Windows is the windows read; HalfLife the forgetting's.
	Windows  int
	HalfLife time.Duration
	// Refused says why no level stands; "" with one.
	Refused Refusal
}

// Set says r holds a level.
func (r RestFit) Set() bool { return r.Refused == "" && r.Windows > 0 }

// restSample is one router window's rest.
type restSample struct {
	at                    time.Time
	rest, prompt, process float64
	processRead           bool
	// share is s, out the decode rows' mean output tokens and itl their
	// mean ITL over the window.
	share, out, itl float64
}

// observeRest takes the router window's rest once a SampleSpacing: the
// router's mean less the engines' rate-weighted means over the window's
// cycles (w.engines, already cut to its span), with cycles enough spanning
// it and none held.
func (w *DecodeTermWindow) observeRest(c DecodeTermCycle, router float64, r *domain.RouterLatency, span time.Duration) {
	w.restHalfLife = c.RestHalfLife
	if r.TTFTSource == domain.TTFTSourceDecodePhase {
		return
	}
	if !w.lastRest.IsZero() && c.Now.Sub(w.lastRest) < SampleSpacing {
		return
	}
	cycles := w.engines
	if len(cycles) < MinHopCycles || float64(cycles[len(cycles)-1].at.Sub(cycles[0].at)) < minHopWindowShare*float64(span) {
		return
	}
	for _, e := range cycles {
		if e.held {
			return
		}
	}
	m := halfMeans(cycles)
	rest := router - m.prefill - m.decode
	if !isFinite(rest) || !(m.prompt > 0) {
		return
	}
	s := restSample{at: c.Now, rest: rest, prompt: m.prompt}
	if r.TPOTCountRate > 0 && r.TTFTCountRate > 0 {
		s.share = min(max(1-r.TPOTCountRate/r.TTFTCountRate, 0), 1)
	}
	var wo, wi, rw float64
	for _, e := range cycles {
		if e.out > 0 && e.itl > 0 {
			wo += e.rate * e.out
			wi += e.rate * e.itl
			rw += e.rate
		}
	}
	if rw > 0 {
		s.out, s.itl = wo/rw, wi/rw
	}
	if r.ProcessingCountRate > 0 && finitePositive(r.ProcessingSumRate) {
		s.process, s.processRead = r.ProcessingSumRate/r.ProcessingCountRate, true
	}
	w.lastRest = c.Now
	w.rests = append(w.rests, s)
	if len(w.rests) > maxHopSamples {
		w.rests = slices.Clone(w.rests[len(w.rests)-maxHopSamples:])
	}
}

// fitRest is the rest level of the samples as of now (the file's comment).
func fitRest(samples []restSample, now time.Time, halfLife time.Duration) RestFit {
	if halfLife <= 0 {
		halfLife = DefaultRestHalfLife
	}
	out := RestFit{Windows: len(samples), HalfLife: halfLife}
	if len(samples) < MinRestWindows {
		out.Refused = TooFewRestWindows
		return out
	}
	var xs, ys []float64
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range samples {
		if s.processRead {
			xs, ys = append(xs, s.prompt), append(ys, s.process)
			lo, hi = min(lo, s.prompt), max(hi, s.prompt)
		}
	}
	if len(xs) >= MinRestWindows && hi >= minRestPromptSpread*lo {
		if _, slope := ols(xs, ys); isFinite(slope) && slope > 0 {
			out.PerToken = slope
		}
	}
	var sw, level, prompt, share, output, gen float64
	left := make([]float64, 0, len(samples))
	for _, s := range samples {
		wt := math.Exp2(-float64(now.Sub(s.at)) / float64(halfLife))
		g := s.share * s.out * s.itl
		l := s.rest - out.PerToken*s.prompt - g
		sw += wt
		level += wt * l
		prompt += wt * s.prompt
		share += wt * s.share
		output += wt * s.out
		gen += wt * g
		left = append(left, l)
	}
	if !(sw > 0) {
		out.Refused = TooFewRestWindows
		return out
	}
	out.Level, out.PromptTokens = level/sw, prompt/sw
	out.Share, out.OutputTokens, out.Generation = share/sw, output/sw, gen/sw
	slices.Sort(left)
	out.Low, out.High = percentileSorted(left, 0.1), percentileSorted(left, 0.9)
	if !(out.Level+out.PerToken*out.PromptTokens > 0) || !isFinite(out.Level) {
		out.Refused = NonPositiveRest
	}
	return out
}
