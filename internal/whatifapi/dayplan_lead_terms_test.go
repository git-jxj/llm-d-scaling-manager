package whatifapi

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue llm-d-incubation/llm-d-scaling-manager#556: a lead from the source's start is the detection delay,
// plus the p90 of the starts (never under the start sized on), plus the
// warm-up, where the source read those terms (RoleInfo.StartLead).

func TestDayPlanLead_TermsAddDetectionP90AndWarmUp(t *testing.T) {
	start, p90 := 70.0, 141.0
	role := &RoleInfo{StartSeconds: &start, StartLead: &StartLeadInfo{DetectionSeconds: 15, StartP90Seconds: &p90, WarmUpSeconds: 60}}
	l := leadOf(RoleLead{}, role)
	assert.Equal(t, LeadLearned, l.Source)
	assert.InDelta(t, 15+141+60, l.Seconds, 1e-12)
	assert.Equal(t, &LeadTerms{DetectionSeconds: 15, StartSeconds: 141, StartStatistic: leadStartP90, WarmUpSeconds: 60}, l.Terms)
	assert.Equal(t, "216 s: 15 s to detect, 141 s to start (the p90 of the starts learned), 60 s before its readings count", leadWords(l))

	// A p90 under the start sized on (an EWMA moved up by the last starts)
	// does not shorten the lead.
	low := 50.0
	role.StartLead.StartP90Seconds = &low
	l = leadOf(RoleLead{}, role)
	assert.InDelta(t, 15+70+60, l.Seconds, 1e-12)
	assert.Equal(t, leadStartEstimate, l.Terms.StartStatistic)

	// A seeded start, none admitted: the seed between the two terms.
	role.StartLead.StartP90Seconds, role.StartSeeded = nil, true
	l = leadOf(RoleLead{}, role)
	assert.Equal(t, LeadSeeded, l.Source)
	assert.InDelta(t, 15+70+60, l.Seconds, 1e-12)

	// An asked lead is the caller's whole lead.
	asked := RoleLead{Seconds: 30, Source: LeadFromRequest}
	assert.Equal(t, asked, leadOf(asked, role))

	// Through a plan: the inputs' decode start with its terms.
	res, err := (&stubResolver{}).Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	res.Inputs.Fleet.Decode.StartSeconds = ptr(67.5)
	res.Inputs.Fleet.Decode.StartLead = &StartLeadInfo{DetectionSeconds: 15, StartP90Seconds: ptr(100.0), WarmUpSeconds: 60}
	res.Series = shaped(time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC), 2, 1000)
	p, err := DayPlan(t.Context(), res, DayPlanRequest{}, "schema-v3")
	require.NoError(t, err)
	require.NotNil(t, p.Lead)
	assert.InDelta(t, 175, p.Lead.Decode.Seconds, 1e-12)
	assert.Contains(t, p.Notes[0], "decode 175 s: 15 s to detect, 100 s to start (the p90 of the starts learned), 60 s before its readings count")
}

// The negative control: with no terms read (the switch off), the lead is
// the start alone, as before, and its words and JSON carry no terms.
func TestDayPlanLead_NoTermsIsTheStartAlone(t *testing.T) {
	start := 70.0
	l := leadOf(RoleLead{}, &RoleInfo{StartSeconds: &start})
	assert.Equal(t, RoleLead{Seconds: 70, Source: LeadLearned}, l)
	assert.Equal(t, "70 s learned", leadWords(l))
	l = leadOf(RoleLead{}, &RoleInfo{StartSeconds: &start, StartSeeded: true})
	assert.Equal(t, "70 s, a ScaledObject's seed", leadWords(l))
	// No start learned: none, whatever the terms.
	l = leadOf(RoleLead{}, &RoleInfo{StartLead: &StartLeadInfo{DetectionSeconds: 15, WarmUpSeconds: 60}})
	assert.Equal(t, RoleLead{Source: LeadNone}, l)
}

// A term that is not positive, NaN included, adds nothing: Go's max(NaN,
// 0) is NaN, which no JSON carries.
func TestDayPlanLead_ANaNTermIsZero(t *testing.T) {
	start := 70.0
	terms := leadTermsOf(start, &StartLeadInfo{DetectionSeconds: math.NaN(), WarmUpSeconds: -1})
	assert.Equal(t, &LeadTerms{StartSeconds: 70, StartStatistic: leadStartEstimate}, terms)
}
