package whatif

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// aggTailTruth is spreadTruth with an engine-side spread the token counts do not
// explain: each request's engine TTFT is its token work and queue plus an
// exponential part of its own (pre-queue contention, the decode steps it
// shares), the part AggStructuralSpread cannot draw.
type aggTailTruth struct {
	spreadTruth
	rest   float64
	engine []float64
}

func newTailTruth(n int, seed uint64) aggTailTruth {
	tr := aggTailTruth{spreadTruth: newSpreadTruth(n, seed, 60e3), rest: 0.05}
	rng := rand.New(rand.NewPCG(seed, 11))
	for i := range tr.ttft {
		noise := 1.2 * rng.ExpFloat64()
		e := tr.q[i] + tr.cu*tr.x[i] + tr.cc*(tr.l[i]-tr.x[i]) + noise
		tr.engine = append(tr.engine, e)
		tr.ttft[i] = tr.rest + tr.hop[i] + e
	}
	return tr
}

func (tr aggTailTruth) step() MixtureStep {
	st := tr.spreadTruth.step()
	st.PrefillTTFTHist = cumOf(tr.engine, 1e-3, 1.05)
	st.PrefillTTFT = meanOf(tr.engine)
	st.RouterMean = meanOf(tr.ttft)
	st.RouterP90 = SampleQuantile(tr.ttft, 0.9)
	return st
}

// The tail's draws take the engine side from the engines' own TTFT histogram:
// with an engine spread the tokens do not explain, its p90 and p95 hold the
// population's (comonotone, so at or a little above), while
// AggStructuralSpread's, at the same level, read short. The negative control
// is that second reading.
func TestAggTail_CoversTheEngineSpreadTheTokensMiss(t *testing.T) {
	tr := newTailTruth(40000, 3)
	st := tr.step()
	level := st.RouterMean
	truth90, truth95 := SampleQuantile(tr.ttft, 0.9), SampleQuantile(tr.ttft, 0.95)

	tail := AggStructural{Mode: AggStructuralTail, CU: tr.cu, CC: tr.cc, Hop: meanOf(tr.hop), Rest: tr.rest}
	q, why := tail.SpreadQuantiles(st, level, 0.9, 0.95)
	if why != "" {
		t.Fatal(why)
	}
	for i, truth := range []float64{truth90, truth95} {
		if r := q[i] / truth; r < 0.98 || r > 1.15 {
			t.Errorf("tail quantile %d reads %.3f of the population's, want 0.98-1.15", i, r)
		}
	}

	spread := AggStructural{Mode: AggStructuralSpread, CU: tr.cu, CC: tr.cc, Hop: meanOf(tr.hop), F0: tr.rest}
	q2, why := spread.SpreadQuantiles(st, level, 0.9)
	if why != "" {
		t.Fatal(why)
	}
	t.Logf("tail p90 %.3f p95 %.3f of the population's; token-drawn p90 %.3f", q[0]/truth90, q[1]/truth95, q2[0]/truth90)
	if r := q2[0] / truth90; r >= 0.95 {
		t.Errorf("negative control: the token-drawn spread reads p90 at %.3f of the population's, want it short (< 0.95)", r)
	}
}

// A step whose pods record no engine TTFT histogram is refused with the
// reason, and the draws' mean is the level.
func TestAggTail_RefusesWithoutTheEngineHistogramAndKeepsTheLevel(t *testing.T) {
	tr := newTailTruth(5000, 5)
	st := tr.step()
	a := AggStructural{Mode: AggStructuralCPU, Hop: meanOf(tr.hop), Rest: tr.rest}
	ts, why := a.tailDraws(st, 0.9)
	if why != "" {
		t.Fatal(why)
	}
	if m := meanOf(ts); math.Abs(m-0.9) > 1e-9 {
		t.Errorf("the draws' mean is %.6f, want the level 0.9", m)
	}
	st.PrefillTTFTHist = nil
	if _, why := a.SpreadQuantiles(st, 0.9, 0.9); !strings.Contains(why, "no engine TTFT histogram") {
		t.Errorf("refusal %q, want the missing engine TTFT histogram named", why)
	}
}

// cpuSteps are steps of one pod each whose router mean is
// F + hop + queue + tokens + d z exactly, z the pod's rate times its prompt.
func cpuSteps(f float64, rates []float64) []MixtureStep { return cpuStepsAt(f, cpuTrueD, rates, true) }

// cpuTrueD is the d the cpu steps carry.
const cpuTrueD = 1.2e-6

// cpuStepsAt is cpuSteps, its prompts spread where vary.
func cpuStepsAt(f, d float64, rates []float64, vary bool) []MixtureStep {
	out := make([]MixtureStep, 0, len(rates))
	for i, lam := range rates {
		l, x := 60e3, 1500.0
		if vary {
			l += float64(i%7) * 2e3
		}
		tok := 2.7e-5*x + 3e-6*(l-x)
		out = append(out, MixtureStep{Aggregated: true, Rate: lam, Cycles: 1, RouterProcessingMean: 0.25,
			Ranks:      []MixtureRank{{Rate: lam, QueueTime: 0.01, TTFT: 1, Computed: x, Prompt: l}},
			RouterMean: f + 0.25 + 0.01 + tok + d*lam*l})
	}
	return out
}

// AggStructuralCPU recovers d and F from residuals that carry them; a fixed
// latency fitted under 0 is held at 0 and d refitted through the origin; a
// load that does not spread fits no d and says so.
func TestAggCPU_FitsTheLoadTerm(t *testing.T) {
	rates := make([]float64, 0, 60)
	for i := range 60 {
		rates = append(rates, 0.4+0.02*float64(i))
	}
	base := AggStructural{Mode: AggStructuralCPU, CU: 2.7e-5, CC: 3e-6}

	a := base
	a.fitCPU(cpuSteps(0.08, rates))
	if math.Abs(a.D/cpuTrueD-1) > 1e-6 || math.Abs(a.F0-0.08) > 1e-9 || a.DOrigin || a.DUnidentified != "" {
		t.Errorf("got d %.4g F %.4g origin %v %q, want d 1.2e-6 F 0.08", a.D, a.F0, a.DOrigin, a.DUnidentified)
	}
	st := cpuSteps(0.08, []float64{1.5})[0]
	if lv, ok := a.Level(st); !ok || math.Abs(lv-st.RouterMean) > 1e-9 {
		t.Errorf("level %.6f at a rate past the fit's, want the truth %.6f", lv, st.RouterMean)
	}

	a = base
	a.fitCPU(cpuSteps(-0.05, rates))
	if !a.DOrigin || a.F0 != 0 || !(a.D > 0) {
		t.Errorf("an F under 0: got F %.4g d %.4g origin %v, want F 0, d above 0 through the origin", a.F0, a.D, a.DOrigin)
	}

	flat := make([]float64, 30)
	for i := range flat {
		flat[i] = 0.9
	}
	a = base
	a.fitCPU(cpuStepsAt(0.08, cpuTrueD, flat, false))
	if a.D != 0 || !strings.Contains(a.DUnidentified, "did not spread") {
		t.Errorf("a flat load: got d %.4g %q, want 0 and the reason", a.D, a.DUnidentified)
	}
	// Negative control: on mode, the same residuals put the load into F.
	on := AggStructural{Mode: AggStructuralOn, CU: 2.7e-5, CC: 3e-6}
	on.fitFixed(cpuSteps(0.08, rates))
	if lv, _ := on.Level(st); lv >= 0.97*st.RouterMean {
		t.Errorf("negative control: AS's fixed F reads the high-load step at %.3f of the truth, want short", lv/st.RouterMean)
	}
}

// The modes parse, and the three that price their own spread say so.
func TestAggStructuralModes_TailAndCPU(t *testing.T) {
	for s, own := range map[string]bool{"on": false, "load": false, "spread": true, "tail": true, "cpu": true} {
		m, err := ParseAggStructuralMode(s)
		if err != nil || string(m) != s || m.OwnSpread() != own {
			t.Errorf("%s: mode %q err %v own %v, want own %v", s, m, err, m.OwnSpread(), own)
		}
	}
	if _, err := ParseAggStructuralMode("tails"); err == nil {
		t.Error("an unknown mode parsed")
	}
}
