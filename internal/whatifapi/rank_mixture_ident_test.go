package whatifapi

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// identCount is the TTFT figures the model priced in out, and those of them
// carrying flag.
func identCount(out *BacktestResponse, flag whatif.Flag) (priced, flagged int) {
	for _, st := range out.Steps {
		for _, p := range st.TTFT {
			if slices.Contains(p.Predicted.Flags, string(whatif.RankMixtureTTFT)) && p.Predicted.Value != nil {
				priced++
				if slices.Contains(p.Predicted.Flags, string(flag)) {
					flagged++
				}
			}
		}
	}
	return priced, flagged
}

// On a 2 h fit window v2 abstains at the default for the uncalibrated
// spread; with RankMixtureIdentSpread it fits the spread on the window,
// does not abstain for it, says the window is short, and flags every TTFT
// it prices RankMixtureShortFitWindow.
func TestBacktest_IdentSpreadPricesAShortWindow(t *testing.T) {
	r := &stubResolver{}
	short := rmFit(t, r, 480)
	ts, tl := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = btMixture(ts)
	def := btRun(t, short, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4})
	require.NotNil(t, def.RankMixture)
	assert.Contains(t, def.RankMixture.Abstained, "spread not calibrated")
	assert.False(t, def.RankMixture.IdentSpread)
	assert.Zero(t, def.RankMixture.FitTopRate)

	out := btRun(t, short, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4, RankMixtureIdentSpread: true})
	rm := out.RankMixture
	require.NotNil(t, rm)
	assert.Empty(t, rm.Abstained)
	assert.True(t, rm.IdentSpread)
	assert.False(t, rm.SpreadDefaulted)
	assert.True(t, rm.ShortFitWindow)
	assert.Positive(t, rm.FitTopRate)
	priced, flagged := identCount(out, whatif.RankMixtureShortFitWindow)
	assert.Greater(t, priced, 20)
	assert.Equal(t, priced, flagged)
}

// A test step priced at a rate above the fit window's highest step rate is
// flagged RankMixtureLoadExtrapolated and still priced; a test inside the
// fit's rates carries no such flag.
func TestBacktest_IdentSpreadFlagsLoadAboveTheFit(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 3120)
	run := func(name string, x float64) *BacktestResponse {
		ts, tl := btSeries(240, 0, 1)
		for i := range ts {
			ts[i].Rate *= x
		}
		test := btEntry(t, r, name, ts, tl, btConfig("H100"))
		test.mixture = btMixture(ts)
		return btRun(t, fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4, RankMixtureIdentSpread: true})
	}
	in := run("test-in", 0.8)
	require.Empty(t, in.RankMixture.Abstained)
	p, f := identCount(in, whatif.RankMixtureLoadExtrapolated)
	assert.Greater(t, p, 20)
	assert.Zero(t, f, "inside the fit's rates")
	above := run("test-above", 1.1)
	require.Empty(t, above.RankMixture.Abstained)
	p, f = identCount(above, whatif.RankMixtureLoadExtrapolated)
	assert.Positive(t, f, "above the fit's rates")
	assert.Less(t, f, p)
	// Without the rule nothing is flagged for load.
	off := btRun(t, fit, btEntryMixture(t, r, "test-off", 1.1), BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), PrefillSlots: 4})
	_, f = identCount(off, whatif.RankMixtureLoadExtrapolated)
	assert.Zero(t, f)
}

// btEntryMixture is a test entry of 240 cycles at x times btSeries's rate,
// with its per-rank series.
func btEntryMixture(t *testing.T, r *stubResolver, name string, x float64) *inputsEntry {
	t.Helper()
	ts, tl := btSeries(240, 0, 1)
	for i := range ts {
		ts[i].Rate *= x
	}
	e := btEntry(t, r, name, ts, tl, btConfig("H100"))
	e.mixture = btMixture(ts)
	return e
}

// The rule is v2's: with the variant, or with no model, it is the caller's
// error.
func TestBacktest_IdentSpreadIsV2s(t *testing.T) {
	r := &stubResolver{}
	fit := rmFit(t, r, 480)
	test := btEntryMixture(t, r, "test", 1)
	for _, m := range []string{"", string(whatif.QueueRankMixtureNLLine)} {
		_, err := backtestQuestionOf(fit, test, BacktestRequest{TTFTModel: m, PrefillSlots: 4, RankMixtureIdentSpread: true}, time.Time{}, "")
		require.Error(t, err, m)
		assert.Contains(t, err.Error(), "rankMixtureIdentSpread", m)
	}
}

// A fit whose folds did not solve for the spread is identified under the
// rule, at a spread of 1; without it, it abstains.
func TestRankMixture_IdentSpreadUnsolvedDoesNotAbstain(t *testing.T) {
	q := func(rule bool) *rankMixtureQ {
		return &rankMixtureQ{report: RankMixtureReport{Spread: 1, FoldSpread: []float64{whatif.MaxSpread, 1.3}, Slots: 4, A0: 0.5,
			Beta: 1e-5, IdentSpread: rule, SpreadUnidentified: rule}}
	}
	assert.Contains(t, q(false).identified().report.Abstained, "spread not identified")
	assert.Empty(t, q(true).identified().report.Abstained)
}
