package saturation

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchDecodeAtPlannerFill is the replay switch that prices a decode replica
// at a fill read through the capacity planner's own reader (audit row 4,
// issue llm-d-incubation/llm-d-scaling-manager#169).
//
// Off (as shipped), a decode replica's capacity is min(k1, k2): the memory
// bound, or the compute bound learned from a saturated reading. k2 is a KV
// stock, and a decode fleet that saturated once at a low occupancy keeps that
// figure (docs/plans/analyzers/k2-capacity-model.md). On a client day decode's
// per-replica capacity fell from k1 (25.3M tokens) to a learned k2 (7.7M) and
// held decode at 10-11 replicas where the planner, which has no k2, sized a
// few.
//
// On, for a decode variant with a line of its own it may be held at
// (k2ITLDistrust, the rule SwitchK2BatchAtITLTarget reads), a replica's
// capacity is the KV it holds at the fill the planner's reader answers
// (plannerFill), on a whatif.Decode of the variant's line, the policy's band,
// the fleet's KV per request and output length, and the replica's batch cap:
//
//   - with a TPOT objective (slo.tpot, the SLO analyzer listed), the fill
//     whatif.RateForTPOT answers: the line inverted at the mean TPOT, held to
//     the band and to the fill the batch cap lets a replica reach, with no
//     operating-point cap (the controller's scale-up threshold is its own
//     headroom);
//   - with none, the knee's fill (whatif.KneeRate): the band's top, or the
//     batch cap's fill below it, which is where the planner's decode limit
//     with no TPOT target is bound.
//
// The reader is the planner's; the inputs are the controller's own. A
// data-parallel decode whose line is read at its busiest rank is priced
// there, as the planner prices it, but on this cycle's ratio; the line is not
// read below the band, and the fleet's 5-minute shape is priced even while a
// shape change has mu on the short window.
//
// The replica is priced in the KV its requests hold at today's ITL
// (residenceScale): the planner sizes a rate by Little's law at the fill's
// ITL, and the controller's demand is the KV its requests hold now, so the
// fill's KV is carried to today's step time before the two are compared.
//
// Never above k1. With no trusted line, or a refusal, the k1/k2 path stands.
//
// It can price a replica above a k2 learned from a saturated reading: that is
// the switch's purpose, and the risk it takes. k2 errs one way only (priced
// too high, tail latency breaks and does not recover), so what bounds the
// fill instead is the variant's own trusted line at the TPOT objective, or
// with none the band's top, the batch cap and the step budget. Validate on
// a window where decode saturated at a low occupancy before turning it on.
//
// And it never overrides a k2 while the variant is still saturating: a
// decode variant that read saturated within the policy's
// analyzerTuning.plannerRules.recentSaturation (30 minutes by default) is
// priced at min(k1, k2), and its replica-capacity-decision line says
// boundBy=k2-recent-saturation (recentDecodeSaturation). A reading is
// saturated when a Ready replica's busiest-rank queue is at or over
// queueLengthThreshold, or its preemption rate is above zero. The fill takes
// over only once the variant has gone the whole window without one.
//
// k2 itself is not changed: it is computed, recorded and persisted as before,
// the capacity store keeps min(k1, k2), and so a variant priced from the store
// (no live row: parked, scaled to zero, the fallback path, a compatible
// sibling's clamp) is priced at k2 as before. Only a live replica's capacity
// this cycle reads the fill, and its row says so (ReplicaCapacity.PlannerFill:
// "planner-fill" in replica-capacity-summary). The idle-room guard still
// reads min(k1, k2) (pricedIdle).
//
// Off from the constructor, on in the planner (learnreplay.PlannerSwitches),
// which prices decode from the same reader.
const SwitchDecodeAtPlannerFill = "decode-at-planner-fill"

// boundPlannerFill is the replica-capacity-decision line's boundBy, and the
// replica-capacity-summary bound, where SwitchDecodeAtPlannerFill priced the
// replica.
const boundPlannerFill = "planner-fill"

// boundK2RecentSaturation is the replica-capacity-decision line's boundBy
// where SwitchDecodeAtPlannerFill would have priced the replica and its
// variant's recent saturation held it at min(k1, k2) (decodePlannerPrice).
const boundK2RecentSaturation = "k2-recent-saturation"

// plannerFillPrice is what SwitchDecodeAtPlannerFill made of one replica:
// capacity, the KV it holds at the planner's fill, or 0 where the fill does
// not price it; and heldBy, the boundBy naming why the k1/k2 path stands
// where the fill would have priced it, "" otherwise.
type plannerFillPrice struct {
	capacity int64
	heldBy   string
}

// decodePlannerPrice is decodePlannerCapacity, held at k1/k2 for a variant
// whose decode read saturated within the recent-saturation window (fillHeld).
// The guard is asked only where the fill would price the replica, so
// boundBy=k2-recent-saturation names exactly the replicas it held.
func (c *cycle) decodePlannerPrice(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) plannerFillPrice {
	tokens := c.decodePlannerCapacity(rm, kvReq, outputTokens, params)
	if tokens > 0 && c.fillHeld[rm.VariantName] {
		return plannerFillPrice{heldBy: boundK2RecentSaturation}
	}
	return plannerFillPrice{capacity: tokens}
}

// recentDecodeSaturation records this cycle's saturated decode readings and
// returns the decode variants that read saturated within cfg's
// recent-saturation window (config.ScalingPolicy.PlannerFillRecentSaturation),
// this cycle included: SwitchDecodeAtPlannerFill's guard. A reading is
// saturated when a Ready replica's busiest-rank queue is at or over
// queueLengthThreshold, as roleSaturated reads the queue, or its engines
// preempted (a preemption rate read and above zero). Unlike roleSaturated,
// the KV need not be full: a decode that queues at a low occupancy is the
// compute-bound case k2 exists for. Nil, and nothing recorded, with the
// switch off.
func (a *SaturationAnalyzer) recentDecodeSaturation(namespace, modelID string, rows []domain.ReplicaMetrics,
	rolesByVariant map[string]string, cfg *config.ScalingPolicy) map[string]bool {
	if !a.decodeAtPlannerFill {
		return nil
	}
	prefix := namespace + "|" + modelID + "|"
	now := a.now()
	window := cfg.PlannerFillRecentSaturation()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, rm := range rows {
		if !rm.Ready || domain.CanonicalRole(rolesByVariant[rm.VariantName]) != domain.RoleDecode {
			continue
		}
		preempting := rm.PreemptionRateKnown && rm.PreemptionRate > 0
		if rm.BusiestRankQueue() >= int(cfg.QueueLengthThreshold) || preempting {
			// The trailing separator keeps "v" from matching "v2" (dropVariantLocked).
			a.decodeFillSaturatedAt[prefix+rm.VariantName+"|"] = now
		}
	}
	held := map[string]bool{}
	for variant, role := range rolesByVariant {
		if domain.CanonicalRole(role) != domain.RoleDecode {
			continue
		}
		if at, ok := a.decodeFillSaturatedAt[prefix+variant+"|"]; ok && now.Sub(at) <= window {
			held[variant] = true
		}
	}
	return held
}

// fillSaturationHorizon is how long decodeFillSaturatedAt keeps a stamp: past
// the longest recent-saturation window a policy may set
// (config.MaxTuningDuration), and never before variantTimeout. A stamp swept
// inside its window would read as no recent saturation and price the variant
// at the fill.
func fillSaturationHorizon(variantTimeout time.Duration) time.Duration {
	return max(variantTimeout, config.MaxTuningDuration.Duration())
}

// decodePlannerCapacity is the KV, in tokens, a decode replica holds at the
// planner's fill (SwitchDecodeAtPlannerFill), or 0 where that does not price
// it: the switch off, not decode, a line it may not be held at, a speculating
// engine whose line is per step, or a fill the reader refuses. kvReq and
// outputTokens are the fleet's shape, params the replica's engine.
//
// The batch cap is the one the derived k2 is priced at (pricingBatchCap, read
// without stamping its use) over the replica's engine ranks, always held to
// the batch the step budget runs (atStepBudget), whatever the step-budget
// switches say: the fill replaces k2, so it must not sell a batch the
// scheduler cannot run, and the hold only lowers it. A replica whose cap is
// unread (no engine parameters), or read as the default where the flag was
// set and could not be parsed, is not priced at the fill: the planner's
// reader refuses no cap (whatif.NoBatchCap), and the band's top alone would
// drop the one bound a learned k2 usually carries, so the k1/k2 path stands.
// Erring there costs replicas, not the SLO
// (docs/plans/analyzers/k2-capacity-model.md). Nor is a warm-pool bridge,
// whose KV is the pool engine's.
//
// A data-parallel replica whose line is read at its busiest rank
// (BusiestRankFillFor, SwitchMoEBusiestRank) is priced there, as the planner
// prices one (busiestRankCapacity, on VariantState.BusiestRankFill): its KV is
// divided by this cycle's busiest-to-mean fill ratio
// (domain.ReplicaMetrics.BusiestRankFillRatio) where one is read, since the
// fill the line answers is then the busiest rank's. A line read on the mean
// over the ranks answers a mean fill, which the replica's whole KV holds: its
// readings already carry the busiest rank's step at that mean, so dividing
// again would price the busiest rank twice.
func (c *cycle) decodePlannerCapacity(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) int64 {
	if !c.a.decodeAtPlannerFill || rm.TotalKvCapacityTokens <= 0 {
		return 0
	}
	variant := rm.VariantName
	if domain.CanonicalRole(c.rolesByVariant[variant]) != domain.RoleDecode {
		return 0
	}
	if why, ok := c.itlDistrust[variant]; !ok || why != "" {
		return 0
	}
	if params.SpeculatesPerStep() && !c.a.itlPerToken {
		return 0
	}
	if rm.FromWarmPool {
		// A bridge's KV is the pool engine's, its line and cap the variant's.
		return 0
	}
	batchCap := c.a.pricingBatchCapFor(c.input.Namespace, c.input.ModelID, variant, params,
		c.cfg.EnableBatchCapLearning, false)
	if batchCap.source == batchCapDefault && params.MaxNumSeqsUnresolved() {
		// The flag is set and unreadable: the default stands in for a cap
		// that may be lower.
		return 0
	}
	batchCap = atStepBudget(batchCap, params, true)
	if batchCap.perRank <= 0 {
		return 0
	}
	replicaCap := batchCap.perRank * int64(rm.Ranks())
	capacityTokens := float64(rm.TotalKvCapacityTokens)
	busiest := c.a.BusiestRankFillFor(params)
	if r, ok := rm.BusiestRankFillRatio(); ok && r > 1 && busiest {
		capacityTokens /= r
	}
	line := c.itlModels[variant]
	fill, ok := plannerFill(line, c.cfg, capacityTokens, kvReq, outputTokens,
		replicaCap, sloTPOTTarget(c.cfg))
	if !ok {
		return 0
	}
	now := rm.KvUsageForITL()
	if busiest {
		now = rm.BusiestRankKvUsageForITL()
	}
	return int64(fill * capacityTokens * residenceScale(line, now, fill))
}

// residenceScale is the KV a request holds at the fill it is read at now
// over the KV it holds at the fill the replica is priced at: ITL(now) /
// ITL(fill) on line. The replica's demand is the KV its requests hold now,
// each resident for its output length times the ITL at today's fill; the
// fill the planner's reader answers is one where each step is slower, so the
// same rate holds more KV there. The planner prices that by Little's law, a
// rate at the target's residence (whatif.RateForTPOT); the controller, which
// compares the KV it measures with the KV a replica holds, must price its
// replica in the KV the rate holds at today's residence, or it sells the
// rate of a fleet at today's ITL at the target's fill, and sizes decode
// below the planner by up to ITL(fill)/ITL(now). It is 1 where either ITL is
// not positive and finite; now is held to [0, 1].
func residenceScale(line itl.Model, now, fill float64) float64 {
	at, here := line.ITLAt(fill), line.ITLAt(min(max(now, 0), 1))
	if !(at > 0) || !(here > 0) || math.IsInf(at, 0) || math.IsInf(here, 0) {
		return 1
	}
	return here / at
}

// plannerFill is the fill the planner's reader answers for a replica of
// capacityTokens on line, the band the policy's: whatif.RateForTPOT's at a
// mean TPOT of tpot seconds, or with no objective (tpot 0) whatif.KneeRate's.
// ok is false where the reader refuses, or answers no fill in (0, 1].
func plannerFill(line itl.Model, cfg *config.ScalingPolicy, capacityTokens, kvReq, outputTokens float64,
	replicaCap int64, tpot float64) (float64, bool) {
	lo, hi := cfg.ITLBand()
	d := whatif.Decode{
		Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: capacityTokens,
		KVPerRequest: kvReq, OutputTokens: outputTokens, ReplicaCap: replicaCap, Replicas: 1,
	}
	var res whatif.Result
	if tpot > 0 && !math.IsInf(tpot, 0) {
		res = whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: tpot}, Headroom: 1})
	} else {
		res = whatif.KneeRate(d)
	}
	a, ok := res.(whatif.Answer)
	if !ok || !(a.Basis.Fill > 0) || a.Basis.Fill > 1 {
		return 0, false
	}
	return a.Basis.Fill, true
}

// SwitchDecodeFillMeanKV is the replay switch that charges a decode replica
// priced at the planner's fill (SwitchDecodeAtPlannerFill) the KV it holds on
// the minute's mean, not at the minute's peak.
//
// The fill is a mean: the variant's line is fitted on each minute's mean KV
// (domain.ReplicaMetrics.KvUsageForITL), and the planner sizes the rate that
// holds it by Little's law, the mean KV a rate holds at its residence. The
// replica's demand as shipped is the collector's one-minute peak of its
// busiest engine rank (TokensInUse), which on a 24-hour P/D day read 1.49
// times the minute's mean at the median replica-cycle and 1.82 at the 95th
// percentile. Priced against a mean, a peak asks for about half as many
// replicas again as the planner sizes.
//
// On, a replica the fill prices is charged max(mean, peak /
// DecodeMeanKVPeakRatio) (decodeMeanKVDemand): its minute's mean KV, the
// reading residenceScale carries the fill to, and never under its peak over
// the 95th-percentile ratio, so a peak past the ordinary spread of a minute
// is still charged. A replica with no mean or instant KV read keeps the
// charge as shipped, and so does every replica the fill does not price
// (a recent saturation, no trusted line). The saturation tests, k2 and its
// admission, and the idle-room guard keep the peak.
//
// Off from the constructor and in the planner (learnreplay.PlannerSwitches)
// until it is validated.
const SwitchDecodeFillMeanKV = "decode-fill-mean-kv"

// DecodeMeanKVPeakRatio is the peak over mean KV under which
// SwitchDecodeFillMeanKV charges the mean: the 95th percentile of a decode
// replica's one-minute peak over its minute's mean, over every Ready
// replica-cycle of a 24-hour P/D day (63371 readings: 1.30 at the 5th, 1.49
// at the median, 1.82 at the 95th, 2.03 at the 99th).
const DecodeMeanKVPeakRatio = 1.8

// decodeMeanKVDemand is the resident KV SwitchDecodeFillMeanKV charges rm:
// the minute's mean KV (KvUsageForITL, the instant reading where no mean
// was read), held to at least the peak (TokensInUse) over
// DecodeMeanKVPeakRatio. charged, the replica's charge as shipped, stands
// where neither reading was read.
func decodeMeanKVDemand(rm domain.ReplicaMetrics, charged int64) int64 {
	if rm.TotalKvCapacityTokens <= 0 || (!rm.KvUsageMeanKnown && !rm.KvUsageInstantKnown) {
		return charged
	}
	mean := int64(math.Round(min(max(rm.KvUsageForITL(), 0), 1) * float64(rm.TotalKvCapacityTokens)))
	return max(mean, int64(math.Round(float64(rm.TokensInUse)/DecodeMeanKVPeakRatio)))
}
