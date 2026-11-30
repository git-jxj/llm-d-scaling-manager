package whatifsource

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// stateOf is the state of variant in a captured cycle.
func stateOf(t *testing.T, c decodedCycle, variant string) domain.VariantReplicaState {
	t.Helper()
	for _, s := range c.Input.VariantStates {
		if s.VariantName == variant {
			return s
		}
	}
	require.Failf(t, "no state", "the cycle at %s has no state of %s", c.At, variant)
	return domain.VariantReplicaState{}
}

// The replicas the controller published are read at every step and stamped
// on the variant's state, step by step; a step at which it published none
// is left unset, not 0. The window line and the summary say the series was
// present.
func TestCapture_RecordsTheControllersPublishedReplicasStepByStep(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	// 3 at the first step, nothing at the second, 0 at the third (a real
	// 0: the controller parked the variant), 5 at the fourth.
	published := map[int]float64{0: 3, 2: 0, 3: 5}
	srv.Set(ControllerQuery(testNS), promtest.Series{Labels: map[string]string{constants.LabelVariantName: "m-dec"},
		Value: func(at time.Time) (float64, bool) {
			v, ok := published[int(at.Sub(t0)/(15*time.Second))]
			return v, ok
		}})
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add(3 * 15 * time.Second)
	d, sum := capture(t, opts)

	assert.True(t, d.window.Controller.Present, "the window line says the controller's series was present")
	assert.Equal(t, constants.LLMSMDesiredReplicas, d.window.Controller.Name)
	assert.Equal(t, d.window.Controller, sum.Controller, "the summary is the window line's")
	require.Len(t, d.cycles, 4)
	for i, c := range d.cycles {
		s := stateOf(t, c, "m-dec")
		want, ok := published[i]
		assert.Equal(t, ok, s.ControllerDesiredSet, "step %d: set only where the controller published", i)
		assert.Equal(t, int(want), s.ControllerDesired, "step %d", i)
	}
	assert.Equal(t, "controller's replicas: present "+constants.LLMSMDesiredReplicas, ControllerText(sum.Controller))
}

// A window with no controller records the series absent, and no cycle
// carries a figure: absent is never read as 0.
func TestCapture_NoControllerIsAbsentNotZero(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	d, sum := capture(t, roleOfOpts(t, srv))

	assert.False(t, sum.Controller.Present)
	assert.Empty(t, sum.Controller.Err, "an absent series is not an error")
	assert.Equal(t, constants.LLMSMDesiredReplicas, d.window.Controller.Name, "absent is recorded, by name")
	require.Len(t, d.cycles, 1)
	s := stateOf(t, d.cycles[0], "m-dec")
	assert.False(t, s.ControllerDesiredSet)
	assert.Zero(t, s.ControllerDesired)
	assert.Contains(t, ControllerText(sum.Controller), "absent")
	assert.NotContains(t, string(d.raw), "ControllerDesired", "an unset figure is left out of the cycle line")
}

// A Prometheus that refuses the query (a Forbidden, say) does not fail the
// capture: the series is recorded unchecked with the error, and no cycle
// carries a figure.
func TestCapture_AnUnreadableControllerSeriesIsUncheckedNotZero(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	srv.Fail(ControllerQuery(testNS), "forbidden: the token may not read llmsm_ series")
	d, sum := capture(t, roleOfOpts(t, srv))

	require.Len(t, d.cycles, 1, "the capture went on")
	assert.False(t, sum.Controller.Present)
	assert.Contains(t, sum.Controller.Err, "forbidden")
	assert.False(t, stateOf(t, d.cycles[0], "m-dec").ControllerDesiredSet)
	assert.Contains(t, ControllerText(sum.Controller), "unchecked")
}

// The read selects the capture's namespace, escaped, and takes the most any
// controller instance published, by variant.
func TestControllerQuery(t *testing.T) {
	assert.Equal(t, `max by (variant_name) (llmsm_desired_replicas{namespace="a\"b"})`, ControllerQuery(`a"b`))
}

// The figure survives generate: the recording a capture generates carries
// it on the Analyze inputs, and the series the planner's pages read takes it
// from there, step by step; the step the controller published nothing reads
// unread.
func TestCapture_TheControllersReplicasReachTheGeneratedSeries(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	published := map[int]float64{0: 2, 2: 4}
	srv.Set(ControllerQuery(testNS), promtest.Series{Labels: map[string]string{constants.LabelVariantName: "m-dec"},
		Value: func(at time.Time) (float64, bool) {
			v, ok := published[int(at.Sub(t0)/(15*time.Second))]
			return v, ok
		}})
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add(2 * 15 * time.Second)
	d, _ := capture(t, opts)
	rep, err := learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
	series, err := learnreplay.Series(rep.Recording, learnreplay.StateQuery{}, learnreplay.SeriesVariants{})
	require.NoError(t, err)
	require.Len(t, series, 3)
	for i, s := range series {
		want, ok := published[i]
		assert.Equal(t, ok, s.ControllerRead, "step %d", i)
		assert.Equal(t, int(want), s.DecodeController, "step %d", i)
	}
}
