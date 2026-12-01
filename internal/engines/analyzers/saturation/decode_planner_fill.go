package saturation

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchDecodeAtPlannerFill is the replay switch that prices a decode replica
// at the fill the capacity planner prices it at, read through the planner's
// own reader (audit row 4, issue llm-d-incubation/llm-d-scaling-manager#169).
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
// capacity is the KV it holds at the planner's fill (plannerFill), on a
// whatif.Decode of the variant's line, band, KV per request and batch cap:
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
// Never above k1. With no trusted line, or a refusal, the k1/k2 path stands.
//
// k2 itself is not changed: it is computed, recorded, persisted and published
// as before, and the capacity store keeps min(k1, k2). Only the capacity the
// replica is priced at this cycle reads the planner's fill.
//
// Off from the constructor, on in the planner (learnreplay.PlannerSwitches),
// which prices decode from the same reader.
const SwitchDecodeAtPlannerFill = "decode-at-planner-fill"

// boundPlannerFill is the replica-capacity-decision line's boundBy where
// SwitchDecodeAtPlannerFill priced the replica.
const boundPlannerFill = "planner-fill"

// decodePlannerCapacity is the KV, in tokens, a decode replica holds at the
// planner's fill (SwitchDecodeAtPlannerFill), or 0 where that does not price
// it: the switch off, not decode, a line it may not be held at, or a fill the
// reader refuses. kvReq and outputTokens are the fleet's shape, replicaCap
// the replica's batch cap over its engine ranks.
func (c *cycle) decodePlannerCapacity(rm domain.ReplicaMetrics, kvReq, outputTokens float64, replicaCap int64) int64 {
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
	params := engineParamsFor(c.a, c.input.Namespace, c.input.ModelID, variant)
	if params.SpeculatesPerStep() && !c.a.itlPerToken {
		return 0
	}
	fill, ok := plannerFill(c.itlModels[variant], c.cfg, float64(rm.TotalKvCapacityTokens), kvReq, outputTokens,
		replicaCap, sloTPOTTarget(c.cfg))
	if !ok {
		return 0
	}
	return int64(fill * float64(rm.TotalKvCapacityTokens))
}

// decodePlannerCapacityFor is decodePlannerCapacity at the batch cap the
// derived k2 is priced at (pricingBatchCap, read without stamping its use)
// over the replica's engine ranks. A replica whose cap is unread (no engine
// parameters) is bounded by the band's top alone, as the derived mu prices it
// (whatif.DeriveMuAtCap reads a zero cap as none): the planner's reader
// would otherwise refuse it (NoBatchCap) and leave the k2 to price it.
func (c *cycle) decodePlannerCapacityFor(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) int64 {
	if !c.a.decodeAtPlannerFill {
		return 0
	}
	batchCap := c.a.pricingBatchCapFor(c.input.Namespace, c.input.ModelID, rm.VariantName, params,
		c.cfg.EnableBatchCapLearning, false)
	replicaCap := int64(math.MaxInt64)
	if batchCap.perRank > 0 {
		replicaCap = batchCap.perRank * int64(max(rm.Ranks(), 1))
	}
	return c.decodePlannerCapacity(rm, kvReq, outputTokens, replicaCap)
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
