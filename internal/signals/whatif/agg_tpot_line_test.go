package whatif

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// aggTPOTSteps are 40 steps of 6 aggregated pods whose ITL is
// B + A_n n + c x (onSeq) or B + A k + c x, with the KV fill k and the
// running sequences n drawn apart, x the prefill tokens a step (rate x
// computed x ITL, so ITL = (B + A n) / (1 - c rate computed)).
func aggTPOTSteps(onSeq bool) []MixtureStep {
	const b, an, ak, c = 0.012, 6e-4, 0.15, 2e-5
	rng := rand.New(rand.NewPCG(9, 9))
	out := make([]MixtureStep, 0, 40)
	for range 40 {
		st := MixtureStep{Aggregated: true, Cycles: 20}
		for range 6 {
			lam := 0.3 + 1.2*rng.Float64()
			n := 2 + 8*rng.Float64()
			k := 0.01 + 0.04*rng.Float64()
			xc := 1500 + 1000*rng.Float64()
			load := ak * k
			if onSeq {
				load = an * n
			}
			itl := (b + load) / (1 - c*lam*xc)
			st.Ranks = append(st.Ranks, MixtureRank{Rate: lam, PrefillTime: 0.2, QueueTime: 0.01, TTFT: 0.5, Computed: xc, Prompt: 60e3})
			st.RankDecodes = append(st.RankDecodes, RankDecode{ITL: itl, KVFill: k, GenRate: lam * 700, SpecPerStep: 1.4, Output: 700, Running: n})
			st.Rate += lam
		}
		out = append(out, st)
	}
	return out
}

var aggTPOTClass = AggClass{KVRead: true, Speculative: true}

// select reads the axis from the data: the running sequences where the ITL
// follows them, the fill where it follows the fill; each recovers its line.
func TestAggTPOTLine_SelectReadsTheAxis(t *testing.T) {
	l, err := FitAggTPOTLine(aggTPOTSteps(true), aggTPOTClass, AggTPOTSelect)
	if err != nil || l.Unidentified != "" {
		t.Fatalf("err %v %q", err, l.Unidentified)
	}
	if l.Axis != AggTPOTSeq || !(l.R2Seq > l.R2Fill) {
		t.Errorf("on a sequence-bound truth: axis %s (R2 seq %.3f fill %.3f), want seq", l.Axis, l.R2Seq, l.R2Fill)
	}
	if math.Abs(l.A/6e-4-1) > 0.01 || math.Abs(l.B/0.012-1) > 0.01 || math.Abs(l.C/2e-5-1) > 0.02 {
		t.Errorf("the running line B %.4g A %.4g C %.4g, want 0.012 6e-4 2e-5", l.B, l.A, l.C)
	}
	// Negative control: the same select on a fill-bound truth takes the fill.
	f, err := FitAggTPOTLine(aggTPOTSteps(false), aggTPOTClass, AggTPOTSelect)
	if err != nil || f.Axis != AggTPOTFill {
		t.Errorf("on a fill-bound truth: axis %s (R2 seq %.3f fill %.3f) err %v, want fill", f.Axis, f.R2Seq, f.R2Fill, err)
	}
	if _, err := ParseAggTPOTAxis("both"); err == nil {
		t.Error("an unknown axis parsed")
	}
}

// The mean TPOT is each pod's step time at its share of the rate (Little's
// law on the running sequences) over 1 + its accepted drafts, the pods'
// weighted by rate; a rate past the root is refused as saturated.
func TestAggTPOTLine_MeanTPOTIsLittlesLaw(t *testing.T) {
	l, err := FitAggTPOTLine(aggTPOTSteps(true), aggTPOTClass, AggTPOTSeq)
	if err != nil || l.Unidentified != "" {
		t.Fatalf("err %v %q", err, l.Unidentified)
	}
	st := MixtureStep{Aggregated: true, Rate: 1,
		Ranks:       []MixtureRank{{Rate: 1, PrefillTime: 0.2, QueueTime: 0.01, Computed: 2000, Prompt: 60e3}},
		RankDecodes: []RankDecode{{ITL: 0.015, KVFill: 0.02, SpecPerStep: 1.5, Output: 800, Running: 5}}}
	md := 800 / 2.5
	want := l.B / (1 - l.A*md - l.C*2000) / 2.5
	got, why, sat := l.MeanTPOT(st, 1)
	if why != "" || sat || math.Abs(got/want-1) > 1e-9 {
		t.Errorf("TPOT %.6g (%q, saturated %v), want %.6g", got, why, sat, want)
	}
	if _, why, sat := l.MeanTPOT(st, 1/(l.A*md)); !sat || !strings.Contains(why, "aggregated knee") {
		t.Errorf("past the knee: %q saturated %v, want refused as saturated", why, sat)
	}
	// Negative control: the fill axis on a fleet whose fill does not spread
	// is not identified, and says why.
	steps := aggTPOTSteps(true)
	for i := range steps {
		for j := range steps[i].RankDecodes {
			steps[i].RankDecodes[j].KVFill = 0.02
		}
	}
	f, _ := FitAggTPOTLine(steps, aggTPOTClass, AggTPOTFill)
	if f.Unidentified == "" {
		t.Error("a fill that does not spread identified the fill line")
	}
	if _, why, _ := f.MeanTPOT(st, 1); !strings.Contains(why, "not identified") {
		t.Errorf("an unidentified line priced: %q", why)
	}
}
