package whatif

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// spreadTruth is a population of aggregated requests whose TTFT is
// F + hop(L) + q + cu x + cc (L - x): the hop grows with the whole prompt L,
// the computed tokens x and the queue q are independent of it.
type spreadTruth struct {
	f, cu, cc float64
	l, x, q   []float64
	hop       []float64
	ttft      []float64
}

func newSpreadTruth(n int, seed uint64, promptScale float64) spreadTruth {
	return newSpreadTruthQ(n, seed, promptScale, 0.02)
}

func newSpreadTruthQ(n int, seed uint64, promptScale, queueMean float64) spreadTruth {
	rng := rand.New(rand.NewPCG(seed, 3))
	tr := spreadTruth{f: 0.12, cu: 2.7e-5, cc: 3e-6}
	for range n {
		l := promptScale * math.Exp(0.6*rng.NormFloat64())
		x := min(800*math.Exp(1.3*rng.NormFloat64()), l)
		q := queueMean * rng.ExpFloat64()
		h := 0.04 + 3.5e-6*l
		tr.l, tr.x, tr.q, tr.hop = append(tr.l, l), append(tr.x, x), append(tr.q, q), append(tr.hop, h)
		tr.ttft = append(tr.ttft, tr.f+h+q+tr.cu*x+tr.cc*(l-x))
	}
	return tr
}

// cumOf is xs as a cumulative histogram on geometric edges from lo by ratio,
// +Inf the total, the way a recording holds one.
func cumOf(xs []float64, lo, ratio float64) map[float64]float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	b := map[float64]float64{}
	for le := lo; le < 2*s[len(s)-1]; le *= ratio {
		n, _ := slices.BinarySearch(s, le)
		b[le] = float64(n)
	}
	b[math.Inf(1)] = float64(len(s))
	return b
}

func meanOf(xs []float64) float64 {
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

// step is tr as one measured step: its histograms, its router's mean, p90
// and hop, and one pod at its mean tokens and queue.
func (tr spreadTruth) step() MixtureStep {
	l, x := meanOf(tr.l), meanOf(tr.x)
	return MixtureStep{
		Aggregated: true, Rate: 1, Cycles: 1,
		Ranks:                []MixtureRank{{Rate: 1, QueueTime: meanOf(tr.q), TTFT: 1, Computed: x, Prompt: l}},
		Prompt:               cumOf(tr.l, 1, 1.1),
		Computed:             cumOf(tr.x, 1, 1.1),
		Queue:                cumOf(tr.q, 1e-4, 1.1),
		RouterProcessingHist: cumOf(tr.hop, 1e-3, 1.05),
		RouterProcessingMean: meanOf(tr.hop),
		RouterMean:           meanOf(tr.ttft),
		RouterP90:            SampleQuantile(tr.ttft, 0.9),
	}
}

func (tr spreadTruth) level() AggStructural {
	return AggStructural{Mode: AggStructuralSpread, CU: tr.cu, CC: tr.cc, F0: tr.f, Hop: meanOf(tr.hop)}
}

// The spread's mean is the level, and its p90 and p95 are the population's,
// drawn from the step's histograms alone.
func TestAggSpread_RecoversThePopulationsTail(t *testing.T) {
	tr := newSpreadTruth(40000, 1, 60e3)
	a, st := tr.level(), tr.step()
	level, ok := a.Level(st)
	if !ok {
		t.Fatal("no level")
	}
	structNear(t, "level", level, st.RouterMean, 1e-9)
	ts, why := a.spreadDraws(st, level)
	if why != "" {
		t.Fatal(why)
	}
	structNear(t, "draws' mean", meanOf(ts), level, 1e-9)
	q, why := a.SpreadQuantiles(st, level, 0.5, 0.9, 0.95)
	if why != "" {
		t.Fatal(why)
	}
	structNear(t, "p50", q[0], SampleQuantile(tr.ttft, 0.5), 0.03)
	structNear(t, "p90", q[1], SampleQuantile(tr.ttft, 0.9), 0.03)
	structNear(t, "p95", q[2], SampleQuantile(tr.ttft, 0.95), 0.03)
}

// The hop's spread is read from its own histogram: without one the hop is
// the step's mean, and the p90 is shorter than the population's.
func TestAggSpread_HopSpreadComesFromItsHistogram(t *testing.T) {
	tr := newSpreadTruth(40000, 2, 60e3)
	a, st := tr.level(), tr.step()
	level, _ := a.Level(st)
	with, _ := a.SpreadQuantiles(st, level, 0.9)
	st.RouterProcessingHist = nil
	without, why := a.SpreadQuantiles(st, level, 0.9)
	if why != "" {
		t.Fatal(why)
	}
	if !(without[0] < 0.97*with[0]) {
		t.Errorf("p90 without the hop's histogram %.4g, with %.4g: want it shorter", without[0], with[0])
	}
	if with[0] < 0.97*SampleQuantile(tr.ttft, 0.9) {
		t.Errorf("p90 with the hop's histogram %.4g under the population's %.4g", with[0], SampleQuantile(tr.ttft, 0.9))
	}
}

// The width moves with the step: a step with longer prompts has a longer
// tail, which a closure fitted elsewhere would not show.
func TestAggSpread_WidthMovesWithTheStepsPrompts(t *testing.T) {
	short, long := newSpreadTruth(20000, 3, 30e3), newSpreadTruth(20000, 3, 90e3)
	p90 := func(tr spreadTruth) float64 {
		a, st := tr.level(), tr.step()
		level, _ := a.Level(st)
		q, why := a.SpreadQuantiles(st, level, 0.9)
		if why != "" {
			t.Fatal(why)
		}
		return q[0] - level
	}
	if !(p90(long) > 1.5*p90(short)) {
		t.Errorf("p90 less mean: long prompts %.4g, short %.4g", p90(long), p90(short))
	}
}

// A step whose queue dominates its tail draws the queue's spread from its
// own histogram.
func TestAggSpread_QueueSpreadComesFromItsHistogram(t *testing.T) {
	tr := newSpreadTruthQ(40000, 5, 60e3, 0.6)
	a, st := tr.level(), tr.step()
	level, _ := a.Level(st)
	q, why := a.SpreadQuantiles(st, level, 0.9, 0.95)
	if why != "" {
		t.Fatal(why)
	}
	structNear(t, "p90", q[0], SampleQuantile(tr.ttft, 0.9), 0.03)
	structNear(t, "p95", q[1], SampleQuantile(tr.ttft, 0.95), 0.03)
}

func TestAggSpread_RefusesAStepWithoutTokenHistograms(t *testing.T) {
	tr := newSpreadTruth(2000, 4, 60e3)
	a, st := tr.level(), tr.step()
	st.Prompt = nil
	if _, why := a.SpreadQuantiles(st, 1, 0.9); !strings.Contains(why, "histogram") {
		t.Errorf("no prompt histogram: refusal %q", why)
	}
	st = tr.step()
	st.Computed = map[float64]float64{}
	if _, why := a.SpreadQuantiles(st, 1, 0.9); !strings.Contains(why, "histogram") {
		t.Errorf("empty computed histogram: refusal %q", why)
	}
}

// The spread's own fit-window checks read 1 on steps it prices exactly, and
// are 0 (no bound admits it) in the other modes.
func TestAggSpread_SelfCheckOnTheFitWindow(t *testing.T) {
	steps := make([]MixtureStep, 0, 12)
	for i := range 12 {
		st := newSpreadTruth(8000, uint64(10+i), 40e3+5e3*float64(i)).step()
		st.At = time.Date(2026, 1, 1, 0, 5*i, 0, 0, time.UTC)
		steps = append(steps, st)
	}
	a := newSpreadTruth(1, 10, 40e3).level()
	a.selfCheck(steps)
	structNear(t, "self mean", a.SelfMean, 1, 1e-9)
	structNear(t, "self p90", a.SelfP90, 1, 0.04)
	if why := a.spreadChecks(); len(why) != 0 {
		t.Errorf("checks failed on its own steps: %v", why)
	}
	a.SelfP90 = 0.6
	if why := a.spreadChecks(); len(why) != 1 || !strings.Contains(why[0], "own p90") {
		t.Errorf("p90 0.6: %v", why)
	}
	if why := (AggStructural{Mode: AggStructuralSpread}).spreadChecks(); len(why) != 2 {
		t.Errorf("unchecked level passed: %v", why)
	}
}

// With the spread on, its own checks replace v2agg's on its line; in every
// other mode v2agg's checks stand.
func TestIdentifiedAgg_SpreadReplacesV2aggsFitChecks(t *testing.T) {
	fitted := func(s *AggStructural) *RankMixtureFitted {
		return &RankMixtureFitted{Report: RankMixtureReport{FitMean: 0.72, FitP90: 0.64,
			Aggregated: &RankMixtureAgg{CIdentified: true, AIdentified: true, Class: AggClass{KVRead: true}, Structural: s}}}
	}
	ok := &AggStructural{Mode: AggStructuralSpread, SelfMean: 1.01, SelfP90: 0.97}
	if got := fitted(ok).identifiedAgg().Report.Abstained; got != "" {
		t.Errorf("spread with its checks met abstained: %q", got)
	}
	short := &AggStructural{Mode: AggStructuralSpread, SelfMean: 1.01, SelfP90: 0.7}
	if got := fitted(short).identifiedAgg().Report.Abstained; !strings.Contains(got, "structural spread's own p90") ||
		strings.Contains(got, "fit window's own mean") {
		t.Errorf("spread with a short p90: %q", got)
	}
	for _, s := range []*AggStructural{nil, {Mode: AggStructuralOn}} {
		if got := fitted(s).identifiedAgg().Report.Abstained; !strings.Contains(got, "fit window's own mean not priced") {
			t.Errorf("%v: v2agg's checks did not stand: %q", s, got)
		}
	}
	unid := &AggStructural{Mode: AggStructuralSpread, Unidentified: "the uncached-token cost's n_eff 10 under 500"}
	if got := fitted(unid).identifiedAgg().Report.Abstained; !strings.Contains(got, "structural level not identified") {
		t.Errorf("unidentified spread: %q", got)
	}
}
