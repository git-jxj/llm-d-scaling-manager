package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// withTable sets whatif.ModelByClass to table for the test.
func withTable(t *testing.T, table []whatif.ClassModels) {
	t.Helper()
	was := whatif.ModelByClass
	whatif.ModelByClass = table
	t.Cleanup(func() { whatif.ModelByClass = was })
}

// pdBoth is a table that earns the P/D class both models.
var pdBoth = []whatif.ClassModels{{Axis: whatif.ClassAxisRoles, Value: "pd", TTFT: whatif.QueueRankMixtureNLLine,
	TPOT: whatif.TPOTRenewalLognormal, Evidence: "test"}}

// atReplicasQ32 is at-replicas on the q32 P/D warm-up, as JSON.
func atReplicasQ32(t *testing.T, extra ...string) (whatifapi.ReportResponse, map[string]any) {
	t.Helper()
	out, _ := runCmd(t, slices.Concat([]string{"at-replicas", "--recording", q32Recording, "--ttft", "2s@p90", "-o", "json"}, extra)...)
	var r whatifapi.ReportResponse
	require.NoError(t, json.Unmarshal([]byte(out), &r), out)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	return r, m
}

// With the table empty, at-replicas prices the classic models and says
// why, exactly as with both flags =off: the answer is the same but for the
// reason it gives.
func TestModelByClass_EmptyTableIsClassic(t *testing.T) {
	r, m := atReplicasQ32(t)
	require.NotNil(t, r.Models)
	assert.Equal(t, "R=pd M=unknown A=unknown", r.Models.TTFT.Class)
	assert.Equal(t, "classic: v2nl-line not validated for this class", r.Models.TTFT.Reason)
	assert.Equal(t, "classic: TPOT v2 not validated for this class", r.Models.TPOT.Reason)
	assert.Nil(t, r.TTFTModel)
	assert.Nil(t, r.TPOTModel)

	off, mo := atReplicasQ32(t, "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")
	assert.True(t, off.Models.TTFT.Asked)
	assert.True(t, off.Models.TPOT.Asked)
	delete(m, "models")
	delete(mo, "models")
	assert.Equal(t, mo, m, "the empty table prices what =off prices")
}

// A class the table earns both models is priced with them, the TTFT variant
// with both its modes, as the flags ask them; an explicit flag overrides
// the table.
func TestModelByClass_EarnedModelsAreTheFlagsRecipe(t *testing.T) {
	withTable(t, pdBoth)
	r, _ := atReplicasQ32(t)
	require.NotNil(t, r.Models)
	assert.Equal(t, "v2nl-line, validated for class R=pd (test)", r.Models.TTFT.Reason)
	assert.Equal(t, "TPOT v2, validated for class R=pd (test)", r.Models.TPOT.Reason)
	require.NotNil(t, r.TTFTModel)
	require.NotNil(t, r.TPOTModel)

	asked, _ := atReplicasQ32(t, "--"+experimentalTTFTFlag+"="+experimentalTTFTV2NLLine, "--rank-mixture-kv-hold",
		"--rank-mixture-remainder-spread", "--"+experimentalTPOTFlag+"="+experimentalTPOTV2)
	assert.Equal(t, *asked.TTFTModel, *r.TTFTModel, "the class's TTFT model is the flags' recipe")
	assert.Equal(t, *asked.TPOTModel, *r.TPOTModel, "the class's TPOT model is the flag's")

	off, _ := atReplicasQ32(t, "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")
	assert.Nil(t, off.TTFTModel, "=off overrides the table")
	assert.Nil(t, off.TPOTModel, "=off overrides the table")
	assert.Equal(t, "classic, asked", off.Models.TTFT.Reason)
}

// A model the class earns never removes a figure the classic models
// priced. On the q32 warm-up (a fit window under 12 h) the TTFT variant
// abstains, so every TTFT figure is the classic one; the TPOT distribution
// prices the percentiles, so only TPOT figures may move, and none is
// dropped.
func TestModelByClass_NeverRemovesAClassicFigure(t *testing.T) {
	_, classic := atReplicasQ32(t, "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")
	withTable(t, pdBoth)
	r, earned := atReplicasQ32(t)
	require.NotNil(t, r.TTFTModel)
	require.NotEmpty(t, r.TTFTModel.Abstained, "the variant abstains on the warm-up")
	var problems []string
	keptAll(&problems, "", classic, earned)
	assert.Empty(t, problems)
}

// modelKeys are the keys that name or note the models: the earned answer
// adds or rewords them by design.
var modelKeys = map[string]bool{"models": true, "ttftModel": true, "tpotModel": true, "assumed": true, "notes": true,
	"flags": true, "label": true, "notValidated": true}

// keptAll records in problems every figure of a that b drops, and every
// TTFT number b moves.
func keptAll(problems *[]string, path string, a, b any) {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			*problems = append(*problems, path+": not an object")
			return
		}
		for k, x := range av {
			if modelKeys[k] || x == nil {
				continue
			}
			y, ok := bv[k]
			if !ok || y == nil {
				*problems = append(*problems, path+"."+k+": removed")
				continue
			}
			keptAll(problems, path+"."+k, x, y)
		}
	case []any:
		bv, ok := b.([]any)
		if !ok || len(bv) < len(av) {
			*problems = append(*problems, path+": fewer entries")
			return
		}
		for i := range av {
			keptAll(problems, fmt.Sprintf("%s[%d]", path, i), av[i], bv[i])
		}
	case float64:
		p := strings.ToLower(path)
		if strings.Contains(p, "ttft") && !strings.Contains(p, "tpot") && b != a {
			*problems = append(*problems, fmt.Sprintf("%s: TTFT moved %v -> %v", path, a, b))
		}
	}
}
