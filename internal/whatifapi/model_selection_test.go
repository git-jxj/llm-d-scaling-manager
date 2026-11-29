package whatifapi

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// inputsOver is an inputs document of a P/D fleet whose resolver read its
// class over a window of span.
func inputsOver(span time.Duration) *InputsResponse {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	return &InputsResponse{
		Fleet: FleetInfo{Prefill: &RoleInfo{Variant: "p", Replicas: 2}, Decode: RoleInfo{Variant: "d", Replicas: 4}},
		ClassSignals: &whatif.ClassSignals{PrefillRole: true, DecodeRole: domain.RoleDecode, PrefillPods: 2, DecodePods: 4,
			From: from, To: from.Add(span)},
	}
}

// The provisional entry reaches the answer: a P/D fleet read over 24 h is
// priced with v2 and TPOT v2, and models names each as provisional with its
// reason, as the API sends it; a P/D fleet on a 3 h lab window is classic.
func TestSelectModelsFor_TheProvisionalEntryReachesTheAnswer(t *testing.T) {
	day := SelectModelsFor(ClassOfInputs(inputsOver(24*time.Hour)), "", "")
	b, err := json.Marshal(day)
	require.NoError(t, err)
	var wire struct {
		TTFT, TPOT struct {
			Model, Class, Reason string
			Provisional          bool
		}
	}
	require.NoError(t, json.Unmarshal(b, &wire))
	assert.Equal(t, string(whatif.QueueRankMixture), wire.TTFT.Model)
	assert.Equal(t, whatif.TPOTRenewalLognormal, wire.TPOT.Model)
	assert.Contains(t, wire.TTFT.Class, "R=pd")
	assert.Contains(t, wire.TTFT.Class, "L=long")
	for _, s := range []string{wire.TTFT.Reason, wire.TPOT.Reason} {
		assert.Contains(t, s, "for class cell R=pd,L=long (provisional: DEV evidence, not a scored verdict (A4.1 part 1:")
	}
	assert.True(t, wire.TTFT.Provisional)
	assert.True(t, wire.TPOT.Provisional)

	req := InputsRequest{}
	require.True(t, byClass(&req, day))
	assert.Equal(t, string(whatif.QueueRankMixture), req.TTFTModel)
	assert.False(t, req.RankMixtureKVHold || req.RankMixtureRemainderSpread, "v2 as shipped: the variant's modes are not set")
	assert.Equal(t, whatif.TPOTRenewalLognormal, req.TPOTModel)

	lab := SelectModelsFor(ClassOfInputs(inputsOver(3*time.Hour)), "", "")
	assert.Empty(t, lab.TTFT.Model)
	assert.Empty(t, lab.TPOT.Model)
	assert.False(t, lab.TTFT.Provisional || lab.TPOT.Provisional)
	assert.Contains(t, lab.TTFT.Class, "L=short")

	// An answer shows the block only where a latency chose a model, and
	// shows it as priced: a model that abstained still shows it.
	assert.True(t, day.Chose())
	assert.False(t, lab.Chose())
	assert.Nil(t, lab.Shown(lab), "the lab window is the answer before the table: no models block")
	priced := day.Priced("too short", "")
	require.NotNil(t, day.Shown(priced))
	assert.Equal(t, priced, *day.Shown(priced))
	off := SelectModelsFor(ClassOfInputs(inputsOver(24*time.Hour)), whatif.ModelOff, whatif.ModelOff)
	assert.Nil(t, off.Shown(off), "off on both: no models block")
}
