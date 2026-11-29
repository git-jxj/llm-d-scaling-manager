package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The table is empty until the A4 study's per-class verdicts fill it: every
// class is priced with the classic models.
func TestModelByClass_EmptyUntilVerdicts(t *testing.T) {
	assert.Empty(t, ModelByClass, "an entry is added only from an A4 per-class verdict, citing it")
	ttft, tpot := SelectModels(ClassOf(true, "dense", "full"), "", "", ModelByClass)
	assert.Empty(t, ttft.Model)
	assert.Empty(t, tpot.Model)
	assert.Equal(t, "classic: v2nl-line not validated for this class", ttft.Reason)
	assert.Equal(t, "classic: TPOT v2 not validated for this class", tpot.Reason)
}

// An entry prices its class with its models, column by column; another
// class stays classic; an asked model, =off included, overrides the table.
func TestSelectModels_ByClassAndAsked(t *testing.T) {
	table := []ClassModels{
		{Axis: ClassAxisMoE, Value: "moe-ep", TPOT: TPOTRenewalLognormal, Evidence: "A4 cell M=moe-ep"},
		{Axis: ClassAxisRoles, Value: "pd", TTFT: QueueRankMixtureNLLine},
	}
	pd := ClassOf(true, "moe-expert-parallel", "mla")
	assert.Equal(t, "R=pd M=moe-ep A=mla", pd.String())
	ttft, tpot := SelectModels(pd, "", "", table)
	assert.Equal(t, string(QueueRankMixtureNLLine), ttft.Model)
	assert.Equal(t, "v2nl-line, validated for class R=pd", ttft.Reason)
	assert.False(t, ttft.Asked)
	assert.Equal(t, TPOTRenewalLognormal, tpot.Model)
	assert.Equal(t, "TPOT v2, validated for class M=moe-ep (A4 cell M=moe-ep)", tpot.Reason)

	agg := ClassOf(false, "", "")
	assert.Equal(t, "R=agg M=unknown A=unknown", agg.String())
	ttft, tpot = SelectModels(agg, "", "", table)
	assert.Empty(t, ttft.Model)
	assert.Empty(t, tpot.Model)

	ttft, tpot = SelectModels(pd, "off", string(TPOTPerLengthMixture), table)
	assert.True(t, ttft.Asked)
	assert.Empty(t, ttft.Model)
	assert.Equal(t, "classic, asked", ttft.Reason)
	assert.True(t, tpot.Asked)
	assert.Equal(t, TPOTPerLengthMixture, tpot.Model)
}
