package whatif

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// structuralTruth is the structural TTFT the synthetic steps are made from:
// seconds a token by tier, and the fixed latency.
var structuralTruth = struct {
	cost  [structuralTiers]float64
	fixed float64
}{cost: [structuralTiers]float64{40e-6, 4e-6, 12e-6}, fixed: 0.35}

// structuralSteps is structuralStepCount five-minute steps, each of
// structuralPods prefill pods read over three cycles each. Each pod row's
// engine TTFT less queue is its step's own intercept (which moves with the
// step, as a load or an hour would) plus each tier's cost times its tokens. A pod's tokens spread about the
// step's mean by spread[j] (a share of it, uniform); the router's mean is
// the truth's at the step's measured means, its hop and its queue.
func structuralSteps(t *testing.T, spread [structuralTiers]float64) []MixtureStep {
	n, pods := structuralStepCount, structuralPods
	t.Helper()
	rng := rand.New(rand.NewPCG(7, 11))
	t0 := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	steps := make([]MixtureStep, 0, n)
	for k := range n {
		base := [structuralTiers]float64{1500 + 500*rng.Float64(), 6000 + 2000*rng.Float64(), 2000 + 1000*rng.Float64()}
		intercept := 0.1 + 0.4*rng.Float64()
		st := MixtureStep{At: t0.Add(time.Duration(k) * 5 * time.Minute), RouterProcessingMean: 0.05 + 0.02*rng.Float64()}
		var sum [structuralTiers]float64
		var rows int
		// The model's ranks: four, sharing the pods' rate.
		for r := range 4 {
			st.Ranks = append(st.Ranks, MixtureRank{Rate: float64(pods) / 2, PrefillTime: 0.2, QueueTime: 0.01 * float64((k+r)%4),
				TTFT: 0.5, Computed: base[0], Prompt: base[0] + base[1] + base[2]})
		}
		for range pods {
			for range 3 {
				var tok [structuralTiers]float64
				eng := intercept
				for j := range tok {
					tok[j] = base[j] * (1 + spread[j]*(2*rng.Float64()-1))
					eng += structuralTruth.cost[j] * tok[j]
					sum[j] += tok[j]
				}
				st.TokenRows = append(st.TokenRows, TokenRow{Rate: 2, Engine: eng, Uncached: tok[0], Device: tok[1], Host: tok[2]})
				rows++
			}
		}
		st.Rate = 2 * float64(pods)
		var q float64
		for _, r := range st.Ranks {
			q += r.QueueTime
		}
		q /= float64(len(st.Ranks))
		st.RouterMean = structuralTruth.fixed + st.RouterProcessingMean + q
		for j := range sum {
			st.RouterMean += structuralTruth.cost[j] * sum[j] / float64(rows)
		}
		st.RouterP90 = 1.3 * st.RouterMean
		u := sum[0] / float64(rows)
		st.Computed = map[float64]float64{u / 4: 0.1 * st.Rate, u: 0.6 * st.Rate, 4 * u: 0.95 * st.Rate, 16 * u: st.Rate,
			math.Inf(1): st.Rate}
		st.Prompt = st.Computed
		steps = append(steps, st)
	}
	return steps
}

// structuralStepCount is the steps structuralSteps makes, and
// structuralPods the prefill pods in each.
const (
	structuralStepCount = 48
	structuralPods      = 20
)

// wideSpread spreads every tier's tokens between pods by 0.9 of their mean.
var wideSpread = [structuralTiers]float64{0.9, 0.9, 0.9}

// The costs are read from how the pods of one step differ, not from how the
// steps differ: each step has its own intercept, which a between-step fit
// would read as cost, and the regression reads the truth's costs back. The
// fixed latency is then the router's mean less the rest, and each step's
// priced mean is its router mean.
func TestStructural_ReadsTheWithinStepCosts(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	m, d, err := FitRankMixture(steps, RankMixtureOptions{Structural: true})
	require.NoError(t, err)
	require.NotNil(t, m.Structural)
	require.NotNil(t, d.Structural)
	s, f := *m.Structural, *d.Structural
	for j := range tierNames {
		assert.True(t, f.Fitted[j], "%s fitted", tierNames[j])
		assert.GreaterOrEqual(t, f.NEff[j], MinStructuralNEff, tierNames[j])
		assert.InEpsilon(t, structuralTruth.cost[j], s.Costs.Cost[j], 1e-6, tierNames[j])
		assert.False(t, s.Held[j])
		assert.Empty(t, s.Off[j])
	}
	assert.Equal(t, structuralStepCount*structuralPods*3, f.Rows)
	assert.Equal(t, structuralStepCount, f.Steps)
	assert.InDelta(t, structuralTruth.fixed, s.Fixed, 1e-9)
	for _, st := range steps {
		p, err := priceAll(m.AtStep(st), st)
		require.NoError(t, err)
		assert.InDelta(t, st.RouterMean, p[0], 1e-9, "the step's mean at %s", st.At)
		assert.Greater(t, p[2], p[1], "the uncached histogram spreads the TTFT")
	}
	base, bd, err := FitRankMixture(steps, RankMixtureOptions{})
	if err == nil {
		assert.Nil(t, base.Structural, "off, v2's model")
		assert.Nil(t, bd.Structural)
	}
}

// Each cost is gated on its own n_eff: host-cached tokens that barely differ
// between the pods of a step leave its cost unfitted. With no previous value
// a step with host tokens is refused, with the reason, and a step with none
// is priced; with no step free of host tokens the fit itself fails, naming
// the cost. With a previous value the cost is held at it, and the report
// flags every figure.
func TestStructural_GatesEachCostOnItsNEff(t *testing.T) {
	all := structuralSteps(t, [structuralTiers]float64{0.9, 0.9, 0.01})
	_, _, err := FitRankMixture(all, RankMixtureOptions{Structural: true})
	require.Error(t, err, "every step has host tokens and no host cost is known")
	assert.Contains(t, err.Error(), "host-cached")
	// Every other step serves no host-cached token.
	steps := structuralSteps(t, [structuralTiers]float64{0.9, 0.9, 0.01})
	for k := 0; k < len(steps); k += 2 {
		var host float64
		for i := range steps[k].TokenRows {
			host += steps[k].TokenRows[i].Host
			steps[k].TokenRows[i].Engine -= structuralTruth.cost[TierHost] * steps[k].TokenRows[i].Host
			steps[k].TokenRows[i].Host = 0
		}
		steps[k].RouterMean -= structuralTruth.cost[TierHost] * host / float64(len(steps[k].TokenRows))
	}
	m, d, err := FitRankMixture(steps, RankMixtureOptions{Structural: true})
	require.NoError(t, err)
	s, f := *m.Structural, *d.Structural
	assert.Less(t, f.NEff[TierHost], MinStructuralNEff)
	assert.False(t, f.Fitted[TierHost])
	assert.False(t, s.Costs.Known[TierHost])
	assert.Contains(t, s.Off[TierHost], "no previous value")
	assert.True(t, f.Fitted[TierUncached])
	assert.Equal(t, len(steps)/2, f.FixedFrom, "the fixed latency is read on the steps with no host tokens")
	// The host tokens' small spread within a step, with no cost, is left in
	// the residual: the fit is near the truth, not on it.
	assert.InDelta(t, structuralTruth.fixed, s.Fixed, 1e-4)
	_, u := m.AtStep(steps[1]).Draws(steps[1].Rate, steps[1].Computed, steps[1].Prompt, 2000)
	require.NotNil(t, u, "a step with host tokens is refused")
	assert.Contains(t, u.Error(), "host-cached tokens' cost is not known")
	p, err := priceAll(m.AtStep(steps[0]), steps[0])
	require.NoError(t, err, "a step with no host tokens needs no host cost")
	assert.InDelta(t, steps[0].RouterMean, p[0], 1e-4)

	prev := &StructuralCosts{Cost: [structuralTiers]float64{1, 1, structuralTruth.cost[TierHost]}, Known: [structuralTiers]bool{true, true, true}}
	h, hd, err := FitRankMixture(steps, RankMixtureOptions{Structural: true, StructuralHeld: prev})
	require.NoError(t, err)
	hs := *h.Structural
	assert.True(t, hs.Held[TierHost])
	assert.Equal(t, structuralTruth.cost[TierHost], hs.Costs.Cost[TierHost])
	assert.False(t, hs.Held[TierUncached], "a cost over the gate is fitted, not held")
	assert.InEpsilon(t, structuralTruth.cost[TierUncached], hs.Costs.Cost[TierUncached], 1e-6)
	p, err = priceAll(h.AtStep(steps[1]), steps[1])
	require.NoError(t, err)
	assert.InDelta(t, steps[1].RouterMean, p[0], 1e-9)
	r := RankMixtureReport{}
	r.tail(h, hd)
	require.NotNil(t, r.Structural)
	assert.True(t, r.Structural.HostCached.Held)
	assert.Equal(t, []Flag{RankMixtureStructural, RankMixtureStructuralHeld}, r.ShortFlags())
}

// Negative control: steps whose pods do not differ at all, only the steps
// do, identify no cost: n_eff is 0 and no cost is fitted, however well a
// between-step line would fit the steps' means.
func TestStructural_ABetweenStepEffectIdentifiesNoCost(t *testing.T) {
	steps := structuralSteps(t, [structuralTiers]float64{})
	_, f, err := FitStructural(steps, nil)
	require.Error(t, err, "no cost known and every step has tokens: no step prices the fixed latency")
	for j := range tierNames {
		assert.Less(t, f.NEff[j], 1e-9, tierNames[j])
		assert.False(t, f.Fitted[j], tierNames[j])
	}
}

// The structural TTFT prices a step at its own measured queue, so at its
// own rate only; the shape's scale moves no mean and scales the spread about
// it; the slowest pod moves the quantiles, not the mean.
func TestStructural_ComposesWithTheClosureAndTheSlowestPod(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	m, _, err := FitRankMixture(steps, RankMixtureOptions{Structural: true, StratifiedMoments: true})
	require.NoError(t, err)
	st := steps[3]
	at := m.AtStep(st)
	_, u := at.Draws(1.5*st.Rate, st.Computed, st.Prompt, 2000)
	require.NotNil(t, u)
	assert.Contains(t, u.Error(), "own rate")
	_, u = m.Draws(st.Rate, st.Computed, st.Prompt, 2000)
	require.NotNil(t, u, "not priced at a step")

	d, u := at.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
	require.Nil(t, u)
	mean1, q1 := d.Stats(0, 0, 0.9)
	d2 := d
	d2.ShapeScale = 2
	mean2, q2 := d2.Stats(123, 456, 0.9)
	assert.InDelta(t, mean1, mean2, 1e-9, "the scale, a0 and sb move no mean")
	assert.InDelta(t, 2*(q1[0]-mean1), q2[0]-mean2, 1e-9, "the scale scales the spread about the mean")

	c, cd, err := FitRankMixture(steps, RankMixtureOptions{Structural: true, StratifiedMoments: true, FitP90Closure: true})
	require.NoError(t, err)
	require.NotNil(t, cd.Closure)
	assert.InDelta(t, 1, cd.FitP90, 0.01, "the window's p90 closed")
	assert.NotEqual(t, 1.0, c.ShapeScale)
	pc, err := priceAll(c.AtStep(st), st)
	require.NoError(t, err)
	assert.InDelta(t, st.RouterMean, pc[0], 1e-9, "the closure moves no mean")

	for i := range steps {
		steps[i].Ranks[0].TTFT = 0.5 + 0.2*steps[i].RouterMean
	}
	e, ed, err := FitRankMixture(steps, RankMixtureOptions{Structural: true, StratifiedMoments: true, SlowestPod: true})
	require.NoError(t, err)
	require.NotNil(t, ed.SlowestPod)
	require.True(t, e.SlowestPodOn)
	de, u := e.AtStep(st).Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
	require.Nil(t, u)
	meanE, qe := e.DrawStats(de, 0.9)
	assert.InDelta(t, mean1, meanE, 1e-9, "the slowest pod moves no mean")
	assert.Greater(t, qe[0]-q1[0], 0.5*e.SlowestPodExcess*mean1, "the p90 rises by about the excess")
}

// The pod rows reach the fit from the recording: a prefill pod with its
// cached tokens by source gives one, each tier its rate over the pod's
// request rate; a pod with no split by source gives none.
func TestStructural_TokenRowsFromTheCycle(t *testing.T) {
	in := structuralInput()
	c := MixtureCycleOf(in, time.Now(), "", "")
	require.Len(t, c.TokenRows, 1, "the pod without its split gives no row")
	r := c.TokenRows[0]
	assert.InDelta(t, 2.0, r.Rate, 1e-12)
	assert.InDelta(t, 0.4, r.Engine, 1e-12)
	assert.InDelta(t, 1000, r.Uncached, 1e-9)
	assert.InDelta(t, 3000, r.Device, 1e-9)
	assert.InDelta(t, 500, r.Host, 1e-9)
	st := MixtureStepOf([]MixtureCycle{c, c}, time.Now())
	assert.Len(t, st.TokenRows, 2, "a step keeps every cycle's rows")
}

// structuralInput is one cycle of two prefill pods, one with its cached
// tokens by source and one without.
func structuralInput() domain.AnalyzerInput {
	row := domain.ReplicaMetrics{PodName: "p0", VariantName: "pre", RequestRate: 2, RequestRateKnown: true, AvgPrefillTime: 0.2,
		AvgPrefillTimeKnown: true, AvgQueueTime: 0.05, AvgQueueTimeKnown: true, AvgTTFT: 0.45, AvgTTFTKnown: true,
		AvgInputTokens: 4500, PrefillComputedTokenRate: 2000, PrefillComputedTokenRateKnown: true, EngineRanks: 1, Ready: true,
		CachedTokenRateBySource: []domain.SourceRate{{Source: SourceDevice, Rate: 6000}, {Source: SourceDisk, Rate: 70},
			{Source: SourceHost, Rate: 1000}}}
	bare := row
	bare.PodName, bare.CachedTokenRateBySource = "p1", nil
	return domain.AnalyzerInput{ReplicaMetrics: []domain.ReplicaMetrics{row, bare},
		VariantStates: []domain.VariantReplicaState{{VariantName: "pre", Role: "prefill"}}}
}
