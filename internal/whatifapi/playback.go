package whatifapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"
)

// Replay mode plays one recording back as if it were live (serve --replay):
// a cursor walks its cycles at a speed, and the page reads, at the cursor's
// cycle t, the figures the planner would have shown then. Every figure at t
// is a plain inputs request at a cycle (SourceRequest.Cycle, never
// self-checked), so the state is the one a direct request at that cycle
// rebuilds. The cursor does not resolve each cycle it passes: it reads the
// figures at snapshots, Snapshots of them spread over the recording, which
// one replay reads as it passes them (SnapshotResolver, the self-check's
// own way of reading its folds), and which are kept in the inputs cache
// under the request the page sends for each, so that the page's request is
// a reopen, a lookup. A snapshot dropped from the cache is resolved again,
// on its own, when the cursor reaches it.

// The playback's defaults and bounds.
const (
	// DefaultPlaybackSnapshots is how many snapshots the recording is read
	// at when the configuration names none: every half hour of a day.
	DefaultPlaybackSnapshots = 48
	// MaxPlaybackSnapshots bounds them: each is a state held in memory.
	MaxPlaybackSnapshots = 400
	// DefaultPlaybackWindow is the window the Live graphs draw, ending at
	// the cursor.
	DefaultPlaybackWindow = 6 * time.Hour
	// MaxPlaybackSpeed is the fastest speed a request may set.
	MaxPlaybackSpeed = 600
	// playbackTick is how often the playback looks for a snapshot to
	// resolve again.
	playbackTick = 500 * time.Millisecond
)

// The playback's states (PlaybackState.Status).
const (
	// PlaybackWarming is a recording still being read at its snapshots.
	PlaybackWarming = "warming"
	// PlaybackReady is a cursor that plays.
	PlaybackReady = "ready"
	// PlaybackFailed is a recording that did not open; Detail says why.
	PlaybackFailed = "failed"
)

// SnapshotResolver is a Resolver that reads a recording at several cycles
// in one replay: req's own cycle (0 its last), and the earlier ones also
// picks given it, each resolved as Resolve resolves req at that cycle, and
// never self-checked. A cycle also picks at or past req's, or below 1, is
// absent from the answer.
type SnapshotResolver interface {
	ResolveCycles(ctx context.Context, req InputsRequest, also func(cycle int) []int) (*Resolved, map[int]*Resolved, error)
}

// PlaybackConfig is replay mode's configuration (Config.Playback).
type PlaybackConfig struct {
	// Source is the recording played back, a name the Resolver reads.
	Source string
	// Model, PrefillVariant and DecodeVariant pick the fleet where the
	// recording holds more than one; empty takes the only one.
	Model, PrefillVariant, DecodeVariant string
	// Snapshots is how many snapshots the recording is read at, evenly
	// spaced by cycle, the last cycle the last of them; 0 is
	// DefaultPlaybackSnapshots.
	Snapshots int
	// Window is the Live graphs' window; 0 is DefaultPlaybackWindow. Start
	// is where the cursor starts, past the recording's first cycle; 0 is
	// the window.
	Window, Start time.Duration
	// Now is the wall clock; time.Now when nil.
	Now func() time.Time
}

// PlaybackRequest is POST /v1/replay's body: each field set moves the
// cursor, the seek first. Speed is recorded seconds a wall second, 0 to
// pause; SeekCycle a cycle from 1; SeekAt a time in the recording (RFC 3339).
type PlaybackRequest struct {
	Speed     *float64 `json:"speed,omitempty"`
	SeekCycle int      `json:"seekCycle,omitempty"`
	SeekAt    string   `json:"seekAt,omitempty"`
}

// PlaybackState is GET and POST /v1/replay's answer: the cursor, and the
// snapshot whose figures stand at it.
type PlaybackState struct {
	SchemaVersion int    `json:"schemaVersion"`
	Source        string `json:"source"`
	Status        string `json:"status"`
	Detail        string `json:"detail,omitempty"`
	// WarmingSeconds is how long the recording has been read, while it
	// warms.
	WarmingSeconds float64 `json:"warmingSeconds,omitempty"`
	// Cycle is the cursor's cycle t, from 1, of TotalCycles; At its time.
	Cycle       int       `json:"cycle"`
	TotalCycles int       `json:"totalCycles"`
	At          time.Time `json:"at"`
	FirstAt     time.Time `json:"firstAt"`
	LastAt      time.Time `json:"lastAt"`
	// Speed is recorded seconds a wall second; Paused is a speed of 0 or a
	// cursor at the last cycle.
	Speed  float64 `json:"speed"`
	Paused bool    `json:"paused"`
	// Step is the cycles between two snapshots, Snapshots the cycles they
	// are at, and WindowSeconds the window the Live graphs draw, ending at
	// At.
	Step          int     `json:"step"`
	Snapshots     []int   `json:"snapshots"`
	WindowSeconds float64 `json:"windowSeconds"`
	// FiguresCycle is the newest snapshot at or below the cursor that is
	// resolved, whose figures stand at t (0 while none is), and FiguresAt
	// its time. Inputs is the inputs request that reads it, a lookup;
	// FitInputs the snapshot at the window's earlier edge, the fit the Live
	// check of the planner reads (absent while the window reaches before
	// the first snapshot).
	FiguresCycle int            `json:"figuresCycle"`
	FiguresAt    *time.Time     `json:"figuresAt,omitempty"`
	Inputs       *InputsRequest `json:"inputs,omitempty"`
	FitInputs    *InputsRequest `json:"fitInputs,omitempty"`
	// Resolving is the snapshot being resolved again, 0 for none, and
	// Resolved how many are held.
	Resolving int `json:"resolving,omitempty"`
	Resolved  int `json:"resolved"`
}

// cursor is the playback's position: the recorded time pos at the wall
// clock anchor, moving at speed recorded seconds a wall second, within
// [first, last].
type cursor struct {
	pos, anchor time.Time
	speed       float64
	first, last time.Time
}

// at is the cursor's recorded time at the wall clock now.
func (c cursor) at(now time.Time) time.Time {
	p := c.pos
	if c.speed > 0 && now.After(c.anchor) {
		p = p.Add(time.Duration(float64(now.Sub(c.anchor)) * c.speed))
	}
	return clampTime(p, c.first, c.last)
}

// setSpeed is the cursor moving at speed from now.
func (c cursor) setSpeed(now time.Time, speed float64) cursor {
	c.pos, c.anchor, c.speed = c.at(now), now, speed
	return c
}

// seek is the cursor at the recorded time to, from now, at its speed.
func (c cursor) seek(now, to time.Time) cursor {
	c.pos, c.anchor = clampTime(to, c.first, c.last), now
	return c
}

// clampTime is t within [lo, hi].
func clampTime(t, lo, hi time.Time) time.Time {
	if t.Before(lo) {
		return lo
	}
	if t.After(hi) {
		return hi
	}
	return t
}

// cycleAt is the cycle, from 1, whose time is the latest at or before t in
// times, the cycles' times in order; 1 before the first.
func cycleAt(times []time.Time, t time.Time) int {
	i := sort.Search(len(times), func(i int) bool { return times[i].After(t) })
	return max(i, 1)
}

// snapshotStep is the cycles between two of n snapshots of total cycles.
func snapshotStep(total, n int) int {
	return max((total+n-1)/max(n, 1), 1)
}

// snapshotCycles is the cycles the snapshots are at: every step, and the
// last.
func snapshotCycles(total, step int) []int {
	var out []int
	for c := step; c < total; c += step {
		out = append(out, c)
	}
	return append(out, total)
}

// snapshotOf is the snapshot at or below cycle: the last cycle itself, else
// the latest multiple of step; 0 below the first.
func snapshotOf(cycle, step, total int) int {
	if cycle >= total {
		return total
	}
	return cycle / max(step, 1) * max(step, 1)
}

// playback is replay mode's state.
type playback struct {
	cfg PlaybackConfig
	now func() time.Time
	// open resolves an inputs request as POST /v1/inputs does; snapshots
	// reads the recording at every snapshot (Server.openSnapshots); held
	// reports whether an inputs id is still in the cache, and seriesOf the
	// cycles it holds.
	open      func(ctx context.Context, req InputsRequest) ([]byte, error)
	snapshots func(ctx context.Context, p *playback) (InputsResponse, map[int]string, error)
	held      func(id string) bool
	seriesOf  func(id string) []SeriesSample

	mu        sync.Mutex
	status    string
	detail    string
	since     time.Time
	times     []time.Time
	step      int
	cur       cursor
	resolved  map[int]string
	resolving int
	// failed is each snapshot that did not resolve again, with why: it is
	// not tried again.
	failed map[int]string
}

// count is the snapshots asked for.
func (p *playback) count() int {
	n := p.cfg.Snapshots
	if n <= 0 {
		n = DefaultPlaybackSnapshots
	}
	return min(n, MaxPlaybackSnapshots)
}

// window is the Live graphs' window.
func (p *playback) window() time.Duration {
	return orDefault(p.cfg.Window, DefaultPlaybackWindow)
}

// request is the inputs request that reads the recording at cycle, never
// self-checked: the request the page sends for it, so that the page's is a
// reopen.
func (p *playback) request(cycle int) InputsRequest {
	off := false
	return InputsRequest{Model: p.cfg.Model, PrefillVariant: p.cfg.PrefillVariant, DecodeVariant: p.cfg.DecodeVariant,
		SelfCheck: &off, Source: &SourceRequest{Kind: SourceRecording, Name: p.cfg.Source, Cycle: cycle}}
}

// run opens the recording at its snapshots, then resolves again any the
// cursor reaches that the cache dropped, until ctx ends.
func (p *playback) run(ctx context.Context) {
	if !p.warm(ctx) {
		return
	}
	t := time.NewTicker(playbackTick)
	defer t.Stop()
	for {
		if c, ok := p.next(); ok {
			p.resolve(ctx, c)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// warm reads the recording at every snapshot, and starts the cursor,
// paused, at Start.
func (p *playback) warm(ctx context.Context) bool {
	last, ids, err := p.snapshots(ctx, p)
	var times []time.Time
	if err == nil {
		times, err = p.timesOf(last)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.status, p.detail = PlaybackFailed, err.Error()
		return false
	}
	p.times = times
	p.step = snapshotStep(len(times), p.count())
	first, end := times[0], times[len(times)-1]
	start := orDefault(p.cfg.Start, p.window())
	p.cur = cursor{first: first, last: end}.seek(p.now(), first.Add(start))
	for c, id := range ids {
		p.resolved[c] = id
	}
	p.status = PlaybackReady
	return true
}

// timesOf is each cycle's time, as the inputs' series gives them; with no
// series of one sample a cycle, the cycles spread evenly over the source's
// span.
func (p *playback) timesOf(doc InputsResponse) ([]time.Time, error) {
	n := doc.Source.TotalCycles
	if n < 1 {
		return nil, fmt.Errorf("%s holds no cycles to play back", p.cfg.Source)
	}
	if series := p.seriesOf(doc.InputsID); len(series) == n {
		times := make([]time.Time, n)
		for i, s := range series {
			times[i] = s.At
		}
		if slices.IsSortedFunc(times, func(a, b time.Time) int { return a.Compare(b) }) {
			return times, nil
		}
	}
	times := make([]time.Time, n)
	span := doc.Source.LastAt.Sub(doc.Source.FirstAt)
	for i := range times {
		if n > 1 {
			times[i] = doc.Source.FirstAt.Add(span * time.Duration(i) / time.Duration(n-1))
		} else {
			times[i] = doc.Source.LastAt
		}
	}
	return times, nil
}

// next is a snapshot to resolve again: the cursor's, then the window's
// earlier edge, where the cache dropped it; false with none.
func (p *playback) next() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != PlaybackReady {
		return 0, false
	}
	now := p.cur.at(p.now())
	want := []int{snapshotOf(cycleAt(p.times, now), p.step, len(p.times))}
	if fit, ok := p.fitCycle(now); ok {
		want = append(want, fit)
	}
	for _, s := range want {
		if _, bad := p.failed[s]; bad || s < 1 {
			continue
		}
		if id, ok := p.resolved[s]; !ok || !p.held(id) {
			delete(p.resolved, s)
			p.resolving = s
			return s, true
		}
	}
	return 0, false
}

// fitCycle is the snapshot at the window's earlier edge, for a cursor at
// the recorded time now; false while the edge is before the first
// snapshot.
func (p *playback) fitCycle(now time.Time) (int, bool) {
	edge := now.Add(-p.window())
	if edge.Before(p.times[0]) {
		return 0, false
	}
	s := snapshotOf(cycleAt(p.times, edge), p.step, len(p.times))
	return s, s >= 1
}

// resolve resolves snapshot cycle again, on its own, and keeps its id.
func (p *playback) resolve(ctx context.Context, cycle int) {
	body, err := p.openRetrying(ctx, p.request(cycle))
	var doc InputsResponse
	if err == nil {
		err = json.Unmarshal(body, &doc)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resolving = 0
	if err != nil {
		if ctx.Err() == nil {
			p.failed[cycle] = err.Error()
		}
		return
	}
	p.resolved[cycle] = doc.InputsID
}

// openRetrying is open, retried while the server is busy.
func (p *playback) openRetrying(ctx context.Context, req InputsRequest) ([]byte, error) {
	for {
		body, err := p.open(ctx, req)
		if !errors.Is(err, errBusy) {
			return body, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// state is the playback's state at the wall clock now.
func (p *playback) state() PlaybackState {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := PlaybackState{SchemaVersion: SchemaVersion, Source: p.cfg.Source, Status: p.status, Detail: p.detail,
		WindowSeconds: p.window().Seconds(), Snapshots: []int{}, Resolving: p.resolving}
	if p.status == PlaybackWarming {
		st.WarmingSeconds = p.now().Sub(p.since).Seconds()
	}
	if p.status != PlaybackReady {
		return st
	}
	n := len(p.times)
	now := p.cur.at(p.now())
	st.Cycle, st.TotalCycles, st.At, st.FirstAt, st.LastAt = cycleAt(p.times, now), n, now, p.times[0], p.times[n-1]
	st.Speed, st.Step, st.Snapshots = p.cur.speed, p.step, snapshotCycles(n, p.step)
	st.Paused = p.cur.speed == 0 || !now.Before(p.times[n-1])
	for s, id := range p.resolved {
		if s <= st.Cycle && s > st.FiguresCycle && p.held(id) {
			st.FiguresCycle = s
		}
	}
	st.Resolved = len(p.resolved)
	if st.FiguresCycle > 0 {
		at := p.times[st.FiguresCycle-1]
		st.FiguresAt = &at
		req := p.request(st.FiguresCycle)
		st.Inputs = &req
		if fit, ok := p.fitCycle(at); ok && fit < st.FiguresCycle {
			if id, held := p.resolved[fit]; held && p.held(id) {
				f := p.request(fit)
				st.FitInputs = &f
			}
		}
	}
	return st
}

// move applies a request to the cursor.
func (p *playback) move(req PlaybackRequest) error {
	if req.Speed != nil && (*req.Speed < 0 || *req.Speed > MaxPlaybackSpeed) {
		return InputErrorf("speed %g, want 0 (paused) up to %d", *req.Speed, MaxPlaybackSpeed)
	}
	if req.SeekCycle < 0 {
		return InputErrorf("seekCycle %d, want a cycle from 1", req.SeekCycle)
	}
	var seekAt time.Time
	if req.SeekAt != "" {
		var err error
		if seekAt, err = time.Parse(time.RFC3339, req.SeekAt); err != nil {
			return InputErrorf("seekAt %q, want an RFC 3339 time", req.SeekAt)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.status != PlaybackReady {
		return InputErrorf("the recording is %s: the cursor moves once it is open", p.status)
	}
	now := p.now()
	switch {
	case req.SeekCycle > 0:
		p.cur = p.cur.seek(now, p.times[min(req.SeekCycle, len(p.times))-1])
	case !seekAt.IsZero():
		p.cur = p.cur.seek(now, seekAt)
	}
	if req.Speed != nil {
		p.cur = p.cur.setSpeed(now, *req.Speed)
	}
	return nil
}

// orDefault is d, or def where d is 0 or less.
func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// errNoPlayback is a replay request to a server not in replay mode.
var errNoPlayback = errors.New("this server plays no recording back: start it with --replay NAME")

// handlePlayback is GET and POST /v1/replay: the cursor, moved first by a
// POST's body.
func (s *Server) handlePlayback(w http.ResponseWriter, r *http.Request) {
	if s.playback == nil {
		writeError(w, http.StatusNotFound, errNoPlayback)
		return
	}
	if r.Method == http.MethodPost {
		var req PlaybackRequest
		if !readJSONUpTo(w, r, &req, maxBody) {
			return
		}
		if err := s.playback.move(req); err != nil {
			writeErr(w, err)
			return
		}
	}
	body, err := marshal(s.playback.state())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}

// RunPlayback plays the configured recording back until ctx ends: it reads
// the recording at its snapshots, then resolves again any the cursor
// reaches that the cache dropped. It returns at once on a server not in
// replay mode.
func (s *Server) RunPlayback(ctx context.Context) {
	if s.playback != nil {
		s.playback.run(ctx)
	}
}

// newPlayback is the server's playback for cfg; nil without one. The
// inputs and the opens kept grow to hold every snapshot beside what they
// held.
func (s *Server) newPlayback(cfg *PlaybackConfig) *playback {
	if cfg == nil || cfg.Source == "" {
		return nil
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	p := &playback{cfg: *cfg, now: now, status: PlaybackWarming, since: now(), resolved: map[int]string{}, failed: map[int]string{},
		open: s.openInputs, snapshots: s.openSnapshots,
		held: func(id string) bool { _, ok := s.inputs.get(id); return ok },
		seriesOf: func(id string) []SeriesSample {
			if e, ok := s.inputs.get(id); ok {
				return e.series
			}
			return nil
		}}
	s.inputs.grow(defaultInputs + p.count() + 1)
	s.opens.grow(defaultOpens + p.count() + 1)
	return p
}

// openSnapshots reads p's recording at every snapshot in one replay where
// the resolver can (SnapshotResolver), else at its last cycle alone, and
// keeps each under the request the page sends for it, so that the page's
// is a reopen: the inputs at the last cycle, and each snapshot's id.
func (s *Server) openSnapshots(ctx context.Context, p *playback) (InputsResponse, map[int]string, error) {
	sr, ok := s.resolver.(SnapshotResolver)
	if !ok {
		body, err := p.openRetrying(ctx, p.request(0))
		if err != nil {
			return InputsResponse{}, nil, err
		}
		var doc InputsResponse
		if err := json.Unmarshal(body, &doc); err != nil {
			return InputsResponse{}, nil, err
		}
		return doc, map[int]string{doc.Source.TotalCycles: doc.InputsID}, nil
	}
	prep, err := s.prepareInputs(p.request(0))
	if err != nil {
		return InputsResponse{}, nil, err
	}
	for !acquire(s.inputSlots) {
		select {
		case <-ctx.Done():
			return InputsResponse{}, nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	main, early, err := sr.ResolveCycles(ctx, prep.req, func(total int) []int {
		return snapshotCycles(total, snapshotStep(total, p.count()))
	})
	<-s.inputSlots
	if err != nil {
		return InputsResponse{}, nil, err
	}
	total := main.Inputs.Source.Cycle
	all := map[int]*Resolved{total: main}
	for c, res := range early {
		all[c] = res
	}
	_, version := s.openKey(ctx, p.request(total), "")
	ids := make(map[int]string, len(all))
	var last InputsResponse
	for _, c := range slices.Sorted(maps.Keys(all)) {
		at := prep
		src := *prep.req.Source
		src.Cycle = c
		at.req.Source = &src
		body, id, keep, err := s.admitInputs(ctx, at, all[c])
		if err != nil {
			return InputsResponse{}, nil, fmt.Errorf("snapshot at cycle %d: %w", c, err)
		}
		ids[c] = id
		if version != "" && keep {
			if key, _ := s.openKey(ctx, p.request(c), version); key != "" {
				s.opens.add(key, &openEntry{id: id, body: body})
			}
		}
		if c == total {
			if err := json.Unmarshal(body, &last); err != nil {
				return InputsResponse{}, nil, err
			}
		}
	}
	return last, ids, nil
}
