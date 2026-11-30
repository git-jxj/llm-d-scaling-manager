package main

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// tpotParityRecording is the recording at path, unzipped.
func tpotParityRecording(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	b, err := gunzipped(raw)
	require.NoError(t, err)
	return b
}

// The controller's TPOT mean is the planner's (issue
// llm-d-incubation/llm-d-scaling-manager#169, item 3). On the committed
// recordings, the slo analyzer replayed with the planner's switches
// (learnreplay.PlannerSwitches, slo.SwitchTPOTBelowBand on) keeps the
// readings below the band by the planner's admission (itl.BelowBandKeeper)
// and reads the same floor below the band, the floor kept by sequence count
// included, as the planner's replay states for its decode (whatif.BelowBand,
// byte for byte); and the mean either side reads with it
// (whatif.Decode.MeanTPOT) is the planner's own, at every fill, the one its
// replicas-to-slo answer prices included. Everything of the decode but its
// floor below the band is held equal, the planner's on both sides: the
// line, the band, the capacity, the KV per request and the replica cap the
// floor by count reads its count from, and the arrival burst SeenFill reads
// (the controller's decodeOf sets none, so it reads the fill as it is).
// Each side fits its own line (the slo tracker, saturation's under the
// planner's refit) and reads its own capacity and shape, separate rows of
// the parity audit, so the mean compared is the reader and the evidence
// that hold it up, not the line.
//
// Negative controls: with the switch off, as the controller's constructor
// has it, the analyzer keeps no reading and the mean it publishes is the
// line at the fill (itl.Model.ITLAt), which on the B-on golden reads under
// the planner's mean below the band; and with the decode rows' ITL raised
// 10% on the controller side alone, the floor it reads differs from the
// planner's, so the comparison reads the inputs and not only the code.
func TestTPOTMeanParity_TheControllerReadsThePlannersMean(t *testing.T) {
	ctx := context.Background()
	recipe := learnreplay.PlannerSwitches()[learnreplay.PackageSLO]
	require.True(t, recipe[slo.SwitchTPOTBelowBand], "the planner's replay runs the shared mean")
	for name, path := range map[string]string{"ttft-staircase-b-on": stairBOn, "ols-sweep": olsSweep, "q32-warmup": q32Recording} {
		t.Run(name, func(t *testing.T) {
			rec := tpotParityRecording(t, path)
			st, err := learnreplay.StateAt(ctx, rec, learnreplay.Options{}, learnreplay.StateQuery{})
			require.NoError(t, err)
			// The controller keeps the readings under its policy's band
			// bottom, the planner's replay under its line's, which the
			// adaptive floor may lower (saturation.SwitchITLAdaptiveBandFloor):
			// on these recordings it adapted none, so both read the policy's.
			require.Zero(t, st.ITLBandFloor, "no adapted band floor")
			f := answerFlags{model: st.ModelID, cycle: "last", window: captureFlags{}, set: map[string]bool{}}
			priced, err := f.decodeVariants(st)
			require.NoError(t, err)
			require.NotEmpty(t, priced)

			got, err := learnreplay.TPOTBelowBandAt(ctx, learnreplay.BytesSource(rec), learnreplay.StateQuery{}, recipe, nil)
			require.NoError(t, err)
			for _, pv := range priced {
				v := pv.state.Variant
				planner := pv.decode
				require.Contains(t, got, v, "the controller reads a floor for every generating variant")
				assert.Equal(t, planner.BelowBand, got[v], "%s: the floor below the band, byte for byte", v)
				t.Logf("%s: planner %+v, controller %+v", v, planner.BelowBand, got[v])

				controller := planner
				controller.BelowBand = got[v]
				for i := 0; i <= 40; i++ {
					k := float64(i) / 40 * planner.Band.Hi
					assert.Equal(t, planner.MeanTPOT(k), controller.MeanTPOT(k), "%s: the mean at fill %g", v, k)
				}
				if a, ok := whatif.SLOAtReplicas(planner, whatif.ReplicasQuery{Headroom: 0.7}).MeanTPOT.(whatif.Answer); ok {
					assert.Equal(t, a.Value, controller.MeanTPOT(a.Basis.Fill), "%s: the planner's answer's mean", v)
					t.Logf("%s: replicas-to-slo mean %.9g s at fill %.6g", v, a.Value, a.Basis.Fill)
				}
			}
		})
	}

	// The negative control, on the golden that reads a floor below the band.
	rec := tpotParityRecording(t, stairBOn)
	st, err := learnreplay.StateAt(ctx, rec, learnreplay.Options{}, learnreplay.StateQuery{})
	require.NoError(t, err)
	f := answerFlags{model: st.ModelID, cycle: "last", window: captureFlags{}, set: map[string]bool{}}
	priced, err := f.decodeVariants(st)
	require.NoError(t, err)
	var planner whatif.Decode
	for _, pv := range priced {
		if domain.CanonicalRole(pv.state.Role) == domain.RoleDecode {
			planner = pv.decode
		}
	}
	require.Positive(t, planner.BelowBand.LeastITL, "the golden reads a floor below the band")
	off, err := learnreplay.TPOTBelowBandAt(ctx, learnreplay.BytesSource(rec), learnreplay.StateQuery{}, nil, nil)
	require.NoError(t, err)
	assert.Nil(t, off, "off from the constructor: no reading kept")
	k := planner.Band.Lo / 4
	assert.NotEqual(t, planner.MeanTPOT(k), planner.Line.ITLAt(k), "off, the controller's mean is the line at the fill")
	assert.Less(t, planner.Line.ITLAt(k), planner.MeanTPOT(k), "the line reads under the floor below the band")
	t.Logf("fill %.4g: planner mean %.9g s, controller off %.9g s", k, planner.MeanTPOT(k), planner.Line.ITLAt(k))

	raised, err := learnreplay.TPOTBelowBandAt(ctx, learnreplay.BytesSource(rec), learnreplay.StateQuery{},
		learnreplay.PlannerSwitches()[learnreplay.PackageSLO], func(in *domain.AnalyzerInput) {
			for i := range in.ReplicaMetrics {
				in.ReplicaMetrics[i].AvgITL *= 1.1
			}
		})
	require.NoError(t, err)
	var decodeVariant string
	for _, pv := range priced {
		if domain.CanonicalRole(pv.state.Role) == domain.RoleDecode {
			decodeVariant = pv.state.Variant
		}
	}
	assert.NotEqual(t, planner.BelowBand, raised[decodeVariant], "an input moved on the controller side alone moves the floor")
}
