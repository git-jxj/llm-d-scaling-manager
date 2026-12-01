package whatifapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The structural level is the aggregated model's: with v2, its variant or no
// model, and with a value it does not name, it is the caller's error.
func TestBacktest_AggStructuralIsTheAggregatedModels(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 480)
	test := btEntryMixture(t, r, "test", 1)
	for _, m := range []string{"", string(whatif.QueueRankMixture), string(whatif.QueueRankMixtureNLLine)} {
		_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: m, PrefillSlots: 4, RankMixtureAggStructural: "on"},
			time.Time{}, "")
		require.Error(t, err, m)
		assert.True(t, IsInputError(err), m)
		assert.Contains(t, err.Error(), "rankMixtureAggStructural", m)
	}
	_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), PrefillSlots: 4,
		RankMixtureAggStructural: "yes"}, time.Time{}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown structural level")
}

// Off ("" or "off") asks for nothing: the switches carry no level.
func TestRankMixtureSwitches_AggStructuralOffByDefault(t *testing.T) {
	for _, s := range []string{"", "off"} {
		sw := rankMixtureSwitchesOf(BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureAggStructural: s})
		assert.Equal(t, whatif.AggStructuralOff, sw.shared().AggStructural, s)
	}
	sw := rankMixtureSwitchesOf(BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureAggStructural: "load"})
	assert.Equal(t, whatif.AggStructuralLoad, sw.shared().AggStructural)
}

// "spread" reaches the switches as the spread mode.
func TestRankMixtureSwitches_AggStructuralSpread(t *testing.T) {
	sw := rankMixtureSwitchesOf(BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureAggStructural: "spread"})
	assert.Equal(t, whatif.AggStructuralSpread, sw.shared().AggStructural)
}
