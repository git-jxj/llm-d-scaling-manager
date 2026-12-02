package whatifapi

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plan's stated prefix hit (traffic.mix.prefixHitRate) reaches the fleet
// it prices as Knobs.PrefixHit, stated and not read, and the scenario says
// it was stated.
func TestPlanStatesAPrefixHit(t *testing.T) {
	var mu sync.Mutex
	var hits []*float64
	r := &stubResolver{onFleet: func(k Knobs) {
		mu.Lock()
		defer mu.Unlock()
		hits = append(hits, k.PrefixHit)
		assert.False(t, k.PrefixHitRead, "a stated hit is not read from the source")
	}}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	out, body := plan(t, h, PlanRequest{InputsID: id, Traffic: &Traffic{Mix: &Mix{PrefixHitRate: f64(0.7)}}})
	require.NotEmpty(t, hits)
	for _, hit := range hits {
		require.NotNil(t, hit, "%s", body)
		assert.InDelta(t, 0.7, *hit, 1e-12)
	}
	require.NotNil(t, out.Scenario.Mix.PrefixHitRate, "%s", body)
	assert.InDelta(t, 0.7, *out.Scenario.Mix.PrefixHitRate, 1e-12)
	var raw struct {
		Scenario struct {
			Mix json.RawMessage `json:"mix"`
		} `json:"scenario"`
	}
	require.NoError(t, json.Unmarshal(body, &raw))
	assert.JSONEq(t, `{"prefixHitRate":0.7}`, string(raw.Scenario.Mix), "a hit alone is a stated mix, not observed")

	// With no hit stated the fleet reads the source's.
	mu.Lock()
	hits = nil
	mu.Unlock()
	plan(t, h, PlanRequest{InputsID: id, Traffic: &Traffic{Mix: &Mix{OutputTokens: 300}}})
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, hits)
	for _, hit := range hits {
		assert.Nil(t, hit)
	}
}

// A size takes the stated hit as a plan does.
func TestSizeStatesAPrefixHit(t *testing.T) {
	var mu sync.Mutex
	seen := false
	r := &stubResolver{onFleet: func(k Knobs) {
		mu.Lock()
		defer mu.Unlock()
		if k.PrefixHit != nil && *k.PrefixHit == 0.25 {
			seen = true
		}
	}}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	code, body := post(t, h, "/v1/size", SizeRequest{InputsID: id,
		Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}, Mix: &Mix{PrefixHitRate: f64(0.25)}}})
	require.Equal(t, http.StatusOK, code, "%s", body)
	assert.True(t, seen, "the size priced no fleet at the stated hit")
}

// A hit outside [0, 1) is refused as an input error, naming the field.
func TestPlanRefusesAHitOutOfRange(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{}, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	for _, x := range []float64{-0.1, 1, 1.5} {
		code, body := post(t, h, "/v1/plan", PlanRequest{InputsID: id, Traffic: &Traffic{Mix: &Mix{PrefixHitRate: f64(x)}}})
		assert.Equal(t, http.StatusBadRequest, code, "hit %g: %s", x, body)
		assert.Contains(t, string(body), "traffic.mix.prefixHitRate", "hit %g", x)
	}
	code, body := post(t, h, "/v1/plan", PlanRequest{InputsID: id, Traffic: &Traffic{Mix: &Mix{PrefixHitRate: f64(0)}}})
	assert.Equal(t, http.StatusOK, code, "a hit of 0 is a hit stated: %s", body)
}

// The mix reads a hit back from its JSON, alone or beside the lengths.
func TestMixReadsAPrefixHit(t *testing.T) {
	var m Mix
	require.NoError(t, json.Unmarshal([]byte(`{"promptTokens":2000,"prefixHitRate":0.4}`), &m))
	require.NotNil(t, m.PrefixHitRate)
	assert.InDelta(t, 0.4, *m.PrefixHitRate, 1e-12)
	assert.True(t, m.stated())
	b, err := json.Marshal(m)
	require.NoError(t, err)
	assert.JSONEq(t, `{"promptTokens":2000,"prefixHitRate":0.4}`, string(b))
	b, err = json.Marshal(Mix{})
	require.NoError(t, err)
	assert.Equal(t, `"observed"`, string(b))
}
