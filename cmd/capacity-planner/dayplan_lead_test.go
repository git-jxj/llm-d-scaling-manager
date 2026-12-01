package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
)

// --lead is one duration for both roles, or role=duration pairs; anything
// else is a usage error.
func TestLeadFlag(t *testing.T) {
	l, err := leadOf("")
	require.NoError(t, err)
	assert.Nil(t, l)
	l, err = leadOf("90s")
	require.NoError(t, err)
	assert.Equal(t, 90.0, *l.Prefill)
	assert.Equal(t, 90.0, *l.Decode)
	l, err = leadOf("prefill=3m,decode=90s")
	require.NoError(t, err)
	assert.Equal(t, 180.0, *l.Prefill)
	assert.Equal(t, 90.0, *l.Decode)
	l, err = leadOf("decode=0s")
	require.NoError(t, err)
	assert.Nil(t, l.Prefill)
	assert.Equal(t, 0.0, *l.Decode)
	for _, bad := range []string{"90", "-1s", "prefill=1m,prefill=2m", "both=1m", "decode="} {
		_, err := leadOf(bad)
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "--lead", bad)
	}
}

// The lead's p90 comes from the role its start does (startRole): a role
// with its own start and no kept starts takes no p90, not the aggregated
// role's, which leadTermsOf would compare with a start it did not come
// from. A role that reads the aggregated start reads the aggregated p90.
func TestRoleStartLead_TheP90IsTheStartsRole(t *testing.T) {
	lead := &learnreplay.StartLead{DetectionSeconds: 15, WarmUpSeconds: 60,
		RoleStartQuantileSeconds: map[string]float64{domain.RoleBoth: 300}}
	own := &learnreplay.State{RoleStartSeconds: map[string]float64{domain.RoleDecode: 70, domain.RoleBoth: 200},
		StartLead: lead}
	s, _ := roleStart(own, domain.RoleDecode)
	require.NotNil(t, s)
	assert.Equal(t, 70.0, *s)
	l := roleStartLead(own, domain.RoleDecode)
	require.NotNil(t, l)
	assert.Nil(t, l.StartP90Seconds, "the aggregated role's p90 beside decode's own start")
	assert.Equal(t, 15.0, l.DetectionSeconds)
	assert.Equal(t, 60.0, l.WarmUpSeconds)

	both := &learnreplay.State{RoleStartSeconds: map[string]float64{domain.RoleBoth: 200}, StartLead: lead}
	s, _ = roleStart(both, domain.RoleDecode)
	require.NotNil(t, s)
	assert.Equal(t, 200.0, *s)
	l = roleStartLead(both, domain.RoleDecode)
	require.NotNil(t, l.StartP90Seconds)
	assert.Equal(t, 300.0, *l.StartP90Seconds)

	assert.Nil(t, roleStartLead(&learnreplay.State{}, domain.RoleDecode), "no terms read")
}
