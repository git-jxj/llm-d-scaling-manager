package whatifapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The replayed controller (replay mode): the controller's decision chain run
// over the recording the server plays back, a cycle at a time as the
// cursor advances, once per switch set, and kept. A day plan of that
// recording asked for a switch set carries what the replayed controller
// ordered beside what the recording carried (DayBucket.ControllerReplayed).
// It runs with no limiter, no quota and no node inventory, and the label
// says so.

// Controller switch sets a replay runs with.
const (
	// ControllerAsShipped is the controller's constructor defaults.
	ControllerAsShipped = "shipped"
	// ControllerPlannerRecipe is the planner's switches
	// (learnreplay.PlannerSwitches) set on the controller.
	ControllerPlannerRecipe = "planner"
)

// ControllerSwitchSets is every switch set, in the order they are replayed.
var ControllerSwitchSets = []string{ControllerAsShipped, ControllerPlannerRecipe}

// LabelControllerReplayed labels the replayed controller's figures.
const LabelControllerReplayed = "controller (replayed, no quota/inventory)"

// controllerSetLabel is a switch set in words.
func controllerSetLabel(set string) string {
	if set == ControllerPlannerRecipe {
		return "controller with the planner's recipe"
	}
	return "controller as shipped"
}

// ReplayedCycle is what the replayed controller ordered at one cycle of the
// recording: X and Y by role in Controller (SuggestedRead and ProvidedRead
// set where the optimizer decided the model), and whether the cycle is a
// cold start's warm-up.
type ReplayedCycle struct {
	Cycle      int
	At         time.Time
	Controller SeriesController
	WarmUp     bool
	// Unbounded says a variant of the model had no ScaledObject floor or
	// ceiling in the recording at the cycle (no HPA a capture saw), so the
	// controller was replayed with none there.
	Unbounded bool
	// Failed says why the controller decided nothing at the cycle, where
	// its analysis of the model failed. As the controller does, the replay
	// goes on at the next cycle.
	Failed string
}

// ControllerStepper replays the controller over one recording, a cycle at a
// time, in order.
type ControllerStepper interface {
	// Next is the next cycle replayed; false past the last.
	Next(ctx context.Context) (ReplayedCycle, bool, error)
	Close() error
}

// ControllerReplayer is a Resolver that replays the controller over the
// recording an inputs request names, with a switch set
// (ControllerSwitchSets).
type ControllerReplayer interface {
	ReplayController(ctx context.Context, req InputsRequest, set string) (ControllerStepper, error)
}

// controllerReplay is one switch set's replay: its stepper, the cycles
// replayed, and how it ended. Only the playback's work goroutine steps it;
// cycles, done and failed are read under the playback's lock.
type controllerReplay struct {
	stepper ControllerStepper
	cycles  []ReplayedCycle
	done    bool
	failed  string
	// failedCycles counts the cycles whose analysis failed (ReplayedCycle.Failed).
	failedCycles int
}

// controllerChunk is the most cycles one piece of the playback's work
// replays: the cursor's snapshot fits interleave with it.
const controllerChunk = 64

// stepController replays, for the first switch set behind the cursor, up
// to controllerChunk cycles toward it. It reports whether it did any.
func (p *playback) stepController(ctx context.Context) bool {
	if p.replayer == nil {
		return false
	}
	p.mu.Lock()
	if p.status != PlaybackReady {
		p.mu.Unlock()
		return false
	}
	target := cycleAt(p.times, p.cur.at(p.now()))
	if target == len(p.times) {
		// At the last cycle: read one past it, to see the replay end.
		target++
	}
	var set string
	var cr *controllerReplay
	for _, s := range ControllerSwitchSets {
		c := p.ctl[s]
		if c == nil {
			c = &controllerReplay{}
			p.ctl[s] = c
		}
		if !c.done && len(c.cycles) < target {
			set, cr = s, c
			break
		}
	}
	have := 0
	if cr != nil {
		have = len(cr.cycles)
	}
	p.mu.Unlock()
	if cr == nil {
		return false
	}
	if cr.stepper == nil {
		st, err := p.replayer.ReplayController(ctx, p.request(0), set)
		if err != nil {
			p.endController(cr, set, err)
			return true
		}
		cr.stepper = st
	}
	var got []ReplayedCycle
	for n := have; n < target && len(got) < controllerChunk; n++ {
		c, ok, err := cr.stepper.Next(ctx)
		if err != nil || !ok {
			p.appendController(cr, set, got)
			p.endController(cr, set, err)
			return true
		}
		got = append(got, c)
	}
	p.appendController(cr, set, got)
	return true
}

// appendController keeps cycles replayed.
func (p *playback) appendController(cr *controllerReplay, set string, got []ReplayedCycle) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range got {
		if c.Failed == "" {
			continue
		}
		if cr.failedCycles == 0 {
			p.logf("--replay: the %s replay decided nothing at cycle %d, and goes on: %s (later such cycles are counted, not logged)",
				controllerSetLabel(set), c.Cycle, c.Failed)
		}
		cr.failedCycles++
	}
	cr.cycles = append(cr.cycles, got...)
}

// endController ends a replay: at its last cycle (err nil) or failed.
func (p *playback) endController(cr *controllerReplay, set string, err error) {
	if cr.stepper != nil {
		_ = cr.stepper.Close()
		cr.stepper = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cr.done = true
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		cr.failed = err.Error()
		p.logf("--replay: the %s replay stopped at cycle %d: %v", controllerSetLabel(set), len(cr.cycles), err)
	}
}

// closeController closes every replay's stepper.
func (p *playback) closeController() {
	for _, c := range p.ctl {
		if c.stepper != nil {
			_ = c.stepper.Close()
			c.stepper = nil
		}
	}
}

// DayControllerReplay is what a day plan asked for a switch set says of the
// replayed controller: which, how far it has replayed, and why not further.
type DayControllerReplay struct {
	// Label is LabelControllerReplayed, and Set the switch set with its
	// words (SetLabel).
	Label    string `json:"label"`
	Set      string `json:"set"`
	SetLabel string `json:"setLabel"`
	// Status is "replaying" (it follows the cursor), "done", "failed"
	// (Detail says why) or "unavailable" (Detail says why: no replay of
	// this source). Where cycles replayed ran with no ScaledObject floor or
	// ceiling (ReplayedCycle.Unbounded), Detail says so too, at any status
	// but unavailable.
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	// Cycles is the cycles replayed, Through the last one's time,
	// WarmUpCycles how many of them are a cold start's warm-up, and
	// WarmUpThrough the last warm-up cycle's time: a window that starts
	// after it holds none of the warm-up, and the panel says where it was.
	Cycles        int        `json:"cycles"`
	Through       *time.Time `json:"through,omitempty"`
	WarmUpCycles  int        `json:"warmUpCycles"`
	WarmUpThrough *time.Time `json:"warmUpThrough,omitempty"`
}

// Replayed controller statuses.
const (
	ControllerReplaying   = "replaying"
	ControllerDone        = "done"
	ControllerFailed      = "failed"
	ControllerUnavailable = "unavailable"
)

// checkControllerSet refuses a switch set no replay runs.
func checkControllerSet(set string) error {
	if set == "" || slices.Contains(ControllerSwitchSets, set) {
		return nil
	}
	return InputErrorf("controllerReplay %q, want one of %v", set, ControllerSwitchSets)
}

// controllerCycles is the cycles set's replay has replayed of the recording
// the inputs entry e read, up to the cursor, and its state; ok false where
// the server plays no such replay.
func (p *playback) controllerCycles(e *inputsEntry, set string) ([]ReplayedCycle, DayControllerReplay) {
	st := DayControllerReplay{Label: LabelControllerReplayed, Set: set, SetLabel: controllerSetLabel(set), Status: ControllerUnavailable}
	switch {
	case p == nil:
		st.Detail = "the server replays the controller only in replay mode (--replay)"
		return nil, st
	case p.replayer == nil:
		st.Detail = "this server's sources cannot replay the controller"
		return nil, st
	case e.doc.Source.Kind != SourceRecording || e.doc.Source.Name != p.cfg.Source:
		st.Detail = fmt.Sprintf("the controller is replayed over %s, the recording played back, not this source", p.cfg.Source)
		return nil, st
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	cr := p.ctl[set]
	st.Status = ControllerReplaying
	if cr == nil {
		return nil, st
	}
	cycles := cr.cycles
	if len(p.times) > 0 {
		// A seek back keeps what the replay reached, but the cursor is
		// where the day ends: what it says it has replayed stops there.
		cycles = cycles[:min(len(cycles), cycleAt(p.times, p.cur.at(p.now())))]
	}
	cycles = slices.Clone(cycles)
	switch {
	case cr.failed != "":
		st.Status, st.Detail = ControllerFailed, cr.failed
	case cr.done:
		st.Status = ControllerDone
	}
	st.Cycles = len(cycles)
	unbounded := 0
	for _, c := range cycles {
		if c.WarmUp {
			st.WarmUpCycles++
			at := c.At
			st.WarmUpThrough = &at
		}
		if c.Unbounded {
			unbounded++
		}
	}
	if unbounded > 0 {
		note := fmt.Sprintf("it ran with no ScaledObject floor or ceiling at %d of the %d cycles replayed, "+
			"where the recording carries none (no HPA in the capture)", unbounded, len(cycles))
		if st.Detail != "" {
			note = st.Detail + "; " + note
		}
		st.Detail = note
	}
	if n := len(cycles); n > 0 {
		at := cycles[n-1].At
		st.Through = &at
	}
	return cycles, st
}

// withReplayedController is body, a day plan of e, with what set's
// replayed controller ordered on each bucket it has reached
// (DayBucket.ControllerReplayed) and its state (DayPlanResponse.
// ControllerReplay). A plan asked for no set is body unchanged.
func (s *Server) withReplayedController(body []byte, e *inputsEntry, set string) ([]byte, error) {
	if set == "" {
		return body, nil
	}
	cycles, st := s.playback.controllerCycles(e, set)
	var out DayPlanResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	out.ControllerReplay = &st
	step := time.Duration(out.Step * float64(time.Second))
	for i := range out.Buckets {
		b := &out.Buckets[i]
		var samples []SeriesSample
		warm := false
		for _, c := range cycles {
			if c.At.Before(b.Start) || !c.At.Before(b.Start.Add(step)) {
				continue
			}
			sc := c.Controller
			samples = append(samples, SeriesSample{At: c.At, Controller: &sc})
			warm = warm || c.WarmUp
		}
		b.ControllerReplayed = controllerOf(samples)
		b.ControllerReplayedWarmUp = warm && b.ControllerReplayed != nil
	}
	return marshal(out)
}
