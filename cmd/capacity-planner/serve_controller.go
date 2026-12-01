package main

import (
	"context"
	"maps"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// ReplayController is the controller replayed over req's recording with the
// switch set asked (whatifapi.ControllerReplayer): the controller's
// constructor defaults, or the planner's switches on it. X and Y are summed
// over the variants req prices, as the recorded ones are
// (learnreplay.SeriesVariants).
func (s *servedSources) ReplayController(_ context.Context, req whatifapi.InputsRequest, set string) (whatifapi.ControllerStepper, error) {
	if req.Source == nil || req.Source.Kind != whatifapi.SourceRecording {
		return nil, whatifapi.InputErrorf("the controller is replayed over a recording source")
	}
	path, release, err := s.recordingPath(*req.Source)
	if err != nil {
		return nil, err
	}
	done := func() {
		if release != nil {
			release()
		}
	}
	src, err := openRecording(path, true)
	if err != nil {
		done()
		return nil, err
	}
	in, err := learnreplay.OpenControllerInputs(src.open, learnreplay.StateQuery{ModelID: req.Model})
	if err != nil {
		_ = src.Close()
		done()
		return nil, err
	}
	var switches map[string]map[string]bool
	if set == whatifapi.ControllerPlannerRecipe {
		switches = learnreplay.PlannerSwitches()
	}
	r, err := steadystate.NewControllerReplay(steadystate.ControllerReplayOptions{Switches: switches,
		Interval: in.Start().Saturation.BorrowTickGap / 3})
	if err != nil {
		_ = in.Close()
		_ = src.Close()
		done()
		return nil, err
	}
	return &controllerStepper{in: in, src: src, release: done, r: r,
		v: learnreplay.SeriesVariants{Prefill: req.PrefillVariant, Decode: req.DecodeVariant}}, nil
}

// controllerStepper steps one replayed controller over one recording.
type controllerStepper struct {
	in      *learnreplay.ControllerInputs
	src     *recordingSource
	release func()
	r       *steadystate.ControllerReplay
	v       learnreplay.SeriesVariants
}

// Next replays the recording's next cycle.
func (c *controllerStepper) Next(ctx context.Context) (whatifapi.ReplayedCycle, bool, error) {
	in, ok, err := c.in.Next()
	if err != nil || !ok {
		return whatifapi.ReplayedCycle{}, false, err
	}
	for _, st := range in.Restored {
		c.r.Restore(st)
	}
	got, err := c.r.Step(ctx, in.At, in.Input)
	if err != nil {
		if ctx.Err() != nil {
			return whatifapi.ReplayedCycle{}, false, ctx.Err()
		}
		// As the controller: a model whose analysis fails decides
		// nothing this cycle, and the next cycle goes on.
		return whatifapi.ReplayedCycle{Cycle: in.Cycle, At: in.At, Failed: err.Error()}, true, nil
	}
	return whatifapi.ReplayedCycle{Cycle: in.Cycle, At: in.At, WarmUp: got.WarmUp, Controller: replayedSample(got, c.v)}, true, nil
}

// replayedSample is a replayed cycle's X and Y over the variants v counts,
// read where the optimizer decided the model.
func replayedSample(got steadystate.ControllerReplayCycle, v learnreplay.SeriesVariants) whatifapi.SeriesController {
	var out whatifapi.SeriesController
	if !got.Decided {
		return out
	}
	out.SuggestedRead, out.ProvidedRead = true, true
	for name, x := range got.Variants {
		prefill := x.Role == domain.RolePrefill
		if prefill && v.Prefill != "" && name != v.Prefill || !prefill && v.Decode != "" && name != v.Decode {
			continue
		}
		short := &out.DecodeShort
		if prefill {
			out.PrefillSuggested += x.Suggested
			out.PrefillProvided += x.Provided
			short = &out.PrefillShort
		} else {
			out.DecodeSuggested += x.Suggested
			out.DecodeProvided += x.Provided
		}
		if len(x.Short) > 0 {
			if *short == nil {
				*short = map[string]int{}
			}
			for k, n := range maps.All(x.Short) {
				(*short)[k] += n
			}
		}
	}
	return out
}

// Close ends the pass and lets the recording go.
func (c *controllerStepper) Close() error {
	err := c.in.Close()
	_ = c.src.Close()
	c.release()
	return err
}
