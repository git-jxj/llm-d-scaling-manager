package whatifapi

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeReplayer replays n cycles of playTimes: cycle i orders X = i (shipped)
// or 2i (the planner's recipe) decode replicas, Y one fewer, the first warm
// cycles a warm-up. It counts each set's opens and the cycles stepped.
type fakeReplayer struct {
	mu      sync.Mutex
	n, warm int
	// failAt is a cycle whose analysis fails (0: none), and unboundedFrom
	// the first cycle replayed with no ScaledObject floor or ceiling (0:
	// none).
	failAt, unboundedFrom int
	opens                 map[string]int
	stepped               map[string]int
}

func (f *fakeReplayer) ReplayController(_ context.Context, _ InputsRequest, set string) (ControllerStepper, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens[set]++
	return &fakeStepper{f: f, set: set, times: playTimes(f.n)}, nil
}

type fakeStepper struct {
	f     *fakeReplayer
	set   string
	times []time.Time
	i     int
}

func (s *fakeStepper) Next(context.Context) (ReplayedCycle, bool, error) {
	if s.i >= len(s.times) {
		return ReplayedCycle{}, false, nil
	}
	s.i++
	s.f.mu.Lock()
	s.f.stepped[s.set]++
	s.f.mu.Unlock()
	if s.i == s.f.failAt {
		return ReplayedCycle{Cycle: s.i, At: s.times[s.i-1], Failed: "the analysis broke"}, true, nil
	}
	x := s.i
	if s.set == ControllerPlannerRecipe {
		x = 2 * s.i
	}
	return ReplayedCycle{Cycle: s.i, At: s.times[s.i-1], WarmUp: s.i <= s.f.warm, Unbounded: s.f.unboundedFrom > 0 && s.i >= s.f.unboundedFrom,
		Controller: SeriesController{DecodeSuggested: x, DecodeProvided: x - 1, SuggestedRead: true, ProvidedRead: true}}, true, nil
}

func (s *fakeStepper) Close() error { return nil }

// newReplayedPlayback is a warmed fake playback of n cycles whose cursor
// sits at cycle at (paused), with a fake controller replayer.
func newReplayedPlayback(t *testing.T, n int, at int) (*Server, *fakeReplayer) {
	t.Helper()
	s, _ := newWarmedPlayback(t, n, 4, time.Duration(at-1)*15*time.Second)
	r := &fakeReplayer{n: n, warm: 3, opens: map[string]int{}, stepped: map[string]int{}}
	s.playback.replayer = r
	return s, r
}

// The replay follows the cursor, one switch set after the other, and keeps
// each set's cycles apart: a seek back reads what it kept, a seek forward
// steps on from where it stopped, and neither opens the recording again.
func TestControllerReplay_FollowsTheCursorPerSwitchSet(t *testing.T) {
	s, r := newReplayedPlayback(t, 400, 101)
	p := s.playback
	for p.work(context.Background()) {
	}
	sh, _ := p.controllerCycles(&inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}, ControllerAsShipped)
	pl, st := p.controllerCycles(&inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}, ControllerPlannerRecipe)
	require.Len(t, sh, 101, "replayed to the cursor, no further")
	require.Len(t, pl, 101)
	assert.Equal(t, 101, sh[100].Controller.DecodeSuggested)
	assert.Equal(t, 202, pl[100].Controller.DecodeSuggested, "each switch set keeps its own cycles")
	assert.Equal(t, ControllerReplaying, st.Status)
	assert.Equal(t, 3, st.WarmUpCycles)

	require.NoError(t, p.move(PlaybackRequest{SeekCycle: 1}))
	for p.work(context.Background()) {
	}
	require.NoError(t, p.move(PlaybackRequest{SeekCycle: 400}))
	for p.work(context.Background()) {
	}
	sh, st = p.controllerCycles(&inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}, ControllerAsShipped)
	assert.Len(t, sh, 400)
	assert.Equal(t, ControllerDone, st.Status, "past the last cycle the replay is done")
	assert.Equal(t, map[string]int{ControllerAsShipped: 1, ControllerPlannerRecipe: 1}, r.opens, "one open per switch set")
	assert.Equal(t, map[string]int{ControllerAsShipped: 400, ControllerPlannerRecipe: 400}, r.stepped, "no cycle stepped twice")
}

// After a seek back the replay keeps every cycle it reached, but its state
// says how far it has replayed up to the cursor, not past it: the panel's
// note read "4400 cycles so far through 12:59" with the cursor at 22:49.
func TestControllerReplay_ASeekBackCountsToTheCursor(t *testing.T) {
	s, r := newReplayedPlayback(t, 400, 101)
	p := s.playback
	for p.work(context.Background()) {
	}
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
	require.NoError(t, p.move(PlaybackRequest{SeekCycle: 40}))
	for p.work(context.Background()) {
	}
	cycles, st := p.controllerCycles(e, ControllerAsShipped)
	assert.Len(t, cycles, 40, "the cycles up to the cursor")
	assert.Equal(t, 40, st.Cycles)
	require.NotNil(t, st.Through)
	assert.Equal(t, playTimes(400)[39], *st.Through, "through the cursor's cycle")
	assert.Equal(t, 3, st.WarmUpCycles)
	require.NotNil(t, st.WarmUpThrough)
	assert.Equal(t, playTimes(400)[2], *st.WarmUpThrough, "the warm-up ends at its last cycle")
	assert.Equal(t, map[string]int{ControllerAsShipped: 101, ControllerPlannerRecipe: 101}, r.stepped, "the cycles past the cursor are kept, not replayed again")
}

// A day plan asked for a switch set carries the replayed controller on the
// buckets it reached, medians as the recorded controller's, and its state;
// one of another source says it is unavailable, and one asked for none is
// unchanged.
func TestControllerReplay_OnTheDayPlanBuckets(t *testing.T) {
	s, _ := newReplayedPlayback(t, 400, 40)
	for s.playback.work(context.Background()) {
	}
	step := 5 * time.Minute
	plan := DayPlanResponse{Step: step.Seconds(), Buckets: []DayBucket{{Start: playT0}, {Start: playT0.Add(step)}, {Start: playT0.Add(2 * step)}}}
	body, err := marshal(plan)
	require.NoError(t, err)
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}

	same, err := s.withReplayedController(body, e, "")
	require.NoError(t, err)
	assert.Equal(t, string(body), string(same), "a plan asked for no switch set is unchanged")

	got := patchedPlan(t, s, body, e, ControllerPlannerRecipe)
	require.NotNil(t, got.ControllerReplay)
	assert.Equal(t, LabelControllerReplayed, got.ControllerReplay.Label)
	assert.Equal(t, "controller with the planner's recipe", got.ControllerReplay.SetLabel)
	assert.Equal(t, 40, got.ControllerReplay.Cycles)
	b0, b1, b2 := got.Buckets[0], got.Buckets[1], got.Buckets[2]
	require.NotNil(t, b0.ControllerReplayed)
	// Bucket 0 is cycles 1..20, bucket 1 cycles 21..40, X = 2i.
	assert.Equal(t, medianInt(evens(1, 20)), b0.ControllerReplayed.Needed.Decode)
	assert.True(t, b0.ControllerReplayedWarmUp, "bucket 0 holds the warm-up cycles")
	require.NotNil(t, b1.ControllerReplayed)
	assert.Equal(t, medianInt(evens(21, 40)), b1.ControllerReplayed.Needed.Decode)
	assert.Equal(t, medianInt(evens(21, 40))-1, b1.ControllerReplayed.Planned.Decode)
	assert.False(t, b1.ControllerReplayedWarmUp)
	assert.Nil(t, b2.ControllerReplayed, "bucket 2 is past the cycles the replay reached")
	shipped := patchedPlan(t, s, body, e, ControllerAsShipped)
	assert.NotEqual(t, shipped.Buckets[1].ControllerReplayed.Needed.Decode, b1.ControllerReplayed.Needed.Decode,
		"the switch set asked is the one drawn")

	other := patchedPlan(t, s, body, &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "other.jsonl.gz"}}}, ControllerAsShipped)
	assert.Equal(t, ControllerUnavailable, other.ControllerReplay.Status)
	assert.Nil(t, other.Buckets[0].ControllerReplayed)

	assert.Error(t, checkControllerSet("nosuch"))
	assert.NoError(t, checkControllerSet(ControllerAsShipped))
}

// patchedPlan is body with set's replayed controller, decoded.
func patchedPlan(t *testing.T, s *Server, body []byte, e *inputsEntry, set string) DayPlanResponse {
	t.Helper()
	b, err := s.withReplayedController(body, e, set)
	require.NoError(t, err)
	var out DayPlanResponse
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// evens is 2i for i from lo to hi.
func evens(lo, hi int) []int {
	var out []int
	for i := lo; i <= hi; i++ {
		out = append(out, 2*i)
	}
	return out
}

// The replayed controller and the snapshot fits take turns: a replay far
// behind the cursor does not hold the cursor's figures until it catches up.
func TestControllerReplay_TakesTurnsWithTheFits(t *testing.T) {
	s, f := newWarmedPlayback(t, 1000, 4, 999*15*time.Second)
	r := &fakeReplayer{n: 1000, opens: map[string]int{}, stepped: map[string]int{}}
	s.playback.replayer = r
	for range 2 {
		require.True(t, s.playback.work(context.Background()))
	}
	f.mu.Lock()
	fitted := len(f.fitted)
	f.mu.Unlock()
	assert.Equal(t, 1, fitted, "one of the first two pieces of work is a fit")
	r.mu.Lock()
	defer r.mu.Unlock()
	assert.Equal(t, controllerChunk, r.stepped[ControllerAsShipped], "and the other a chunk of the replay")
}

// A cycle whose analysis fails decides nothing, is logged once, and the
// replay goes on, as the controller goes on at its next cycle.
func TestControllerReplay_GoesOnPastAFailedCycle(t *testing.T) {
	s, r := newReplayedPlayback(t, 100, 100)
	r.failAt = 7
	var logs []string
	s.playback.cfg.Log = func(line string) { logs = append(logs, line) }
	for s.playback.work(context.Background()) {
	}
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
	sh, st := s.playback.controllerCycles(e, ControllerAsShipped)
	require.Len(t, sh, 100, "replayed past the failed cycle")
	assert.Equal(t, "the analysis broke", sh[6].Failed)
	assert.False(t, sh[6].Controller.SuggestedRead, "the failed cycle decided nothing")
	assert.True(t, sh[7].Controller.SuggestedRead)
	assert.NotEqual(t, ControllerFailed, st.Status)
	assert.Empty(t, st.Detail)
	var said []string
	for _, l := range logs {
		if strings.Contains(l, "decided nothing") {
			said = append(said, l)
		}
	}
	require.Len(t, said, 2, "logged once per switch set: %v", logs)
	assert.Contains(t, said[0], "decided nothing at cycle 7")
}

// A replay over cycles the recording carries no ScaledObject floor or
// ceiling for says so in its state, which the panel's note shows: the
// controller ran unbounded there. One with bounds says nothing.
func TestControllerReplay_SaysWhereItRanUnbounded(t *testing.T) {
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
	s, r := newReplayedPlayback(t, 100, 100)
	r.unboundedFrom = 61
	for s.playback.work(context.Background()) {
	}
	_, st := s.playback.controllerCycles(e, ControllerAsShipped)
	assert.Equal(t, ControllerDone, st.Status)
	assert.Equal(t, "it ran with no ScaledObject floor or ceiling at 40 of the 100 cycles replayed, "+
		"where the recording carries none (no HPA in the capture)", st.Detail)

	s, _ = newReplayedPlayback(t, 100, 100)
	for s.playback.work(context.Background()) {
	}
	_, st = s.playback.controllerCycles(e, ControllerAsShipped)
	assert.Empty(t, st.Detail, "bounded at every cycle")
}

// A bucket whose samples carry a controller with no figure in it (replayed
// cycles that decided nothing, a zero short alone) has no controller
// reading: nil, never an empty one the page would draw as a source.
func TestControllerOf_AnEmptyReadingIsNone(t *testing.T) {
	at := playT0
	assert.Nil(t, controllerOf([]SeriesSample{{At: at, Controller: &SeriesController{}}}), "a cycle that decided nothing")
	assert.Nil(t, controllerOf([]SeriesSample{{At: at, Controller: &SeriesController{DecodeShort: map[string]int{"quota": 0}}}}),
		"a zero short alone")
	got := controllerOf([]SeriesSample{{At: at, Controller: &SeriesController{}},
		{At: at.Add(15 * time.Second), Controller: &SeriesController{DecodeSuggested: 3, SuggestedRead: true}}})
	require.NotNil(t, got, "one decided cycle is a reading")
	require.NotNil(t, got.Needed)
	assert.Equal(t, 3, got.Needed.Decode)
	assert.Nil(t, got.Planned)
}

// A seek fits the cursor's snapshot before the replayed controller steps
// toward the cursor: the page's figures wait on that fit, and the
// controller's replay of a production day to the cursor takes minutes.
func TestControllerReplay_WaitsForTheCursorsSnapshot(t *testing.T) {
	s, f := newWarmedPlayback(t, 5761, 6, 6*time.Hour)
	r := &fakeReplayer{n: 5761, warm: 3, opens: map[string]int{}, stepped: map[string]int{}}
	s.playback.replayer = r
	require.NoError(t, s.playback.move(PlaybackRequest{SeekCycle: 4400}))
	require.True(t, s.playback.work(context.Background()))
	assert.Equal(t, []int{3844}, f.fitted, "the cursor's snapshot first")
	assert.Empty(t, r.stepped, "no controller cycle before it")
	require.True(t, s.playback.work(context.Background()))
	assert.Equal(t, []int{3844}, f.fitted, "then the controller, before the other snapshots")
	assert.NotEmpty(t, r.stepped)
}
