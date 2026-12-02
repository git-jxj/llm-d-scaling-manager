package main

import (
	"context"
	"flag"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// --rank-mixture-structural is off by default, needs v2, and is refused
// with a switch that changes a part it replaces (the measured shape, the
// KV-wait mean, the per-request slope); with the p90 closure or the slowest
// pod it is taken.
func TestRankMixtureTail_StructuralComposesOnlyWithClosureAndSlowestPod(t *testing.T) {
	var r rankMixtureTail
	fs := flag.NewFlagSet("backtest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	r.register(fs)
	require.NoError(t, fs.Parse(nil))
	assert.False(t, r.structural, "off by default")
	require.NoError(t, r.check(true, false))

	for name, c := range map[string]rankMixtureTail{
		"measured shape":    {structural: true, measuredShape: true},
		"kv wait mean":      {structural: true, kvWaitMean: true},
		"per-request slope": {structural: true, perRequestSlope: true},
	} {
		err := c.check(true, false)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "--"+rankMixtureStructuralFlag, name)
	}
	for name, c := range map[string]rankMixtureTail{
		"alone":   {structural: true},
		"closure": {structural: true, fitP90Closure: true},
		"slowest": {structural: true, slowestPod: true},
	} {
		assert.NoError(t, c.check(true, false), name)
		assert.Error(t, c.check(false, false), "%s without v2", name)
		assert.Error(t, c.check(true, true), "%s on the variant", name)
	}
}

// --rank-mixture-structural-level is off by default, needs v2, and is
// refused with any tail switch that changes or replaces v2's shape (the
// measured shape, the p90 closure, the KV-wait mean, the per-request slope,
// the structural TTFT); with the slowest pod it is taken.
func TestRankMixtureTail_StructuralLevelComposesOnlyWithSlowestPod(t *testing.T) {
	var r rankMixtureTail
	fs := flag.NewFlagSet("backtest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	r.register(fs)
	require.NoError(t, fs.Parse(nil))
	assert.Nil(t, r.structuralLevel, "not given, the API's default holds")
	require.NoError(t, fs.Parse([]string{"--" + rankMixtureStructuralLevelFlag}))
	require.NotNil(t, r.structuralLevel)
	assert.True(t, *r.structuralLevel, "the flag sets it")

	for name, c := range map[string]rankMixtureTail{
		"measured shape":    {structuralLevel: new(true), measuredShape: true},
		"closure":           {structuralLevel: new(true), fitP90Closure: true},
		"kv wait mean":      {structuralLevel: new(true), kvWaitMean: true},
		"per-request slope": {structuralLevel: new(true), perRequestSlope: true},
		"structural":        {structuralLevel: new(true), structural: true},
	} {
		err := c.check(true, false)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "--"+rankMixtureStructuralLevelFlag, name)
	}
	for name, c := range map[string]rankMixtureTail{
		"alone":   {structuralLevel: new(true)},
		"slowest": {structuralLevel: new(true), slowestPod: true},
	} {
		assert.NoError(t, c.check(true, false), name)
		assert.Error(t, c.check(false, false), "%s without v2", name)
		assert.Error(t, c.check(true, true), "%s on the variant", name)
	}
}

// Each tail flag reaches its own request field, and with every flag off the
// request asks for none.
func TestRankMixtureTail_EachFlagReachesItsField(t *testing.T) {
	read := func(req whatifapi.BacktestRequest) [7]bool {
		return [7]bool{req.RankMixtureMeasuredShape, req.RankMixtureFitP90Closure, req.RankMixtureKVWaitMean,
			req.RankMixturePerRequestSlope, req.RankMixtureSlowestPod, req.RankMixtureStructural,
			req.RankMixtureStructuralLevel != nil && *req.RankMixtureStructuralLevel}
	}
	flags := []string{rankMixtureMeasuredShapeFlag, rankMixtureFitP90ClosureFlag, rankMixtureKVWaitMeanFlag,
		rankMixturePerRequestSlopeFlag, rankMixtureSlowestPodFlag, rankMixtureStructuralFlag, rankMixtureStructuralLevelFlag}
	for i := -1; i < len(flags); i++ {
		f := backtestFlags{rankMixtureTTFT: true}
		fs := flag.NewFlagSet("backtest", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		f.rankMixtureTail.register(fs)
		var args []string
		var want [7]bool
		if i >= 0 {
			args, want[i] = []string{"--" + flags[i]}, true
		}
		require.NoError(t, fs.Parse(args))
		var req whatifapi.BacktestRequest
		f.rankMixtureRequest(&req, &whatifapi.Resolved{})
		assert.Equal(t, want, read(req), "%v", args)
		if i != len(flags)-1 {
			assert.Nil(t, req.RankMixtureStructuralLevel, "not given, the level is left to the API's default: %v", args)
		}
	}
}

// The tail switches are v2's: backtest refuses them with the aggregated
// model as with the variant or no model, as a usage error, before any
// recording is read.
func TestBacktest_TailFlagsRefuseTheAggregatedModel(t *testing.T) {
	for _, model := range []string{"--experimental-ttft=v2agg", "--experimental-ttft=v2nl-line"} {
		args := []string{"backtest", "--recording", "r.jsonl.gz", "--fit", "f.jsonl.gz", model, "--" + rankMixtureStructuralLevelFlag}
		err := run(context.Background(), args, io.Discard, io.Discard)
		require.Error(t, err, model)
		assert.Equal(t, 2, exitCode(err), model)
		assert.Contains(t, err.Error(), "change v2's tail", model)
	}
}
