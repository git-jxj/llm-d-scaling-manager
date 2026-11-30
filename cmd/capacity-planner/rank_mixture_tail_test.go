package main

import (
	"flag"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
