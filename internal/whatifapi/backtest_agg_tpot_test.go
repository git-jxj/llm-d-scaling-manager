package whatifapi

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// An axis the line does not name is the caller's error.
func TestBacktest_AggTPOTLineRefusesAnUnknownAxis(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 480)
	test := btEntryMixture(t, r, "test", 1)
	_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), PrefillSlots: 4,
		AggTPOTLine: "both"}, time.Time{}, "")
	require.Error(t, err)
	assert.True(t, IsInputError(err))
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
	req := BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureMinFitWindow: "2h", AggTPOTLine: "off"}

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

// aggFixture is the aggregated backtest's fit and test entries.
func aggFixture(t *testing.T) (*inputsEntry, *inputsEntry) {
	t.Helper()
	r := &stubResolver{}
	under := func(k int) (float64, float64) { x := 280 * 0.6 * (0.25 + 0.75*float64(k%11)/10); return x, x }
	fs, fl, fc := aggCycles(t, 720, btT0.Add(-24*time.Hour), under)
	fit := btEntry(t, r, "fit", fs, fl, btConfig("H100"))
	fit.mixture, fit.doc.Source.Cycle = fc, 0
	ts, tl, tc := aggCycles(t, 240, btT0, under)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = tc
	fit.doc.Fleet.Prefill, test.doc.Fleet.Prefill = nil, nil
	return fit, test
}

// linePriced is the steps whose mean TPOT the aggregated line priced.
func linePriced(out *BacktestResponse) int {
	n := 0
	for _, s := range out.Steps {
		if s.AggTPOT != nil && !s.AggTPOT.Kept && s.AggTPOT.Refused == "" {
			n++
		}
	}
	return n
}

// defaultReq is the request the server's class table makes of req for the
// fit and test entries (SelectModelsFor, applyTPOTSelection), as backtest
// does with no model asked.
func defaultReq(fit, test *inputsEntry, req BacktestRequest) (BacktestRequest, ModelSelections) {
	sel := SelectModelsForBacktest(ClassOfBacktest(&fit.doc, &test.doc, true), "", "")
	applyTPOTSelection(&req, sel.TPOT)
	return req, sel
}

// The class table's default for an aggregated fleet (R=agg, provisional)
// prices the mean TPOT from the aggregated line with no model asked and the
// TTFT classic; the negative control is the same backtest with the table
// holding no R=agg entry (no line, as before the entry), and one that turns
// the line off.
func TestBacktest_AggregatedClassDefaultsToTheAggTPOTLine(t *testing.T) {
	fit, test := aggFixture(t)
	req, sel := defaultReq(fit, test, BacktestRequest{})
	assert.True(t, sel.TPOT.Provisional)
	assert.Equal(t, whatif.AggTPOTSelect, sel.TPOT.AggLine)
	assert.Equal(t, whatif.TPOTRenewalLognormal, req.TPOTModel)
	assert.Empty(t, sel.TTFT.Model, "the TTFT stays classic")
	def := btRun(t, fit, test, req)
	require.NotNil(t, def.AggTPOTLine, "the table's default fits the line")
	assert.Equal(t, whatif.AggTPOTSelect, def.AggTPOTLine.Asked)
	assert.Nil(t, def.RankMixture, "the TTFT stays classic")
	assert.Positive(t, linePriced(def))

	req, _ = defaultReq(fit, test, BacktestRequest{AggTPOTLine: "off"})
	off := btRun(t, fit, test, req)
	assert.Nil(t, off.AggTPOTLine)
	assert.Zero(t, linePriced(off))

	saved := whatif.ModelByClass
	t.Cleanup(func() { whatif.ModelByClass = saved })
	var noAgg []whatif.ClassModels
	for _, e := range saved {
		if e.TPOTAggLine == whatif.AggTPOTOff {
			noAgg = append(noAgg, e)
		}
	}
	require.Len(t, noAgg, len(saved)-1)
	whatif.ModelByClass = noAgg
	req, sel = defaultReq(fit, test, BacktestRequest{})
	assert.Empty(t, sel.TPOT.Model)
	before := btRun(t, fit, test, req)
	assert.Nil(t, before.AggTPOTLine, "without the R=agg entry nothing fits the line")
	assert.Zero(t, linePriced(before))
}
