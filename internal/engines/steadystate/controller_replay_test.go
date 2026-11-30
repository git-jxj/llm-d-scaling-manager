package steadystate

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// crQueued is a crafted cycle of the closed-loop harness's variant: n Ready
// replicas at fill k, each with queue requests waiting.
func crQueued(n int, k float64, queue int) domain.AnalyzerInput {
	since := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	rows := make([]domain.ReplicaMetrics, n)
	for i := range rows {
		rows[i] = clRow(fmt.Sprintf("%s-%03d", clVariant, i), k, clB*(1+k), queue, 2, since)
	}
	policy := clPolicy()
	return domain.AnalyzerInput{ModelID: clModel, Namespace: clNS, ReplicaMetrics: rows, Config: &policy,
		VariantStates: []domain.VariantReplicaState{{VariantName: clVariant, Role: domain.RoleBoth, CurrentReplicas: n,
			DesiredReplicas: n, GPUsPerReplica: 1, AcceleratorName: "NVIDIA-H100-80GB-HBM3"}},
		VariantMetadata: []domain.VariantMetadata{{VariantName: clVariant, Role: domain.RoleBoth, Cost: 1, ModelID: clModel,
			Namespace: clNS, AcceleratorName: "NVIDIA-H100-80GB-HBM3", GPUsPerReplica: 1}}}
}

// crRun replays cycles of in on a controller as shipped, its config first
// changed by set where given, and returns each cycle, with its decode X/Y
// as a trace.
func crRun(t *testing.T, set func(*config.Config), cycles int, in func(c int) domain.AnalyzerInput) (string, []ControllerReplayCycle) {
	t.Helper()
	start := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	if set != nil {
		set(r.e.Config)
	}
	out := make([]ControllerReplayCycle, 0, cycles)
	var trace strings.Builder
	for c := range cycles {
		got, err := r.Step(context.Background(), start.Add(time.Duration(c)*clCycle), in(c))
		if err != nil {
			t.Fatalf("cycle %d: %v", c, err)
		}
		out = append(out, got)
		d := got.Roles[domain.RoleDecode]
		fmt.Fprintf(&trace, "%d/%d ", d.Suggested, d.Provided)
	}
	return trace.String(), out
}

// The driver decides: a queued fleet past its threshold is ordered up, and
// both X and Y are read on every decided cycle.
func TestControllerReplay_AQueuedFleetIsOrderedUp(t *testing.T) {
	trace, cycles := crRun(t, nil, 30, func(int) domain.AnalyzerInput { return crQueued(4, 0.79, 20) })
	t.Logf("X/Y: %s", trace)
	last := cycles[len(cycles)-1]
	if !last.Decided {
		t.Fatal("the last cycle was not decided")
	}
	if d := last.Roles[domain.RoleDecode]; d.Provided <= 4 || d.Suggested < d.Provided {
		t.Fatalf("a fleet queued past its threshold: X %d, Y %d, want Y above the 4 running and X at least Y", d.Suggested, d.Provided)
	}
}

// crDescent is 8 running replicas descending: three cycles at fill 0.25,
// which order 4, then two at 0.30, which order 5 from a cold start.
func crDescent(c int) domain.AnalyzerInput {
	if c < 3 {
		return crQueued(8, 0.25, 0)
	}
	return crQueued(8, 0.30, 0)
}

// The sticky scale-down hold runs, and a constructor default flipped changes
// what the driver orders: with the hold on (LLMSM_STICKY_SCALE_DOWN, on as
// shipped) the descent's 4 is held through the 0.30 cycles; off, they order
// 5, as a cold start at 0.30 does.
func TestControllerReplay_AFlippedDefaultChangesXAndY(t *testing.T) {
	shipped, _ := crRun(t, nil, 5, crDescent)
	cold, _ := crRun(t, nil, 1, func(int) domain.AnalyzerInput { return crQueued(8, 0.30, 0) })
	flipped, _ := crRun(t, func(c *config.Config) { config.SetStickyScaleDownForTest(c, false) }, 5, crDescent)
	t.Logf("shipped:  %s", shipped)
	t.Logf("hold off: %s", flipped)
	t.Logf("cold at 0.30: %s", cold)
	if want := "4/4 4/4 4/4 4/4 4/4 "; shipped != want {
		t.Fatalf("shipped %q, want the descent held at 4: %q", shipped, want)
	}
	if want := "4/4 4/4 4/4 5/5 5/5 "; flipped != want {
		t.Fatalf("hold off %q, want %q", flipped, want)
	}
	again, _ := crRun(t, nil, 5, crDescent)
	if again != shipped {
		t.Fatalf("two replays of the same cycles differ:\n%s\n%s", shipped, again)
	}
}

// noITL is a crafted cycle whose rows read no ITL: the line learns nothing.
func noITL(int) domain.AnalyzerInput {
	in := crQueued(4, 0.5, 0)
	for i := range in.ReplicaMetrics {
		in.ReplicaMetrics[i].AvgITL, in.ReplicaMetrics[i].AvgITLKnown = 0, false
	}
	return in
}

// A replay with no seed marks its cycles a warm-up while the ITL line has
// learned nothing, and not once it has; one restored before its first cycle
// marks none.
func TestControllerReplay_WarmUpWithoutASeedOnly(t *testing.T) {
	_, cold := crRun(t, nil, 3, noITL)
	if !cold[2].WarmUp {
		t.Fatal("an unseeded replay whose line learned nothing is not marked warm-up")
	}
	_, read := crRun(t, nil, 3, func(int) domain.AnalyzerInput { return crQueued(4, 0.5, 0) })
	if read[2].WarmUp {
		t.Fatal("an unseeded replay whose line holds readings is still marked warm-up")
	}
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	r.Restore(saturation.LearnedState{})
	got, err := r.Step(context.Background(), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), noITL(0))
	if err != nil {
		t.Fatal(err)
	}
	if got.WarmUp {
		t.Fatal("a seeded replay marked its first cycle warm-up")
	}
}

// An unknown package or switch is refused, not ignored.
func TestControllerReplay_RefusesAnUnknownSwitch(t *testing.T) {
	for _, sw := range []map[string]map[string]bool{
		{"nosuch": {"x": true}},
		{ReplayPackageSaturation: {"no-such-switch": true}},
	} {
		if _, err := NewControllerReplay(ControllerReplayOptions{Switches: sw}); err == nil {
			t.Errorf("%v: no error", sw)
		}
	}
}

// The planner's recipe sets on the replayed controller: every package it
// names is one the driver knows, under the same name.
func TestControllerReplay_TakesThePlannersRecipe(t *testing.T) {
	for _, p := range []string{learnreplay.PackageSaturation, learnreplay.PackageSLO, learnreplay.PackageCapacity, learnreplay.PackageSettle} {
		switch p {
		case ReplayPackageSaturation, ReplayPackageSLO, ReplayPackageCapacity, ReplayPackageSettle:
		default:
			t.Errorf("learnreplay package %q has no controller replay package", p)
		}
	}
	if _, err := NewControllerReplay(ControllerReplayOptions{Switches: learnreplay.PlannerSwitches()}); err != nil {
		t.Fatal(err)
	}
}
