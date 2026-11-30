package saturation

import (
	"reflect"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// Issue llm-d-incubation/llm-d-scaling-manager#556: the day plan's lead reads a high quantile of the starts
// the estimate admitted (SwitchStartKeepsAdmittedStarts). Each test runs the
// switch on and off.

// leadInput is the AnalyzerInput naming confirmVariant as decode, so its key
// is confirmKey.
func leadInput() domain.AnalyzerInput {
	return domain.AnalyzerInput{Namespace: "ns", ModelID: "model", VariantStates: []domain.VariantReplicaState{
		{VariantName: confirmVariant, Role: domain.RoleDecode, AcceleratorName: "H100", GPUsPerReplica: 1}}}
}

// Ten Pods start in 60..150 s: the p90 is 141 s (linear between order
// statistics), above the 70 s first start and above the EWMA; off, nothing
// is kept and the read is nil.
func TestStartKeepsAdmitted_TheQuantileOfAdmittedStarts(t *testing.T) {
	run := func(on bool) (map[string]float64, bool, float64) {
		a := NewSaturationAnalyzer(capacity.NewStore())
		if err := a.SetSwitchesForReplay(map[string]bool{SwitchStartKeepsAdmittedStarts: on}); err != nil {
			t.Fatal(err)
		}
		rows := make([]domain.ReplicaMetrics, 0, 10)
		for i := range 10 {
			rows = append(rows, confirmReplica("d"+string(rune('a'+i)), 60+10*float64(i)))
		}
		a.noteReplicaStartFor(startNote{key: confirmKey, namespace: "ns", variant: confirmVariant}, rows, logr.Discard())
		q, ok := a.StartQuantileSecondsByRole(leadInput(), StartLeadQuantile)
		return q, ok, a.startSeconds[confirmKey]
	}
	q, ok, est := run(true)
	if !ok || !near(q[domain.RoleDecode], 141) {
		t.Fatalf("on: p90 = %v (on %v), want 141", q, ok)
	}
	if !(q[domain.RoleDecode] > est) {
		t.Fatalf("on: p90 %v not above the estimate %v", q[domain.RoleDecode], est)
	}
	q, ok, offEst := run(false)
	if ok || q != nil {
		t.Fatalf("off: read %v (on %v), want nil and false", q, ok)
	}
	if offEst != est {
		t.Fatalf("the estimate moved with the switch: on %v, off %v", est, offEst)
	}
}

// Off, a start admitted is not kept.
func TestStartKeepsAdmitted_OffKeepsNothing(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	a.noteReplicaStartFor(startNote{key: confirmKey, namespace: "ns", variant: confirmVariant},
		confirmRows(confirmReplica("d0", 70), confirmReplica("d1", 80)), logr.Discard())
	if len(a.startAdmitted) != 0 {
		t.Fatalf("off from the constructor, kept %v", a.startAdmitted)
	}
	if _, ok := a.StartQuantileSecondsByRole(leadInput(), StartLeadQuantile); ok {
		t.Fatal("off from the constructor, the read says on")
	}
}

// The controller runs the analyzer with the switch off. Off or on, the same
// starts, a confirmed change of the world among them, leave the same
// learned state and the same estimate: the kept starts reach nothing the
// controller sizes on or persists. Off, nothing is kept.
func TestStartKeepsAdmitted_TheControllerStateIsUnmoved(t *testing.T) {
	run := func(keep bool) *SaturationAnalyzer {
		a := confirmAnalyzer(t, true)
		if err := a.SetSwitchesForReplay(map[string]bool{SwitchStartKeepsAdmittedStarts: keep}); err != nil {
			t.Fatal(err)
		}
		confirmCycle(a, logr.Discard(), confirmReplica("d1", 72), confirmReplica("d2", 74))
		confirmCycle(a, logr.Discard(), confirmReplica("s1", 500), confirmReplica("s2", 520), confirmReplica("s3", 540))
		confirmCycle(a, logr.Discard(), confirmReplica("s4", 510))
		return a
	}
	off, on := run(false), run(true)
	if len(on.startAdmitted[confirmKey]) == 0 {
		t.Fatal("premise: on, no start was kept")
	}
	if len(off.startAdmitted) != 0 {
		t.Fatalf("off, kept %v", off.startAdmitted)
	}
	if !reflect.DeepEqual(off.ExportLearnedState(), on.ExportLearnedState()) {
		t.Fatalf("the learned state moved with the switch:\noff %+v\non  %+v", off.ExportLearnedState(), on.ExportLearnedState())
	}
	if off.startSeconds[confirmKey] != on.startSeconds[confirmKey] {
		t.Fatalf("the estimate moved with the switch: off %v, on %v", off.startSeconds[confirmKey], on.startSeconds[confirmKey])
	}
}

// Three distinct Pods over three times the estimate confirm a change of the
// world: what was kept is replaced by their starts, so the p90 describes
// the new world, not a mix of the two.
func TestStartKeepsAdmitted_AConfirmedChangeRestarts(t *testing.T) {
	a := confirmAnalyzer(t, true)
	if err := a.SetSwitchesForReplay(map[string]bool{SwitchStartKeepsAdmittedStarts: true}); err != nil {
		t.Fatal(err)
	}
	confirmCycle(a, logr.Discard(), confirmReplica("d1", 72), confirmReplica("d2", 74))
	if got := a.startAdmitted[confirmKey]; len(got) != 2 {
		t.Fatalf("before the change: kept %v, want d1 and d2", got)
	}
	confirmCycle(a, logr.Discard(), confirmReplica("s1", 500), confirmReplica("s2", 520), confirmReplica("s3", 540))
	got := a.startAdmitted[confirmKey]
	if len(got) != 3 || got[0] < 500 {
		t.Fatalf("after the confirmed change: kept %v, want the run's three starts", got)
	}
}

// The kept starts are bounded at keptStartsMax, 13 at alpha 0.3: past it
// the oldest goes, so a long recording or a live window keeps the starts
// the estimate still weighs and no more.
func TestStartKeepsAdmitted_KeepsTheLastKeptStartsMax(t *testing.T) {
	if keptStartsMax != 13 {
		t.Fatalf("keptStartsMax = %d, want 13 at alpha %v", keptStartsMax, startSecondsAlpha)
	}
	a := NewSaturationAnalyzer(capacity.NewStore())
	if err := a.SetSwitchesForReplay(map[string]bool{SwitchStartKeepsAdmittedStarts: true}); err != nil {
		t.Fatal(err)
	}
	n := keptStartsMax + 5
	rows := make([]domain.ReplicaMetrics, 0, n)
	for i := range n {
		rows = append(rows, confirmReplica("d"+string(rune('a'+i)), 60+float64(i)))
	}
	a.noteReplicaStartFor(startNote{key: confirmKey, namespace: "ns", variant: confirmVariant}, rows, logr.Discard())
	got := a.startAdmitted[confirmKey]
	if len(got) != keptStartsMax {
		t.Fatalf("kept %d starts, want %d: %v", len(got), keptStartsMax, got)
	}
	for i, s := range got {
		if want := 60 + float64(n-keptStartsMax+i); s != want {
			t.Fatalf("kept %v, want the last %d starts, from %v", got, keptStartsMax, 60+float64(n-keptStartsMax))
		}
	}
}

// The staleness sweep drops a stale key's kept starts with its estimate: a
// variant that comes back restarts both, and its p90 does not read the old
// world's starts. A live key keeps them.
func TestStartKeepsAdmitted_TheSweepDropsAStaleKey(t *testing.T) {
	a := confirmAnalyzer(t, true)
	if err := a.SetSwitchesForReplay(map[string]bool{SwitchStartKeepsAdmittedStarts: true}); err != nil {
		t.Fatal(err)
	}
	confirmCycle(a, logr.Discard(), confirmReplica("d1", 72), confirmReplica("d2", 74))
	a.mu.Lock()
	a.variantSeenAt[confirmKey] = a.now()
	a.mu.Unlock()
	a.evictStaleHistory()
	if got := a.startAdmitted[confirmKey]; len(got) != 2 {
		t.Fatalf("premise: a live key keeps its starts, kept %v", got)
	}
	at := a.now().Add(a.horizons.VariantTimeout + time.Minute)
	a.now = func() time.Time { return at }
	a.evictStaleHistory()
	if _, ok := a.startSeconds[confirmKey]; ok {
		t.Fatal("premise: the stale key's estimate was not swept")
	}
	if got, ok := a.startAdmitted[confirmKey]; ok {
		t.Fatalf("the sweep kept a stale key's starts: %v", got)
	}
}
