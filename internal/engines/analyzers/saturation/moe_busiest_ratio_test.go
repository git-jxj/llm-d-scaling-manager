package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// busiestRatioRow is a two-rank replica p0 of v at mean fill k whose busiest
// rank is r times the mean.
func busiestRatioRow(k, r float64) domain.ReplicaMetrics {
	rm := makeReplicaMetrics("p0", "v", int64(k*376_480), 376_480, 0, 1000, 500)
	rm.EngineRanks = 2
	rm.MaxRankKvCacheUsage = r * rm.KvCacheUsage
	return rm
}

// busiestRatioAnalyzer is an analyzer with sw on whose store runs v as a
// data-parallel MoE engine (moeDPParams).
func busiestRatioAnalyzer(t *testing.T, sw map[string]bool) *SaturationAnalyzer {
	t.Helper()
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(sw))
	a.capacityStore.Update("ns", "m", "v", capacity.Record{GpuCount: 2, EngineParams: moeDPParams(), LearnedFrom: "deployment"},
		time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	return a
}

// The ratio a busiest-rank line's replica is divided by is the planner's:
// the median of the variant's rows whose busiest rank fills at least the
// band's bottom (itl.BusiestRatios). Ten loaded cycles at 1.25, then a near
// idle one where one rank holds the few sequences there are (its busiest
// rank at 0.1, under the 0.15 bottom, at twice the mean): the variant still
// reads 1.25, as a planner fed the same rows does. Off, nothing is kept.
func TestBusiestRatios_ThePlannersRatio(t *testing.T) {
	a := busiestRatioAnalyzer(t, map[string]bool{SwitchMoEBusiestRank: true})
	cfg := &config.ScalingPolicy{}
	bottom, _ := cfg.ITLBand()
	var planner itl.BusiestRatios
	var got map[string]float64
	for i := range 11 {
		rows := []domain.ReplicaMetrics{busiestRatioRow(0.4, 1.25)}
		if i == 10 {
			rows = []domain.ReplicaMetrics{busiestRatioRow(0.05, 2)}
		}
		got = a.noteBusiestRatios("ns", "m", rows, cfg)
		planner.Note(rows[0], bottom)
	}
	assert.InDelta(t, 1.25, got["v"], 1e-12)
	assert.InDelta(t, planner.Ratio("v"), got["v"], 1e-12)
	assert.Nil(t, busiestRatioAnalyzer(t, nil).noteBusiestRatios("ns", "m",
		[]domain.ReplicaMetrics{busiestRatioRow(0.4, 1.25)}, cfg), "switch off")
}

// Through the planner fill: a near-idle data-parallel replica, its row's
// own ratio 2, is priced on the variant's 1.25, the ratio its loaded rows
// read and the planner divides by, not on the 2 of a pod where one rank
// holds everything. Before, the row's ratio divided its KV.
func TestDecodeAtPlannerFill_TheRatioIsTheVariants(t *testing.T) {
	sw := map[string]bool{SwitchDecodeAtPlannerFill: true, SwitchMoEBusiestRank: true}
	c := fillGateCycle(t, sw, domain.RoleDecode, "", true)
	c.a = busiestRatioAnalyzer(t, sw)
	for range 10 {
		c.busiestRatios = c.a.noteBusiestRatios("ns", "m", []domain.ReplicaMetrics{busiestRatioRow(0.4, 1.25)}, c.cfg)
	}
	idle := busiestRatioRow(0.05, 2)
	c.busiestRatios = c.a.noteBusiestRatios("ns", "m", []domain.ReplicaMetrics{idle}, c.cfg)
	got := c.decodePlannerCapacity(idle, 1250, 500, moeDPParams())
	line := c.itlModels["v"]
	const priced = 376_480 / 1.25
	fill, scale, ok := plannerFill(fillDecode(line, c.cfg, priced, 1250, 500, 512), 0.032, 1)
	require.True(t, ok)
	want := fill * priced * residenceScale(line, idle.BusiestRankKvUsageForITL(), fill) * scale
	assert.InDelta(t, want, float64(got), 1, "priced as a replica of 376,480 / 1.25 tokens")
}
