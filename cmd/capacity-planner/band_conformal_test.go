package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A TPOT's ITL band calibrated per class is a replay switch
// (saturation.SwitchITLBandConformal, issue
// llm-d-incubation/llm-d-scaling-manager#558), on for the planner. Off, the
// worked answer's TPOT bands are the bootstrap's and name no calibration;
// on, the same figures carry a band that holds the bootstrap's and names
// the row it was widened by.
func TestBandConformalSwitch(t *testing.T) {
	args := slices.Concat([]string{"replicas-to-slo", "--recording", olsSweep,
		"--model", "model-02", "--tpot-percentile", "90", "--assume-tpot-ratio", "1.3", "-o", "json"}, workedShape)
	run := func(on bool) (wireOutput, string) {
		testReplaySwitches = map[string]map[string]bool{learnreplay.PackageSaturation: {saturation.SwitchITLBandConformal: on}}
		defer func() { testReplaySwitches = nil }()
		out, code := runCmd(t, args...)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		return decodeOutput(t, out), out
	}
	off, offJSON := run(false)
	on, _ := run(true)
	if strings.Contains(offJSON, `"calibration"`) {
		t.Error("off: a band names a calibration")
	}
	for name, pick := range map[string]func(wireOutput) *wireAnswer{
		"mean": func(o wireOutput) *wireAnswer { return o.Roles[0].Results.MeanTPOT.Answer },
		"p90":  func(o wireOutput) *wireAnswer { return o.Roles[0].Results.PercentileTPOT.Answer },
	} {
		a, b := pick(off), pick(on)
		if a == nil || b == nil || b.Band == nil {
			t.Fatalf("%s: no banded TPOT: off %+v, on %+v", name, a, b)
		}
		if a.Value != b.Value || !slices.Equal(a.Flags, b.Flags) {
			t.Errorf("%s: the switch moved the figure: off %v %v, on %v %v", name, a.Value, a.Flags, b.Value, b.Flags)
		}
		c := b.Band.Calibration
		if c.Clusters < 5 || c.Calibration == "" {
			t.Fatalf("%s: on: band %+v names no calibrated row", name, *b.Band)
		}
		lo, hi := a.Value, a.Value
		if a.Band != nil {
			if a.Band.Calibration != (whatifapi.BandCalibration{}) {
				t.Errorf("%s: off: band names %+v", name, a.Band.Calibration)
			}
			lo, hi = a.Band.Lo, a.Band.Hi
		}
		if !(b.Band.Lo <= lo && hi <= b.Band.Hi) || !(b.Band.Lo <= b.Value && b.Value <= b.Band.Hi) {
			t.Errorf("%s: on: band [%g, %g] about %g, want it to hold off's [%g, %g] and its figure", name, b.Band.Lo, b.Band.Hi, b.Value, lo, hi)
		}
	}
}
