package whatifapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var playT0 = time.Date(2026, 11, 17, 18, 40, 0, 0, time.UTC)

// playTimes is n cycles every 15 s from playT0.
func playTimes(n int) []time.Time {
	out := make([]time.Time, n)
	for i := range out {
		out[i] = playT0.Add(time.Duration(i) * 15 * time.Second)
	}
	return out
}

func TestCursorArithmetic(t *testing.T) {
	first, last := playT0, playT0.Add(24*time.Hour)
	wall := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := cursor{first: first, last: last}.seek(wall, first.Add(6*time.Hour))
	assert.Equal(t, first.Add(6*time.Hour), c.at(wall.Add(time.Hour)), "a paused cursor stays")
	c = c.setSpeed(wall, 60)
	assert.Equal(t, first.Add(7*time.Hour), c.at(wall.Add(time.Minute)), "60x: a wall minute is a recorded hour")
	c = c.setSpeed(wall.Add(time.Minute), 10)
	assert.Equal(t, first.Add(7*time.Hour+10*time.Minute), c.at(wall.Add(2*time.Minute)), "10x from where 60x left it")
	assert.Equal(t, last, c.at(wall.Add(100*time.Hour)), "the cursor stops at the last cycle")
	assert.Equal(t, first, c.seek(wall, first.Add(-time.Hour)).at(wall), "a seek before the first cycle is the first")
	assert.Equal(t, first.Add(7*time.Hour), c.at(wall.Add(-time.Hour)), "a clock before the anchor does not run back")

	times := playTimes(5761)
	assert.Equal(t, 1, cycleAt(times, playT0.Add(-time.Second)))
	assert.Equal(t, 1, cycleAt(times, playT0))
	assert.Equal(t, 1, cycleAt(times, playT0.Add(14*time.Second)))
	assert.Equal(t, 2, cycleAt(times, playT0.Add(15*time.Second)))
	assert.Equal(t, 5761, cycleAt(times, playT0.Add(48*time.Hour)))

	assert.Equal(t, 121, snapshotStep(5761, 48))
	assert.Equal(t, 1, snapshotStep(3, 48))
	cs := snapshotCycles(5761, 121)
	assert.Len(t, cs, 48)
	assert.Equal(t, []int{121, 242}, cs[:2])
	assert.Equal(t, 5761, cs[len(cs)-1])
	assert.Equal(t, 0, snapshotOf(120, 121, 5761), "no snapshot below the first")
	assert.Equal(t, 121, snapshotOf(121, 121, 5761))
	assert.Equal(t, 121, snapshotOf(241, 121, 5761))
	assert.Equal(t, 5687, snapshotOf(5760, 121, 5761))
	assert.Equal(t, 5761, snapshotOf(5761, 121, 5761))
}

// fakePlayback is a playback of n cycles with snapshots every step on a
// fake clock: every snapshot is resolved, as "id-<cycle>", and held unless
// dropped.
type fakePlayback struct {
	mu      sync.Mutex
	wall    time.Time
	dropped map[string]bool
	opened  []int
}

func (f *fakePlayback) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wall
}

func (f *fakePlayback) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wall = f.wall.Add(d)
}

func newFakePlayback(t *testing.T, n, snapshots int, window time.Duration) (*Server, *fakePlayback) {
	t.Helper()
	f := &fakePlayback{wall: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), dropped: map[string]bool{}}
	s := New(Config{Resolver: &stubResolver{}})
	s.playback = s.newPlayback(&PlaybackConfig{Source: "day.jsonl.gz", Snapshots: snapshots, Window: window, Now: f.now})
	times := playTimes(n)
	s.playback.snapshots = func(context.Context, *playback) (InputsResponse, map[int]string, error) {
		ids := map[int]string{}
		for _, c := range snapshotCycles(n, snapshotStep(n, snapshots)) {
			ids[c] = fmt.Sprintf("id-%d", c)
		}
		return InputsResponse{InputsID: fmt.Sprintf("id-%d", n), Source: SourceInfo{TotalCycles: n, FirstAt: times[0], LastAt: times[n-1]}}, ids, nil
	}
	s.playback.held = func(id string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.dropped[id]
	}
	s.playback.seriesOf = func(string) []SeriesSample {
		out := make([]SeriesSample, n)
		for i := range out {
			out[i].At = times[i]
		}
		return out
	}
	s.playback.open = func(_ context.Context, req InputsRequest) ([]byte, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.opened = append(f.opened, req.Source.Cycle)
		delete(f.dropped, fmt.Sprintf("id-%d", req.Source.Cycle))
		return json.Marshal(InputsResponse{InputsID: fmt.Sprintf("id-%d", req.Source.Cycle)})
	}
	require.True(t, s.playback.warm(context.Background()))
	return s, f
}

// replayState is GET /v1/replay, or POST with body.
func replayState(t *testing.T, h http.Handler, body any) (int, PlaybackState, string) {
	t.Helper()
	var code int
	var raw []byte
	if body == nil {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/replay", nil))
		code, raw = rec.Code, rec.Body.Bytes()
	} else {
		code, raw = post(t, h, "/v1/replay", body)
	}
	var st PlaybackState
	if code == http.StatusOK {
		require.NoError(t, json.Unmarshal(raw, &st))
	}
	return code, st, string(raw)
}

func TestPlaybackSeekAndPause(t *testing.T) {
	// A day of 15 s cycles in 48 snapshots, every 121 cycles (30 min 15 s).
	s, f := newFakePlayback(t, 5761, 48, 6*time.Hour)
	h := s.Handler()

	code, st, raw := replayState(t, h, nil)
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, PlaybackReady, st.Status)
	assert.Equal(t, 1441, st.Cycle, "it starts paused at the window: 6 h of 15 s cycles past cycle 1")
	assert.Equal(t, playT0.Add(6*time.Hour), st.At)
	assert.True(t, st.Paused)
	assert.Equal(t, 121, st.Step)
	assert.Len(t, st.Snapshots, 48)
	assert.Equal(t, 1331, st.FiguresCycle, "the snapshot at or before the cursor")
	require.NotNil(t, st.Inputs)
	assert.Equal(t, 1331, st.Inputs.Source.Cycle)
	require.NotNil(t, st.Inputs.SelfCheck)
	assert.False(t, *st.Inputs.SelfCheck, "a snapshot is never self-checked")
	assert.Nil(t, st.FitInputs, "the window's earlier edge is before the first snapshot")

	f.advance(time.Hour)
	_, st, _ = replayState(t, h, nil)
	assert.Equal(t, 1441, st.Cycle, "paused, the wall clock does not move it")

	_, st, raw = replayState(t, h, PlaybackRequest{Speed: f64(60)})
	assert.False(t, st.Paused, raw)
	f.advance(30 * time.Second)
	_, st, _ = replayState(t, h, nil)
	assert.Equal(t, 1441+120, st.Cycle, "60x: 30 wall seconds are 30 recorded minutes, 120 cycles")
	assert.Equal(t, 1452, st.FiguresCycle)

	_, st, _ = replayState(t, h, PlaybackRequest{Speed: f64(0)})
	f.advance(time.Hour)
	_, st, _ = replayState(t, h, nil)
	assert.Equal(t, 1561, st.Cycle, "paused again")
	assert.True(t, st.Paused)

	_, st, raw = replayState(t, h, PlaybackRequest{SeekCycle: 4000})
	assert.Equal(t, 4000, st.Cycle, raw)
	assert.Equal(t, 3993, st.FiguresCycle)
	require.NotNil(t, st.FitInputs, "6 h back from cycle 3993 is a snapshot")
	assert.Equal(t, 2541, st.FitInputs.Source.Cycle, "the snapshot at or before 6 h before the figures")

	_, st, raw = replayState(t, h, PlaybackRequest{SeekAt: playT0.Add(time.Hour).Format(time.RFC3339)})
	assert.Equal(t, 241, st.Cycle, raw)
	assert.Equal(t, 121, st.FiguresCycle)

	_, st, _ = replayState(t, h, PlaybackRequest{SeekCycle: 99999, Speed: f64(10)})
	assert.Equal(t, 5761, st.Cycle, "a seek past the end is the last cycle")
	assert.Equal(t, 5761, st.FiguresCycle)
	assert.True(t, st.Paused, "at the last cycle the cursor is paused whatever its speed")

	for _, bad := range []PlaybackRequest{{Speed: f64(-1)}, {Speed: f64(MaxPlaybackSpeed + 1)}, {SeekCycle: -3}, {SeekAt: "noon"}} {
		code, _, raw := replayState(t, h, bad)
		assert.Equal(t, http.StatusBadRequest, code, "%+v: %s", bad, raw)
	}
}

func TestPlaybackResolvesADroppedSnapshotAgain(t *testing.T) {
	s, f := newFakePlayback(t, 5761, 48, 6*time.Hour)
	_, ok := s.playback.next()
	assert.False(t, ok, "every snapshot held: nothing to resolve")
	f.mu.Lock()
	f.dropped["id-1331"] = true
	f.mu.Unlock()
	_, st, _ := replayState(t, s.Handler(), nil)
	assert.Equal(t, 1210, st.FiguresCycle, "the newest snapshot still held stands")
	c, ok := s.playback.next()
	require.True(t, ok)
	assert.Equal(t, 1331, c)
	s.playback.resolve(context.Background(), c)
	assert.Equal(t, []int{1331}, f.opened)
	_, st, _ = replayState(t, s.Handler(), nil)
	assert.Equal(t, 1331, st.FiguresCycle)
}

func TestPlaybackIsAbsentOutOfReplayMode(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{}}).Handler()
	code, _, raw := replayState(t, h, nil)
	assert.Equal(t, http.StatusNotFound, code)
	assert.True(t, strings.Contains(raw, "--replay"), raw)
}

func TestPlaybackWarmsUntilTheRecordingIsRead(t *testing.T) {
	f := &fakePlayback{wall: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := New(Config{Resolver: &stubResolver{}, Playback: &PlaybackConfig{Source: "day.jsonl.gz", Now: f.now}})
	release := make(chan struct{})
	s.playback.snapshots = func(ctx context.Context, _ *playback) (InputsResponse, map[int]string, error) {
		<-release
		return InputsResponse{}, nil, errors.New("the recording broke")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { s.RunPlayback(ctx); close(done) }()
	f.advance(90 * time.Second)
	_, st, _ := replayState(t, s.Handler(), nil)
	assert.Equal(t, PlaybackWarming, st.Status)
	assert.InDelta(t, 90, st.WarmingSeconds, 0.001)
	code, _, _ := replayState(t, s.Handler(), PlaybackRequest{Speed: f64(10)})
	assert.Equal(t, http.StatusBadRequest, code, "the cursor does not move while warming")
	close(release)
	<-done
	_, st, _ = replayState(t, s.Handler(), nil)
	assert.Equal(t, PlaybackFailed, st.Status)
	assert.Contains(t, st.Detail, "the recording broke")
}
