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

// stateOf is the state of m-dec, the test fleet's variant, in a captured cycle.
func stateOf(t *testing.T, c decodedCycle) domain.VariantReplicaState {
	const variant = "m-dec"
	t.Helper()
	for _, s := range c.Input.VariantStates {
		if s.VariantName == variant {
			return s
		}
	}
	require.Failf(t, "no state", "the cycle at %s has no state of %s", c.At, variant)
	return domain.VariantReplicaState{}
}

// stepSeries is a series of m-dec with labels beside variant_name, whose
// value at each 15 s step is at's, absent where at has none.
func stepSeries(labels map[string]string, at map[int]float64) promtest.Series {
	l := map[string]string{constants.LabelVariantName: "m-dec"}
	for k, v := range labels {
		l[k] = v
	}
	return promtest.Series{Labels: l, Value: func(t time.Time) (float64, bool) {
		v, ok := at[int(t.Sub(t0)/(15*time.Second))]
		return v, ok
	}}
}

// seriesNamed is the window line's record of name.
func seriesNamed(t *testing.T, series []learnreplay.CaptureSeries, name string) learnreplay.CaptureSeries {
	t.Helper()
	for _, s := range series {
		if s.Name == name {
			return s
		}
	}
	require.Failf(t, "no series", "the window line does not record %s", name)
	return learnreplay.CaptureSeries{}
}

// What the controller published is read at every step and stamped on the
// variant's state, step by step: X and Y, the reasons short, the predicted
// latency by statistic. A step at which it published nothing is left
// unset, not 0. The window line and the summary record every series.
func TestCapture_RecordsTheControllersFiguresStepByStep(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	// X: 4 at the first step, nothing at the second, 0 at the third (a real
	// 0: the controller parked the variant), 6 at the fourth. Y: 3, -, 0, 5.
	x := map[int]float64{0: 4, 2: 0, 3: 6}
	y := map[int]float64{0: 3, 2: 0, 3: 5}
	srv.Set(ControllerQuery(testNS, constants.LLMSMReplicasSuggested), stepSeries(nil, x))
	srv.Set(ControllerQuery(testNS, constants.LLMSMReplicasProvided), stepSeries(nil, y))
	srv.Set(ControllerQuery(testNS, constants.LLMSMReplicasShort),
		stepSeries(map[string]string{constants.LabelReason: constants.ReplicasShortReasonShareLent}, map[int]float64{0: 1, 3: 1}),
		stepSeries(map[string]string{constants.LabelReason: constants.ReplicasShortReasonQuota}, map[int]float64{0: 0}))
	srv.Set(ControllerQuery(testNS, constants.LLMSMSLOPredictedTPOTSeconds),
		stepSeries(map[string]string{constants.LabelStatistic: "mean"}, map[int]float64{0: 0.02, 3: 0.03}))
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add(3 * 15 * time.Second)
	d, sum := capture(t, opts)

	assert.Equal(t, d.window.Controller, sum.Controller, "the summary is the window line's")
	require.Len(t, d.window.Controller, len(ControllerSeries), "every series is recorded, present or not")
	for _, name := range []string{constants.LLMSMReplicasSuggested, constants.LLMSMReplicasProvided, constants.LLMSMReplicasShort,
		constants.LLMSMSLOPredictedTPOTSeconds} {
		assert.True(t, seriesNamed(t, d.window.Controller, name).Present, name)
	}
	ttft := seriesNamed(t, d.window.Controller, constants.LLMSMSLOPredictedTTFTSeconds)
	assert.False(t, ttft.Present, "no predicted TTFT was published")
	assert.Empty(t, ttft.Err, "absent is not an error")

	require.Len(t, d.cycles, 4)
	for i, c := range d.cycles {
		r := stateOf(t, c).Controller
		if i == 1 {
			assert.Nil(t, r, "step 1: nothing published, nothing read")
			continue
		}
		require.NotNil(t, r, "step %d", i)
		assert.True(t, r.SuggestedSet, "step %d", i)
		assert.Equal(t, int(x[i]), r.Suggested, "step %d", i)
		assert.True(t, r.ProvidedSet, "step %d", i)
		assert.Equal(t, int(y[i]), r.Provided, "step %d", i)
	}
	first := stateOf(t, d.cycles[0]).Controller
	assert.Equal(t, map[string]int{constants.ReplicasShortReasonShareLent: 1}, first.Short, "a reason short by 0 is no reason")
	assert.Equal(t, map[string]float64{"mean": 0.02}, first.TPOTSeconds)
	assert.Nil(t, first.TTFTSeconds)
	assert.Nil(t, stateOf(t, d.cycles[2]).Controller.Short)
	assert.Contains(t, ControllerText(sum.Controller), "present "+constants.LLMSMReplicasSuggested)
	assert.Contains(t, ControllerText(sum.Controller), "absent "+constants.LLMSMSLOPredictedTTFTSeconds)
}

// A window with no controller records every series absent, and no cycle
// carries a reading: absent is never read as 0.
func TestCapture_NoControllerIsAbsentNotZero(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	d, sum := capture(t, roleOfOpts(t, srv))

	require.Len(t, sum.Controller, len(ControllerSeries))
	for i, s := range sum.Controller {
		assert.Equal(t, ControllerSeries[i], s.Name, "absent is recorded, by name")
		assert.False(t, s.Present, s.Name)
		assert.Empty(t, s.Err, "an absent series is not an error")
	}
	require.Len(t, d.cycles, 1)
	assert.Nil(t, stateOf(t, d.cycles[0]).Controller)
	assert.Contains(t, ControllerText(sum.Controller), "absent")
	assert.NotContains(t, ControllerText(sum.Controller), "present")
	assert.NotContains(t, string(d.raw), "SuggestedSet", "an unset reading is left out of the cycle line")
}

// A Prometheus that refuses a query (a Forbidden, say) does not fail the
// capture: that series is recorded unchecked with the error, the others are
// read as ever, and the refused one is never a 0.
func TestCapture_AnUnreadableControllerSeriesIsUncheckedNotZero(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	srv.Fail(ControllerQuery(testNS, constants.LLMSMReplicasSuggested), "forbidden: the token may not read llmsm_ series")
	srv.Set(ControllerQuery(testNS, constants.LLMSMReplicasProvided), stepSeries(nil, map[int]float64{0: 2}))
	d, sum := capture(t, roleOfOpts(t, srv))

	require.Len(t, d.cycles, 1, "the capture went on")
	x := seriesNamed(t, sum.Controller, constants.LLMSMReplicasSuggested)
	assert.False(t, x.Present)
	assert.Contains(t, x.Err, "forbidden")
	assert.True(t, seriesNamed(t, sum.Controller, constants.LLMSMReplicasProvided).Present)
	r := stateOf(t, d.cycles[0]).Controller
	require.NotNil(t, r)
	assert.False(t, r.SuggestedSet, "a refused X is unset, not 0")
	assert.Equal(t, 2, r.Provided)
	assert.Contains(t, ControllerText(sum.Controller), "unchecked "+constants.LLMSMReplicasSuggested+": ")
	assert.Contains(t, ControllerText(sum.Controller), "forbidden")
}

// Each read selects the capture's namespace, escaped, as Prometheus stores
// it on the controller's series (exported_namespace, or namespace with
// none), and takes the most any controller instance published, by
// variant, and by the series' own label; X is the analyzers' own, a
// reason's shortfall the sum over its quota entries, and the predicted
// latency the slo analyzer's own learner's.
func TestControllerQuery(t *testing.T) {
	sel := func(series, own string) string {
		return series + `{exported_namespace="a\"b"` + own + `} or ` + series + `{namespace="a\"b", exported_namespace=""` + own + `}`
	}
	for series, want := range map[string]string{
		constants.LLMSMReplicasSuggested: `max by (variant_name) (` + sel("llmsm_replicas_suggested", `, learner=""`) + `)`,
		constants.LLMSMReplicasProvided:  `max by (variant_name, mode) (` + sel("llmsm_replicas_provided", "") + `)`,
		constants.LLMSMReplicasShort: `sum by (variant_name, reason) (max by (variant_name, reason, limiter_name) (` +
			sel("llmsm_replicas_short", "") + `))`,
		constants.LLMSMSLOPredictedTTFTSeconds: `max by (variant_name, statistic) (` + sel("llmsm_slo_predicted_ttft_seconds", `, learner="slo"`) + `)`,
		constants.LLMSMSLOPredictedTPOTSeconds: `max by (variant_name, statistic) (` + sel("llmsm_slo_predicted_tpot_seconds", `, learner="slo"`) + `)`,
	} {
		assert.Equal(t, want, ControllerQuery(`a"b`, series))
	}
}

// The figures survive generate: the recording a capture generates carries
// them on the Analyze inputs, and the series the planner's pages read takes
// them from there, step by step; the step the controller published nothing
// has none.
func TestCapture_TheControllersFiguresReachTheGeneratedSeries(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	x, y := map[int]float64{0: 3, 2: 5}, map[int]float64{0: 2, 2: 4}
	srv.Set(ControllerQuery(testNS, constants.LLMSMReplicasSuggested), stepSeries(nil, x))
	srv.Set(ControllerQuery(testNS, constants.LLMSMReplicasProvided), stepSeries(nil, y))
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add(2 * 15 * time.Second)
	d, _ := capture(t, opts)
	rep, err := learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
	series, err := learnreplay.Series(rep.Recording, learnreplay.StateQuery{}, learnreplay.SeriesVariants{})
	require.NoError(t, err)
	require.Len(t, series, 3)
	for i, s := range series {
		if _, ok := y[i]; !ok {
			assert.Nil(t, s.Controller, "step %d", i)
			continue
		}
		require.NotNil(t, s.Controller, "step %d", i)
		assert.Equal(t, int(x[i]), s.Controller.DecodeSuggested, "step %d", i)
		assert.Equal(t, int(y[i]), s.Controller.DecodeProvided, "step %d", i)
	}
}
