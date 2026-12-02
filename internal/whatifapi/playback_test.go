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
// fake clock: every snapshot is read, fitted as "id-<cycle>" in the order
// fitted lists, and held unless dropped.
type fakePlayback struct {
	mu      sync.Mutex
	wall    time.Time
	dropped map[string]bool
	opened  []int
	fitted  []int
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

// newFakePlayback is a fake playback warmed, with every snapshot fitted.
func newFakePlayback(t *testing.T, n, snapshots int, window time.Duration) (*Server, *fakePlayback) {
	t.Helper()
	s, f := newWarmedPlayback(t, n, snapshots, window)
	for s.playback.work(context.Background()) {
	}
	return s, f
}

// newWarmedPlayback is a fake playback whose recording is read, its
// snapshots still to fit (playback.work fits one).
func newWarmedPlayback(t *testing.T, n, snapshots int, window time.Duration) (*Server, *fakePlayback) {
	t.Helper()
	f := &fakePlayback{wall: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), dropped: map[string]bool{}}
	s := New(Config{Resolver: &stubResolver{}})
	s.playback = s.newPlayback(&PlaybackConfig{Source: "day.jsonl.gz", Snapshots: snapshots, Window: window, Now: f.now})
	times := playTimes(n)
	s.playback.snapshots = func(context.Context, *playback) (snapshotPass, error) {
		pass := snapshotPass{times: times, fits: map[int]snapshotFit{}}
		for _, c := range snapshotCycles(n, snapshotStep(n, snapshots)) {
			pass.fits[c] = func(context.Context) (string, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.fitted = append(f.fitted, c)
				f.wall = f.wall.Add(2 * time.Second)
				return fmt.Sprintf("id-%d", c), nil
			}
		}
		return pass, nil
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
	assert.Zero(t, st.WaitingCycle, "every snapshot is held")
	assert.Equal(t, 1452, st.NextCycle, "the next update is the next snapshot")
	require.NotNil(t, st.NextAt)
	assert.Equal(t, playT0.Add(1451*15*time.Second), *st.NextAt)
	require.Len(t, st.SnapshotStates, 48)
	assert.Equal(t, SnapshotHeld, st.SnapshotStates[0].Status)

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
	assert.Equal(t, 1331, st.WaitingCycle, "and the figures wait for the cursor's")
	assert.Equal(t, SnapshotDropped, st.SnapshotStates[10].Status, "cycle %d", st.SnapshotStates[10].Cycle)
	c, ok := s.playback.next()
	require.True(t, ok)
	assert.Equal(t, 1331, c)
	s.playback.resolve(context.Background(), c)
	assert.Equal(t, []int{1331}, f.opened)
	_, st, _ = replayState(t, s.Handler(), nil)
	assert.Equal(t, 1331, st.FiguresCycle)
}

func TestFitOrder(t *testing.T) {
	pending := []int{121, 242, 363, 484, 605, 726}
	assert.Equal(t, []int{363, 484, 605, 726, 242, 121}, fitOrder(pending, 363), "the cursor's, then ahead nearest first, then behind")
	assert.Equal(t, []int{121, 242, 363, 484, 605, 726}, fitOrder(pending, 0), "before the first snapshot, all are ahead")
	assert.Equal(t, []int{484, 605, 726, 242, 121}, fitOrder([]int{121, 242, 484, 605, 726}, 363), "the cursor's already fitted")
	assert.Equal(t, []int{121, 242, 363, 484, 605, 726}, pending, "the pending list is left as it was")
}

// The recording read, the cursor plays at once: the snapshots are fitted
// one at a time, the cursor's first, then the ones ahead of it; until the
// cursor's is held the figures wait for it, and each snapshot names its
// state.
func TestPlaybackFitsTheCursorsSnapshotFirst(t *testing.T) {
	s, f := newWarmedPlayback(t, 5761, 6, 6*time.Hour)
	h := s.Handler()
	_, st, raw := replayState(t, h, nil)
	require.Equal(t, PlaybackReady, st.Status, raw)
	assert.Equal(t, 1441, st.Cycle)
	assert.Zero(t, st.FiguresCycle, "no snapshot is fitted yet")
	assert.Equal(t, 961, st.WaitingCycle, "the figures wait for the cursor's snapshot")
	assert.Equal(t, 1922, st.NextCycle)
	require.Len(t, st.SnapshotStates, 6)
	for _, x := range st.SnapshotStates {
		assert.Equal(t, SnapshotQueued, x.Status, "cycle %d", x.Cycle)
	}
	code, st, raw := replayState(t, h, PlaybackRequest{SeekCycle: 4400, Speed: f64(10)})
	require.Equal(t, http.StatusOK, code, raw)
	assert.False(t, st.Paused, "the cursor plays before any snapshot is fitted")
	assert.Equal(t, 3844, st.WaitingCycle)

	require.True(t, s.playback.work(context.Background()))
	_, st, _ = replayState(t, h, nil)
	assert.Equal(t, []int{3844}, f.fitted, "the cursor's snapshot first")
	assert.Equal(t, 3844, st.FiguresCycle)
	assert.Zero(t, st.WaitingCycle)
	assert.Equal(t, SnapshotHeld, st.SnapshotStates[3].Status)
	assert.InDelta(t, 2, st.SnapshotStates[3].FitSeconds, 1e-9, "how long its fit took")
	assert.Equal(t, SnapshotQueued, st.SnapshotStates[4].Status)
	assert.Equal(t, 1, st.Resolved)

	for s.playback.work(context.Background()) {
	}
	assert.Equal(t, []int{3844, 4805, 5761, 2883, 1922, 961}, f.fitted, "then ahead of the cursor, then behind it")
	_, st, _ = replayState(t, h, nil)
	assert.Equal(t, 6, st.Resolved)
	assert.Empty(t, f.opened, "nothing was read again")
}

// A snapshot whose fit fails is named failed, with why, and not tried
// again; the figures stand at the newest held one.
func TestPlaybackNamesAFailedFit(t *testing.T) {
	s, _ := newWarmedPlayback(t, 5761, 6, 6*time.Hour)
	s.playback.fits[961] = func(context.Context) (string, error) { return "", errors.New("the fit broke") }
	for s.playback.work(context.Background()) {
	}
	_, st, _ := replayState(t, s.Handler(), PlaybackRequest{SeekCycle: 1500})
	assert.Equal(t, SnapshotFailed, st.SnapshotStates[0].Status)
	assert.Contains(t, st.SnapshotStates[0].Detail, "the fit broke")
	assert.Zero(t, st.FiguresCycle)
	_, ok := s.playback.next()
	assert.False(t, ok, "a failed snapshot is not read again")
}

func TestPlaybackIsAbsentOutOfReplayMode(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{}}).Handler()
	code, _, raw := replayState(t, h, nil)
	assert.Equal(t, http.StatusNotFound, code)
	assert.True(t, strings.Contains(raw, "--replay"), raw)
}

// GET /v1/sources says whether the server plays back, so the page asks the
// cursor only in replay mode: live mode, the default, never meets the 404.
func TestSourcesSayWhetherTheServerPlaysBack(t *testing.T) {
	var live, played SourcesResponse
	rec := get(New(Config{Resolver: &stubResolver{}}).Handler(), "/v1/sources", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &live))
	assert.False(t, live.Replay, "live mode")
	assert.NotContains(t, rec.Body.String(), `"replay"`, "live mode writes no replay key")

	s := New(Config{Resolver: &stubResolver{}, Playback: &PlaybackConfig{Source: "day.jsonl.gz"}})
	rec = get(s.Handler(), "/v1/sources", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &played))
	assert.True(t, played.Replay, "replay mode: %s", rec.Body.String())
}

func TestPlaybackWarmsUntilTheRecordingIsRead(t *testing.T) {
	f := &fakePlayback{wall: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := New(Config{Resolver: &stubResolver{}, Playback: &PlaybackConfig{Source: "day.jsonl.gz", Now: f.now}})
	release := make(chan struct{})
	s.playback.snapshots = func(ctx context.Context, _ *playback) (snapshotPass, error) {
		<-release
		return snapshotPass{}, errors.New("the recording broke")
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

// A cursor that plays for long at a high speed stops at the last cycle: the
// distance it moved overflows a Duration, which once wrapped it to the first.
func TestCursorAtALongPlayStopsAtTheLast(t *testing.T) {
	first := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := cursor{pos: first, anchor: first, speed: 600, first: first, last: first.Add(24 * time.Hour)}
	assert.Equal(t, first.Add(time.Hour), c.at(first.Add(6*time.Second)), "600x: 6 s is an hour")
	assert.Equal(t, c.last, c.at(first.Add(200*24*time.Hour)), "200 days at 600x is past the last cycle")
}
