package itl

import (
	"math"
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
		ramp := b.Note(keepRow("p0", 0.04, 0.010), 0.04, domain.ITLStep{}, at, s, 0.15)
		if want := i < 4; ramp != want {
			t.Errorf("cycle %d: ramp %v, want %v (the gate's minute)", i, ramp, want)
		}
		b.Note(keepRow("p1", 0.20, 0.020), 0.20, domain.ITLStep{}, at, s, 0.15)
		b.Note(keepRow("p2", 0, 0.010), 0, domain.ITLStep{}, at, s, 0.15)
		unread := keepRow("p3", 0.04, 0.010)
		unread.AvgITLKnown = false
		b.Note(unread, 0.04, domain.ITLStep{}, at, s, 0.15)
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
	if !b.Note(moved, 0.04, domain.ITLStep{}, t0.Add(8*15*time.Second), s, 0.15) {
		t.Error("a moved shape: on a ramp")
	}
	if readings, _ := b.Evidence("dec").BelowBand(); len(readings) != 4 {
		t.Errorf("a ramp keeps nothing: %d readings", len(readings))
	}
}

// ForgetPodsBefore drops only the pods last read before the cutoff: a pod
// read since stays, a forgotten pod read again starts on a ramp, and the
// readings below the band stay.
func TestBelowBandKeeper_ForgetsPodsLastReadBeforeTheCutoff(t *testing.T) {
	var b BelowBandKeeper
	s := Steadiness{For: time.Minute, MaxKDrift: 0.05}
	t0 := time.Unix(0, 0)
	for i := range 8 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		b.Note(keepRow("gone", 0.04, 0.010), 0.04, domain.ITLStep{}, at, s, 0.15)
		b.Note(keepRow("kept", 0.04, 0.010), 0.04, domain.ITLStep{}, at, s, 0.15)
	}
	later := t0.Add(time.Hour)
	b.Note(keepRow("kept", 0.04, 0.010), 0.04, domain.ITLStep{}, later, s, 0.15)
	b.ForgetPodsBefore(later.Add(-time.Minute))
	if _, ok := b.fills["gone"]; ok {
		t.Error("a pod last read an hour ago: forgotten")
	}
	if _, ok := b.fills["kept"]; !ok {
		t.Error("a pod read since the cutoff: kept")
	}
	if !b.OnRamp("gone", 0.04, RowShape(keepRow("gone", 0.04, 0.010)).KVreq, later.Add(15*time.Second), s) {
		t.Error("a forgotten pod read again: on a ramp")
	}
	if readings, _ := b.Evidence("dec").BelowBand(); len(readings) != 9 {
		t.Errorf("the readings below the band stay: %d, want both pods' 4 and the kept pod's last", len(readings))
	}
}

// The keeper keeps a speculating engine's reading per generated token, the
// unit of the line it floors: a step of 30 ms that accepted 2 drafts emits 3
// tokens, so the floor reads 10 ms, not the step's 30. Its sequences are
// unchanged (RowSequences already reads them per step). A counter over the
// drafts a step proposes is no count a step produced, and the reading is not
// kept, as the line withholds it. So is a row of an engine whose flags
// speculate with no counter read, or one that is not a number: its step time
// says nothing of its tokens. A row of an engine that does not speculate is
// kept as read (one token a step).
func TestBelowBandKeeper_KeepsTheITLPerToken(t *testing.T) {
	var b BelowBandKeeper
	s := Steadiness{For: time.Minute, MaxKDrift: 0.05}
	t0 := time.Unix(0, 0)
	spec := func(pod string, accepted float64) domain.ReplicaMetrics {
		rm := keepRow(pod, 0.04, 0.030)
		rm.SpecAcceptedPerStep, rm.SpecAcceptedPerStepKnown = accepted, true
		return rm
	}
	step := domain.ITLStep{Speculates: true, MaxAccepted: 3}
	for i := range 14 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		b.Note(spec("mtp", 2), 0.04, step, at, s, 0.15)
		b.Note(spec("over", 3.5), 0.04, step, at, s, 0.15)
		b.Note(keepRow("nocounter", 0.04, 0.030), 0.04, step, at, s, 0.15)
		b.Note(spec("nan", math.NaN()), 0.04, step, at, s, 0.15)
		b.Note(keepRow("plain", 0.04, 0.030), 0.04, domain.ITLStep{MaxAccepted: 3}, at, s, 0.15)
	}
	readings, seqs := b.Evidence("dec").BelowBand()
	if len(readings) != 20 {
		t.Fatalf("kept %d readings, want mtp's 10 and plain's 10 off a ramp (over's withheld)", len(readings))
	}
	var mtp, plain int
	for i, o := range readings {
		switch {
		case math.Abs(o.ITLSec-0.010) < 1e-12 && math.Abs(seqs[i]-1) < 1e-12:
			mtp++
		case o.ITLSec == 0.030 && math.Abs(seqs[i]-3) < 1e-12:
			plain++
		default:
			t.Errorf("reading %d: %+v with %g sequences, want 10 ms at 1 sequence (mtp) or 30 ms at 3 (plain)", i, o, seqs[i])
		}
	}
	if mtp != 10 || plain != 10 {
		t.Errorf("mtp %d, plain %d readings, want 10 each", mtp, plain)
	}
	if p, ok := b.Evidence("dec").BelowBandPoint(math.Inf(1)); !ok || p.ITLSec != 0.010 {
		t.Errorf("floor %+v (ok %v), want the per-token 10 ms", p, ok)
	}
}

// An engine whose ITL is per token already (SGLang, domain.ITLStep.PerToken)
// is read as it is, whatever counter its row carries: dividing it again
// would floor its line low by 1 + the drafts it accepted.
func TestBelowBandKeeper_APerTokenEngineIsNotDividedAgain(t *testing.T) {
	var b BelowBandKeeper
	s := Steadiness{For: time.Minute, MaxKDrift: 0.05}
	t0 := time.Unix(0, 0)
	rm := keepRow("sgl", 0.04, 0.012)
	rm.SpecAcceptedPerStep, rm.SpecAcceptedPerStepKnown = 2, true
	for i := range 14 {
		b.Note(rm, 0.04, domain.ITLStep{PerToken: true, MaxAccepted: 3}, t0.Add(time.Duration(i)*15*time.Second), s, 0.15)
	}
	if p, ok := b.Evidence("dec").BelowBandPoint(math.Inf(1)); !ok || p.ITLSec != 0.012 {
		t.Errorf("floor %+v (ok %v), want the row's own 12 ms", p, ok)
	}
}
