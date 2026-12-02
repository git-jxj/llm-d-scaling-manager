package whatif

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// structF0 is the fixed latency aggStructuralSteps' router means carry.
const structF0 = 0.03

// aggStructuralSteps is n synthetic aggregated steps of pods each. Every pod
// spends shift(step) + cu u + cc c (+ cl lambda L L) outside its queue, and
// the router's mean is structF0 + f1 lambda_pod + hop + queue + the pods' token
// term. shift moves with the step's mean prompt and load, as an hour does:
// only the within-step spread identifies the costs.
func aggStructuralSteps(n, pods int, cu, cc, cl, f1 float64, spread bool) []MixtureStep {
	rng := rand.New(rand.NewPCG(7, 11))
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	steps := make([]MixtureStep, 0, n)
	for s := range n {
		level := 40e3 + 30e3*float64(s%7)/6
		lamPod := 0.6 + 0.6*float64(s%5)/4
		hop := 0.1 + 2e-6*level
		q := 0.004 * float64(s%3)
		shift := 0.05 + 1.5e-6*level + 0.08*lamPod
		st := MixtureStep{At: t0.Add(time.Duration(s) * 5 * time.Minute), Aggregated: true, RouterProcessingMean: hop}
		var tok, w float64
		for range pods {
			prompt, comp, lam := level, 2000.0, lamPod
			if spread {
				prompt = level * (0.3 + 1.4*rng.Float64())
				comp = 500 + 3000*rng.Float64()
				lam = lamPod * (0.7 + 0.6*rng.Float64())
			}
			y := cu*comp + cc*(prompt-comp) + cl*aggLoadScale*lam*prompt*prompt
			st.Ranks = append(st.Ranks, MixtureRank{Rate: lam, QueueTime: q, TTFT: q + shift + y, Computed: comp, Prompt: prompt})
			st.Rate += lam
			tok += lam * y
			w += lam
		}
		st.RouterMean = structF0 + f1*st.Rate/float64(pods) + hop + q + tok/w
		steps = append(steps, st)
	}
	return steps
}

func structNear(t *testing.T, name string, got, want, rel float64) {
	t.Helper()
	if math.Abs(got-want) > rel*math.Abs(want) {
		t.Errorf("%s = %.6g, want %.6g within %g", name, got, want, rel)
	}
}

func TestFitAggStructural_CostsFromWithinStepSpreadOnly(t *testing.T) {
	steps := aggStructuralSteps(200, 30, 2.5e-5, 3e-6, 0, 0, true)
	a, err := FitAggStructural(steps, AggStructuralOn)
	if err != nil {
		t.Fatal(err)
	}
	if a.Unidentified != "" {
		t.Fatalf("unidentified: %s", a.Unidentified)
	}
	structNear(t, "cu", a.CU, 2.5e-5, 0.01)
	structNear(t, "cc", a.CC, 3e-6, 0.01)
	structNear(t, "F0", a.F0, structF0, 0.01)
	if a.Steps != 200 || a.Rows != 6000 {
		t.Errorf("steps %d rows %d, want 200 and 6000", a.Steps, a.Rows)
	}
	// The level at a step is F + hop + queue + the token term: the router's
	// own mean on these steps.
	for _, st := range steps[:5] {
		lv, ok := a.Level(st)
		if !ok {
			t.Fatal("no level")
		}
		structNear(t, "level", lv, st.RouterMean, 1e-6)
	}
}

func TestFitAggStructural_LoadModeRecoversTheLoadTerms(t *testing.T) {
	steps := aggStructuralSteps(200, 30, 3e-5, 2e-6, 8e-6, 0.05, true)
	a, err := FitAggStructural(steps, AggStructuralLoad)
	if err != nil || a.Unidentified != "" {
		t.Fatalf("err %v unidentified %q", err, a.Unidentified)
	}
	structNear(t, "cu", a.CU, 3e-5, 0.02)
	structNear(t, "cc", a.CC, 2e-6, 0.02)
	structNear(t, "cl", a.CL, 8e-6, 0.02)
	structNear(t, "F1", a.F1, 0.05, 0.02)
	structNear(t, "F0", a.F0, structF0, 0.02)
	// "on" reads the same steps without the load terms: F1 stays 0.
	on, _ := FitAggStructural(steps, AggStructuralOn)
	if on.F1 != 0 || on.CL != 0 {
		t.Errorf("on fitted F1 %g CL %g, want 0", on.F1, on.CL)
	}
}

func TestFitAggStructural_AbstainsWithoutWithinStepSpread(t *testing.T) {
	steps := aggStructuralSteps(60, 10, 2.5e-5, 3e-6, 0, 0, false)
	a, err := FitAggStructural(steps, AggStructuralOn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.Unidentified, "n_eff") {
		t.Errorf("identical pods: unidentified %q, want an n_eff reason", a.Unidentified)
	}
	few := aggStructuralSteps(60, minAggStructuralPods-1, 2.5e-5, 3e-6, 0, 0, true)
	if a, _ := FitAggStructural(few, AggStructuralOn); !strings.Contains(a.Unidentified, "serving pods") {
		t.Errorf("too few pods: unidentified %q", a.Unidentified)
	}
	if _, err := FitAggStructural(steps, AggStructuralOff); err == nil {
		t.Error("off fitted")
	}
}

func TestParseAggStructuralMode(t *testing.T) {
	for in, want := range map[string]AggStructuralMode{"": AggStructuralOff, "off": AggStructuralOff, "on": AggStructuralOn,
		"load": AggStructuralLoad, "spread": AggStructuralSpread} {
		if got, err := ParseAggStructuralMode(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseAggStructuralMode("yes"); err == nil {
		t.Error("yes parsed")
	}
}

func TestRankMixtureSwitches_AggStructuralOnlyWithAgg(t *testing.T) {
	sw := RankMixtureSwitches{AggStructural: AggStructuralOn}
	if o := sw.Options(0); o.AggStructural != AggStructuralOff {
		t.Errorf("v2 options carry the structural level %q", o.AggStructural)
	}
	sw.Agg = true
	if o := sw.Options(0); o.AggStructural != AggStructuralOn {
		t.Errorf("v2agg options lost the structural level: %q", o.AggStructural)
	}
	if o := (RankMixtureSwitches{Agg: true}).Options(0); o.AggStructural != AggStructuralOff {
		t.Errorf("default is %q, want off", o.AggStructural)
	}
}

// A pod's reading counts once a cycle its step pools, as switch F counts it:
// the same steps read as single cycles fall under the n_eff gate.
func TestFitAggStructural_NEffCountsTheCyclesAStepPools(t *testing.T) {
	steps := aggStructuralSteps(60, 10, 2.5e-5, 3e-6, 0, 0, true)
	one, _ := FitAggStructural(steps, AggStructuralOn)
	if !strings.Contains(one.Unidentified, "n_eff") {
		t.Fatalf("one cycle a step: unidentified %q, want an n_eff reason", one.Unidentified)
	}
	for i := range steps {
		steps[i].Cycles = 20
	}
	twenty, _ := FitAggStructural(steps, AggStructuralOn)
	if twenty.Unidentified != "" {
		t.Fatalf("20 cycles a step: unidentified %q", twenty.Unidentified)
	}
	structNear(t, "n_eff ratio", twenty.NEff[0]/one.NEff[0], 20, 1e-9)
	structNear(t, "cu", twenty.CU, one.CU, 1e-12)
}
