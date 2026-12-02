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
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// belowBandRow is a Ready decode replica of v at fill k, stepping at itlSec.
func belowBandRow(pod string, k, itlSec float64) domain.ReplicaMetrics {
	rm := itlSettleRow(pod, k)
	rm.Ready = true
	rm.AvgITL = itlSec
	return rm
}

// The planner reads a decode line below the band down to the floor its
// replay kept there (whatif.BelowBand, on the line's tier); the controller's
// fill read it no lower than the band's bottom, on no tier. On
// 8 ms + 40 ms x k the band's bottom, 0.15, steps at 14 ms, so a 12 ms
// target was refused (TargetBelowFloor) and the k1/k2 path priced the
// replica wherever the planner priced it at the target. With the floor read
// at 9 ms, the line is read down to 0.025 and the target is met at 0.1, as
// the planner's reader meets it; a line of unknown tier, or with no floor
// read, is still not read below the band.
func TestDecodeAtPlannerFill_ReadsBelowTheBandAsThePlannerDoes(t *testing.T) {
	c := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true)
	c.cfg = tpotFillPolicy(12 * time.Millisecond)
	c.cfg.ScaleUpThreshold = 1
	floor := whatif.BelowBand{Read: true, LeastITL: 0.009}
	c.itlTier = map[string]string{"v": whatif.TierOLS}
	c.fillBelowBand = map[string]whatif.BelowBand{"v": floor}
	rm := fillGateRowAt(0.1)

	lo, hi := c.cfg.ITLBand()
	planner, ok := whatif.RateForTPOT(whatif.Decode{Line: itl.Model{A: 0.04, B: 0.008}, Band: whatif.FillBand{Lo: lo, Hi: hi},
		CapacityTokens: 376_480, KVPerRequest: 1250, OutputTokens: 500, ReplicaCap: 256, Replicas: 1,
		Tier: whatif.TierOLS, BelowBand: floor},
		whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.012}, Headroom: 1}).(whatif.Answer)
	require.True(t, ok, "premise: the planner's reader prices the target below the band")
	require.InDelta(t, 0.1, planner.Basis.Fill, 1e-9)
	assert.InDelta(t, 0.1*376_480, c.decodePlannerCapacity(rm, 1250, 500, deploymentParams()), 1,
		"the controller prices the planner's fill")

	c.itlTier = map[string]string{"v": ""}
	assert.Zero(t, c.decodePlannerCapacity(rm, 1250, 500, deploymentParams()), "no tier: the band's bottom, refused")
	c.itlTier = map[string]string{"v": whatif.TierOLS}
	c.fillBelowBand = map[string]whatif.BelowBand{"v": {Read: true}}
	assert.Zero(t, c.decodePlannerCapacity(rm, 1250, 500, deploymentParams()), "no floor read: refused")
}

// The floor is kept by the planner's admission (itl.BelowBandKeeper): a
// replica below the band, off a ramp, its readings at the fill its line
// pairs with. A keeper fed the same rows reads the same floor; nothing is
// kept with the switch off. Twenty cycles 15 s apart at fill 0.05 and 9 ms:
// the first two minutes are a ramp, the rest the floor's readings.
func TestDecodeAtPlannerFill_KeepsThePlannersFloor(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	a := NewSaturationAnalyzer(capacity.NewStore())
	a.now = func() time.Time { return now }
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchDecodeAtPlannerFill: true}))
	off := NewSaturationAnalyzer(capacity.NewStore())
	off.now = a.now
	cfg := &config.ScalingPolicy{}
	roles := map[string]string{"v": domain.RoleDecode}
	bottom, _ := cfg.ITLBand()
	var planner itl.BelowBandKeeper
	var got map[string]whatif.BelowBand
	for range 20 {
		rows := []domain.ReplicaMetrics{belowBandRow("p0", 0.05, 0.009)}
		got = a.noteDecodeBelowBand("ns", "m", rows, roles, cfg)
		planner.Note(rows[0], rows[0].KvUsageForITL(), domain.ITLStep{}, now, cfg.ITLSteadiness(), bottom)
		assert.Nil(t, off.noteDecodeBelowBand("ns", "m", rows, roles, cfg), "switch off")
		now = now.Add(15 * time.Second)
	}
	want := whatif.BelowBandOf(planner.Evidence("v"))
	require.InDelta(t, 0.009, want.LeastITL, 1e-12, "premise: the planner's keeper reads the floor")
	assert.Equal(t, want, got["v"])
}
