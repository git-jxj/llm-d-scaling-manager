package whatifapi

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The aggregated TPOT line reads the aggregated model's fit: without it, and
// with an axis it does not name, it is the caller's error.
func TestBacktest_AggTPOTLineNeedsTheAggregatedModel(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 480)
	test := btEntryMixture(t, r, "test", 1)
	for _, m := range []string{"", string(whatif.QueueRankMixture), string(whatif.QueueRankMixtureNLLine)} {
		_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: m, PrefillSlots: 4, AggTPOTLine: "fill"}, time.Time{}, "")
		require.Error(t, err, m)
		assert.True(t, IsInputError(err), m)
		assert.Contains(t, err.Error(), "aggTPOTLine", m)
	}
	_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), PrefillSlots: 4,
		AggTPOTLine: "both"}, time.Time{}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown aggregated TPOT line")
}

// On an aggregated fleet the line is fitted beside the aggregated model and
// reported; every judged step carries its check, and a mean it prices is
// flagged as the line's. Off, the answer carries no trace of it (the negative
// control).
func TestBacktest_AggTPOTLinePricesTheRefusedMean(t *testing.T) {
	r := &stubResolver{}
	under := func(k int) (float64, float64) { x := 280 * 0.6 * (0.25 + 0.75*float64(k%11)/10); return x, x }
	fs, fl, fc := aggCycles(t, 720, btT0.Add(-24*time.Hour), under)
	fit := btEntry(t, r, "fit", fs, fl, btConfig("H100"))
	fit.mixture, fit.doc.Source.Cycle = fc, 0
	ts, tl, tc := aggCycles(t, 240, btT0, under)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = tc
	fit.doc.Fleet.Prefill, test.doc.Fleet.Prefill = nil, nil
	req := BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureMinFitWindow: "2h"}

	off := btRun(t, fit, test, req)
	assert.Nil(t, off.AggTPOTLine)
	for _, s := range off.Steps {
		assert.Nil(t, s.AggTPOT)
	}

	req.AggTPOTLine = "fill"
	on := btRun(t, fit, test, req)
	require.NotNil(t, on.AggTPOTLine)
	assert.Equal(t, whatif.AggTPOTFill, on.AggTPOTLine.Asked)
	assert.NotEqual(t, off.BacktestID, on.BacktestID)
	checked, priced := 0, 0
	for i, s := range on.Steps {
		if s.Excluded != "" {
			continue
		}
		require.NotNil(t, s.AggTPOT, "step %d", i)
		checked++
		if s.AggTPOT.Kept || s.AggTPOT.Refused != "" {
			continue
		}
		mean := s.TPOT[slices.Index(backtestStats, 0)]
		require.NotNil(t, mean.Predicted.Value, "step %d", i)
		assert.Contains(t, mean.Predicted.Flags, string(whatif.AggregatedTPOTLine), "step %d", i)
		priced++
	}
	assert.Positive(t, checked)
	t.Logf("judged %d, priced by the line %d, line %+v", checked, priced, *on.AggTPOTLine)
}
