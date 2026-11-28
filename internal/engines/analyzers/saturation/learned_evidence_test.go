package saturation

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The evidence document is plain values and their clocks: an empty one is
// "{}", and a full one comes back as it went out. Nothing writes it yet, and
// the snapshot holds none of it (TestLearnedEvidence_IsNotInTheSnapshot).
func TestLearnedEvidence_RoundTrips(t *testing.T) {
	empty, err := json.Marshal(LearnedEvidence{})
	require.NoError(t, err)
	assert.JSONEq(t, "{}", string(empty))

	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	in := LearnedEvidence{
		ITL: map[string]ITLEvidence{"ns|m|dec": {Args: "a1",
			Readings: []ITLReading{{At: at, K: 0.5, ITLSec: 0.02, Settling: true}, {At: at.Add(time.Minute), K: 0.6, ITLSec: 0.022, PerToken: true}}}},
		BelowBand:     map[string][]BelowBandReading{"ns|m|dec": {{At: at, K: 0.1, ITLSec: 0.012, Running: 3}}},
		K2:            map[string]K2Evidence{"k2key": {Readings: []K2Reading{{At: at, Tokens: 300000}}, Held: &K2Reading{At: at, Tokens: 310000}, Args: "a1"}},
		Exposure:      map[string][]ExposureReading{"k2key": {{From: at, To: at.Add(5 * time.Minute), Fill: 0.7}}},
		Mu:            map[string][]MuReading{"tkey": {{At: at, Mu: 4.5}}},
		PrefillShares: map[string][]ShareReading{"ns/m/pre": {{At: at, Pods: 3, Share: 1.2}}},
		Config:        map[string]string{"ns/dec": "c"},
		Args:          map[string]string{"ns/dec": "a1"},
		VariantSeenAt: map[string]time.Time{"ns|m|dec": at},
	}
	raw, err := json.Marshal(in)
	require.NoError(t, err)
	var out LearnedEvidence
	require.NoError(t, json.Unmarshal(raw, &out))
	assert.Equal(t, in, out)
	assert.Equal(t, "v2", LearnedEvidenceVersion)
}

// The snapshot's estimates and the evidence are two documents: no field of
// the snapshot is an evidence type, so the snapshot a controller writes
// today is what it wrote before the types existed.
func TestLearnedEvidence_IsNotInTheSnapshot(t *testing.T) {
	evidence := map[reflect.Type]bool{}
	for _, v := range []any{LearnedEvidence{}, ITLEvidence{}, ITLReading{}, BelowBandReading{}, K2Evidence{},
		K2Reading{}, ExposureReading{}, MuReading{}, ShareReading{}} {
		evidence[reflect.TypeOf(v)] = true
	}
	st := reflect.TypeOf(LearnedState{})
	for i := range st.NumField() {
		f := st.Field(i).Type
		for f.Kind() == reflect.Map || f.Kind() == reflect.Slice || f.Kind() == reflect.Pointer {
			f = f.Elem()
		}
		assert.False(t, evidence[f], "LearnedState.%s holds evidence", st.Field(i).Name)
	}
}
