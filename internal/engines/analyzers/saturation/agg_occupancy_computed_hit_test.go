package saturation

import (
	"math"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
)

// An aggregated pod that takes most of its prefix from a tier the GPU hit
// rate does not count: occPrompt-token prompts, occComputed of them computed
// (a computed hit of 0.9), occRunning sequences at occRate req/s and occITL
// seconds a step, so a request holds occRunning/(occRate*occITL) = 750 steps,
// occOutput of them decode and occPrefillSteps prefill.
const (
	occPrompt       = 10_000.0
	occComputed     = 1_000.0
	occOutput       = 500.0
	occRate         = 2.0
	occITL          = 0.02
	occRunning      = 30
	occPrefillSteps = 250.0
)

// occRow is one aggregated row of variant "agg" inside the ITL band, its GPU
// cache reading gpuHit, its engine computing occComputed tokens a request.
func occRow(pod string, gpuHit float64) domain.ReplicaMetrics {
	rm := makeReplicaMetrics(pod, "agg", 80_000, 160_000, 0, occPrompt, occOutput)
	rm.Ready = true
	rm.AvgITL, rm.KvUsageInstant = occITL, 0.5
	rm.RunningRequests, rm.RunningRequestsKnown = occRunning, true
	rm.RequestRate, rm.RequestRateKnown = occRate, true
	rm.PrefixCacheHitRate = gpuHit
	rm.AvgInputTokensRecent = occPrompt
	rm.PrefillComputedTokenRate, rm.PrefillComputedTokenRateKnown = occRate*occComputed, true
	return rm
}

// sigma is read per computed token: the row's computed hit, not its GPU hit,
// discounts the prompt it divides the prefill steps by. At the GPU hit of
// 0.5 it read 250/5000, a fifth of the cost a computed token has.
func TestReadOccupancy_ReadsSigmaAtTheComputedHit(t *testing.T) {
	r := readOccupancy(occTestInput("k", []domain.ReplicaMetrics{occRow("agg-0", 0.5)}, nil))
	require.Len(t, r.taken, 1)
	assert.InDelta(t, occPrefillSteps/occComputed, r.taken[0], 1e-9)

	// Premise: with no computed tokens read the GPU hit is the discount, as
	// before.
	rm := occRow("agg-0", 0.5)
	rm.PrefillComputedTokenRateKnown = false
	r = readOccupancy(occTestInput("k", []domain.ReplicaMetrics{rm}, nil))
	require.Len(t, r.taken, 1)
	assert.InDelta(t, occPrefillSteps/(occPrompt*0.5), r.taken[0], 1e-9)
}

// A row with no prompt of its own is read at the fleet's prompt and the
// variant's hit. That hit was the prefill role's fleetHitRate, which on an
// aggregated fleet has no row and read 0: sigma was read at the whole prompt.
func TestOccupancyInput_ARowWithNoPromptTakesTheVariantsHit(t *testing.T) {
	noPrompt := occRow("agg-0", 0.6)
	noPrompt.AvgInputTokens, noPrompt.AvgInputTokensRecent = 0, 0
	noPrompt.PrefillComputedTokenRateKnown = false
	// A row of the variant outside the ITL band, so it is no sigma reading,
	// that reads the variant's hit.
	other := occRow("agg-1", 0.6)
	other.KvUsageInstant = 0.05
	other.PrefillComputedTokenRateKnown = false
	rows := []domain.ReplicaMetrics{noPrompt, other}

	c := &cycle{a: NewSaturationAnalyzer(capacity.NewStore()), input: domain.AnalyzerInput{ReplicaMetrics: rows},
		rolesByVariant: map[string]string{"agg": domain.RoleBoth}, fleetInput: occPrompt, fleetOutput: occOutput}
	r := readOccupancy(c.occupancyInput("k", "agg", nil))
	require.Len(t, r.taken, 1)
	assert.InDelta(t, occPrefillSteps/(occPrompt*(1-0.6)), r.taken[0], 1e-9)

	// With the computed tokens read on the other row, its computed hit.
	other.PrefillComputedTokenRateKnown = true
	c = occCycle(noPrompt, other)
	r = readOccupancy(c.occupancyInput("k", "agg", nil))
	require.Len(t, r.taken, 1)
	assert.InDelta(t, occPrefillSteps/occComputed, r.taken[0], 1e-9)
}

// The occupancy correction prices sigma at the discount it was read at, so
// sigma*IL_eff is the prefill steps a request takes even when the share of
// the hits the GPU counts moved between the reading and the price: read at
// a GPU hit of 0.5, priced at 0.8, the computed hit 0.9 throughout. At the
// GPU hits the price took 100 of the 250 prefill steps, and mu read high.
func TestPriceAggregated_PricesOccupancyAtTheComputedHit(t *testing.T) {
	r := readOccupancy(occTestInput("k", []domain.ReplicaMetrics{occRow("agg-0", 0.5)}, nil))
	require.Len(t, r.taken, 1)
	sigma := r.taken[0]

	rm := occRow("agg-0", 0.8)
	c := &cycle{a: NewSaturationAnalyzer(capacity.NewStore()), muDivisor: occOutput,
		input: domain.AnalyzerInput{ReplicaMetrics: []domain.ReplicaMetrics{rm}}}
	ac := &aggCycle{figure: true, a: 0.03, sigma: sigma, sigmaOK: true}
	s := shape.New(occPrompt, occOutput, 0.8)
	p := c.priceAggregated(ac, rm, itl.Model{A: 0.03, B: 0.006}, keyParams(256), 256, s, s, shapePricingK)
	require.True(t, p.derived.OK, p.derived.Why)
	assert.InDelta(t, occOutput/(occOutput+occPrefillSteps), p.occupancy, 1e-9)

	// Premise: with no computed tokens read anywhere, both sides take the GPU
	// hit, as before.
	rm.PrefillComputedTokenRateKnown = false
	c = &cycle{a: c.a, muDivisor: occOutput, input: domain.AnalyzerInput{ReplicaMetrics: []domain.ReplicaMetrics{rm}}}
	ac.sigma = 0.25
	p = c.priceAggregated(ac, rm, itl.Model{A: 0.03, B: 0.006}, keyParams(256), 256, s, s, shapePricingK)
	require.True(t, p.derived.OK, p.derived.Why)
	assert.InDelta(t, occOutput/(occOutput+0.25*occPrompt*(1-0.8)), p.occupancy, 1e-9)
}

// occCycle is a cycle over rows of the aggregated variant "agg".
func occCycle(rows ...domain.ReplicaMetrics) *cycle {
	return &cycle{a: NewSaturationAnalyzer(capacity.NewStore()), input: domain.AnalyzerInput{ReplicaMetrics: rows},
		rolesByVariant: map[string]string{"agg": domain.RoleBoth}, fleetInput: occPrompt, fleetOutput: occOutput}
}

// A row that reads no computed tokens of its own, on a variant whose other
// rows do, is read at the variant's computed hit, the hit the correction
// prices every reading at (occupancyILeff). At its GPU hit of 0.5 it read
// 250/5000, priced at 1000 tokens: 50 of the 250 prefill steps, and mu high.
func TestReadOccupancy_ARowWithNoComputedTokensTakesTheVariantsComputedHit(t *testing.T) {
	own := occRow("agg-0", 0.5)
	none := occRow("agg-1", 0.5)
	none.PrefillComputedTokenRateKnown = false
	c := occCycle(own, none)
	r := readOccupancy(c.occupancyInput("k", "agg", nil))
	require.Len(t, r.taken, 2)
	for _, sigma := range r.taken {
		assert.InDelta(t, occPrefillSteps/occComputed, sigma, 1e-9)
	}

	// A computed rate that is not a number is no computed reading.
	nan := occRow("agg-1", 0.5)
	nan.PrefillComputedTokenRate = math.NaN()
	c = occCycle(own, nan)
	r = readOccupancy(c.occupancyInput("k", "agg", nil))
	require.Len(t, r.taken, 2)
	for _, sigma := range r.taken {
		assert.InDelta(t, occPrefillSteps/occComputed, sigma, 1e-9)
	}

	// Premise: with no row reading the computed tokens, the GPU hit.
	c = occCycle(none)
	r = readOccupancy(c.occupancyInput("k", "agg", nil))
	require.Len(t, r.taken, 1)
	assert.InDelta(t, occPrefillSteps/(occPrompt*0.5), r.taken[0], 1e-9)
}

// A row's computed prompt is its computed tokens over its requests, over the
// minute its residence is read at, not its computed hit applied to the
// five-minute prompt: across a swap from 6000-token prompts to 10000 the
// five-minute prompt lags, and the hit of the minute (0.9) on it read
// 250/600 for 250/1000.
func TestReadOccupancy_ReadsTheComputedPromptOverItsOwnMinute(t *testing.T) {
	rm := occRow("agg-0", 0.5)
	rm.AvgInputTokens = 6000
	r := readOccupancy(occTestInput("k", []domain.ReplicaMetrics{rm}, nil))
	require.Len(t, r.taken, 1)
	assert.InDelta(t, occPrefillSteps/occComputed, r.taken[0], 1e-9)
}

// The variant's hit is its serving rows': a warm-pool row's computed tokens
// are not the variant's, as they are not its sigma readings.
func TestOccupancyVariantHit_AWarmPoolRowIsNotTheVariants(t *testing.T) {
	warm := occRow("agg-w", 0.5)
	warm.FromWarmPool = true
	warm.PrefillComputedTokenRate = occRate * occPrompt / 2
	h, computed := variantComputedHitRate([]domain.ReplicaMetrics{occRow("agg-0", 0.5), warm}, "agg")
	require.True(t, computed)
	assert.InDelta(t, 1-occComputed/occPrompt, h, 1e-9)
}

// The window of prefill readings holds one discount: a variant whose rows
// stop reading the computed tokens drops the readings taken per computed
// token, rather than price their median (250/1000) at the GPU hit's prompt
// of 5000 tokens, five times the prefill steps a request takes.
func TestNoteOccupancy_AWindowReadAtAnotherDiscountIsDropped(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	note := func(rm domain.ReplicaMetrics) {
		c := occCycle(rm)
		c.a = a
		_, computed := c.occupancyVariantHit("agg")
		a.noteOccupancyBasis("k", computed)
		a.noteOccupancy(c.occupancyInput("k", "agg", nil), logr.Discard())
	}
	sigma := func() (float64, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.aggStateLocked("k").sigma()
	}
	for range aggSigmaMinReadings {
		note(occRow("agg-0", 0.5))
	}
	got, ok := sigma()
	require.True(t, ok, "premise: the window holds its readings")
	assert.InDelta(t, occPrefillSteps/occComputed, got, 1e-9)

	gpu := occRow("agg-0", 0.5)
	gpu.PrefillComputedTokenRateKnown = false
	note(gpu)
	_, ok = sigma()
	assert.False(t, ok, "readings per computed token were kept for a cycle priced at the GPU hit")
	for range aggSigmaMinReadings - 1 {
		note(gpu)
	}
	got, ok = sigma()
	require.True(t, ok)
	assert.InDelta(t, occPrefillSteps/(occPrompt*0.5), got, 1e-9)
}

// Each variant is priced at its own hit: the cycle keeps one per variant.
func TestOccupancyILeff_EachVariantAtItsOwnHit(t *testing.T) {
	b := occRow("b-0", 0.5)
	b.VariantName = "b"
	b.PrefillComputedTokenRateKnown = false
	c := occCycle(occRow("agg-0", 0.5), b)
	s := shape.New(occPrompt, occOutput, 0.5)
	assert.InDelta(t, occComputed, c.occupancyILeff("agg", s), 1e-6)
	assert.InDelta(t, occPrompt*0.5, c.occupancyILeff("b", s), 1e-6)
	assert.InDelta(t, occComputed, c.occupancyILeff("agg", s), 1e-6, "read again from the cycle's memo")
}
