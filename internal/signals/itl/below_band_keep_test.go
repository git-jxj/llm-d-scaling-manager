package itl

import (
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// keepRow is a decode row of variant "dec" on pod at fill k with mean ITL
// itlSec, 100 generated tokens a second and 1000/200 lengths.
func keepRow(pod string, k, itlSec float64) domain.ReplicaMetrics {
	return domain.ReplicaMetrics{PodName: pod, VariantName: "dec", Ready: true,
		KvUsageInstant: k, KvUsageInstantKnown: true, AvgITL: itlSec, AvgITLKnown: true, GenerationTokenRate: 100, GenerationTokenRateKnown: true,
		AvgInputTokens: 1000, AvgOutputTokens: 200}
}

// The keeper, from its zero value, admits a reading below the band only off
// a ramp: the pod read for the steady gate's time at a fill that held still
// and a shape that did not move. A fill at or above the bottom, a fill of 0,
// an ITL not read and a pod's first readings are not kept; each kept
// reading carries the sequences its replica ran (RowSequences). A move of
// the KV a request holds past shape.DefaultChangeTolerance puts the pod
// back on a ramp.
func TestBelowBandKeeper_KeepsOnlyReadingsOffARampBelowTheBottom(t *testing.T) {
	var b BelowBandKeeper
	s := Steadiness{For: time.Minute, MaxKDrift: 0.05}
	t0 := time.Unix(0, 0)
	if b.Evidence("dec") != nil {
		t.Fatal("zero value: no evidence")
	}
	for i := range 8 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		ramp := b.Note(keepRow("p0", 0.04, 0.010), 0.04, 0, at, s, 0.15)
		if want := i < 4; ramp != want {
			t.Errorf("cycle %d: ramp %v, want %v (the gate's minute)", i, ramp, want)
		}
		b.Note(keepRow("p1", 0.20, 0.020), 0.20, 0, at, s, 0.15)
		b.Note(keepRow("p2", 0, 0.010), 0, 0, at, s, 0.15)
		unread := keepRow("p3", 0.04, 0.010)
		unread.AvgITLKnown = false
		b.Note(unread, 0.04, 0, at, s, 0.15)
	}
	readings, seqs := b.Evidence("dec").BelowBand()
	if len(readings) != 4 {
		t.Fatalf("kept %d readings, want p0's 4 off a ramp", len(readings))
	}
	for i, o := range readings {
		if o.K != 0.04 || o.ITLSec != 0.010 || seqs[i] != 1 {
			t.Errorf("reading %d: %+v with %g sequences, want p0's at 1 sequence (100 tok/s x 10 ms)", i, o, seqs[i])
		}
	}

	moved := keepRow("p0", 0.04, 0.010)
	moved.AvgInputTokens = 2000
	if !b.Note(moved, 0.04, 0, t0.Add(8*15*time.Second), s, 0.15) {
		t.Error("a moved shape: on a ramp")
	}
	if readings, _ := b.Evidence("dec").BelowBand(); len(readings) != 4 {
		t.Errorf("a ramp keeps nothing: %d readings", len(readings))
	}
}
