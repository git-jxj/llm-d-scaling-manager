# A shared knee: the lowest of every resource's limit

**Status:** proposed; nothing built. Part of the controller and capacity
planner convergence ([predicted latency in the controller](predicted-latency-in-controller.md),
rule #169: one model, two callers). The pieces it reuses are built: the
planner's decode and prefill knees (`internal/signals/whatif`), the
saturation analyzer's k1, k2, mu and step-budget cap
(`internal/engines/analyzers/saturation`), the tier-load price
(`whatif.TierLoad`, `slo-ttft-tier-load`) and the KV transfer queries
(`internal/collector/registration/kv_transfers.go`).

## The task

Give the controller and the planner **one knee** for each role: the request
rate at which one replica saturates. The knee is the **lowest** of the limits
set by each resource a replica spends. The saturation analyzer learns each
limit from its own series. The planner's day plan, its sizing and its panel,
and the controller's composite all read the same figure and the same "bound
by" name.

Today the two callers see different resources:

| Resource | Planner today | Controller today |
| --- | --- | --- |
| Compute and latency | decode knee from the ITL line (`whatif.KneeRate`), prefill knee from `V_P` (`whatif.PrefillKnee`) | mu, measured or derived from the ITL line; the prefill throughput bound |
| KV memory on the GPU | the band top, `Band.Hi x CapacityTokens` (`BoundBandTop`) | k1 = `kvCacheThreshold x` the KV capacity, k2 measured at saturation, `min(k1, k2)` |
| KV storage tier (CPU offload, peer tier) | the load time per cached token, inside TTFT only | nothing |
| KV transfer bandwidth (P to D, tier to GPU) | the load time per token, inside TTFT only | nothing |
| Batch and step budget | the batch cap, held to the step budget (`planner-cap-at-step-budget`, on) | the batch cap; the step budget only with `mu-at-step-budget`, off |

So a fleet whose CPU tier runs out, or whose transfer link fills, is priced
past its real knee by both. And the two callers can name different resources
for the same fleet.

## The rule

For a role `r` at the current mix:

```
knee_r = min over resources x of knee_r,x
bound_by_r = the x (or the x's, on a tie) that gave the minimum
```

- Every `knee_r,x` is in **requests per second per replica** at the current
  mix (prompt and output lengths, prefix hit). The planner's knees are already
  in that unit. Each resource converts its own unit (tokens, sequences, bytes a
  second) through the mix, as the sections below say.
- Each `knee_r,x` carries a **source**: `measured` (a saturation point was
  seen), `stated` (the engine's own configuration fixes it), `derived` (a
  model of the other learners), or `lower-bound` (never saturated; at least
  the most it carried). It also carries a band.
- **A lower bound is never the minimum on its own.** It is reported, and the
  planner marks its knee "at least" (the existing `PastLowerBoundKnee` refusal
  and the lower knee). It becomes `bound_by` only when it is lower than every
  measured, stated or derived limit, and then the knee keeps the flag.
- **The controller uses it as a floor, not a count.** Latency (the slo
  analyzer) sets the count. Saturation's need, `ceil(demand rate / (headroom x
  knee_r))`, is a floor on it. The composite already takes the largest need
  ([composite analyzer](composite-analyzer.md), step 1), so a floor needs no
  new combining rule. On scale-down the floor stops the fleet before any
  resource passes its knee.
- **The planner uses it as its knee.** `Basis.KneeRate`, the operating-point
  cap (`headroom x` the lower knee), the `Saturated` refusal and the panel's
  knee marker all read `knee_r`. `Basis.BoundBy` names the resource.

## What is new, and why each piece is needed

The rule is to reuse what exists ([analyzer-learner](analyzer-learner.md)
inventory, [shared evidence](shared-evidence-per-consumer-estimates.md)).
What this proposal adds:

| New | Why an existing one does not do it |
| --- | --- |
| Three `whatif.Bound` values: `kv tier`, `kv transfer`, `step budget` | `Bound` is the existing vocabulary for "what set a rate". These are values of it, not a new type |
| A `whatif` function that takes the per-resource limits and returns the minimum with its `Basis` | Today the minimum is written twice, once in `Decode.full()` and once in `computeReplicaCapacity`. One function is what makes the two callers agree |
| A tier mode of `prefill.FitHitModel` | The hit model is already Che's horizon over a reuse-gap law for the GPU cache. A second cache level is the same law with the tier's blocks. No new learner |
| A transfer-capacity window, kept beside the prefill throughput bound (`LowerBounds` in the snapshot) | It has the same shape as row 7 of the learner inventory: a window max that only rises while unsaturated. It reuses that fold and its persistence |
| One info query, `vllm:kv_offload_config_info`, read into `capacity.EngineParams` | It is the only series that states the tier's size in tokens and bytes. `cache_config_info` is read the same way today |
| A `resource` label on `llmsm_service_rate_per_replica`, and a `bound_by` label on its minimum series | The family is already the per-replica saturated rate. Five more series per variant and role. No new family |

Nothing else is new: no package, no learner, no metric family.

## The resources

### 1. Compute and latency

- **Unit.** Decode: `N_d x c / residence(ITL(k_full))`, the planner's knee
  formula. Prefill: the computed-token throughput `V_P` over the computed
  tokens per request.
- **Demand series.** Request rate, the computed-token rate
  (`vllm:request_prefill_kv_computed_tokens`), running requests, ITL.
- **Capacity.** The ITL line (saturation row 1, slo row 13, the controller's
  online per-token line `itl_per_token.go`), mu measured at saturation (row 5)
  or derived from the line (row 6), and `V_P` with its sources.
- **Learned or bounded.** Measured where a replica saturated (mu's `P1-obs`
  write), derived from the line otherwise, with the line's band.
- **Persistence.** The ITL B, its stash and held slope, and the mu window are
  already in the snapshot. The planner's v2 fits are not yet
  ([predicted latency in the controller](predicted-latency-in-controller.md),
  "Not built").
- **Change.** None to the models. The controller reads the planner's
  `whatif.KneeRate` and `PrefillKnee` with its live inputs, as the slo
  analyzer already does for TTFT and TPOT.

### 2. KV memory on the GPU

- **Unit.** Tokens a replica holds: `k = min(k1, k2)`. That is converted to a
  rate by the residence time, `slots = k / KV per request` and `rate = slots /
  residence`, the same conversion `Decode.full()` makes for the band top.
- **Demand series.** `vllm:kv_cache_usage_perc` times the stated size,
  `vllm:num_requests_running`, `vllm:num_requests_waiting_by_reason{reason="capacity"}`,
  `vllm:num_preemptions_total`.
- **Capacity series.** `vllm:cache_config_info` (`kv_cache_size_tokens`,
  `num_gpu_blocks`): stated and exact. k2 is the measured saturation point
  (row 3, KV-full events at `kvCacheThreshold`, `kvFull`); a borrowed k2 is a
  lower bound (row 4).
- **Learned or bounded.** `stated` for the physical size, `measured` for k2
  where a queue stood under a full cache, otherwise k1.
- **Persistence.** k2 and the borrowed k2 are in the snapshot, keyed by output
  bucket.
- **Change.** The planner reads k2 where one is measured (#169 items 1 and 3,
  as a mode of the k2 learner behind a saturation switch). Elsewhere it keeps
  the band top. That way a fleet that saturated before is priced at the fill
  where it saturated, not at the top of the fit range.

### 3. KV storage tier

A full tier has no knee of its own. When the tier is too small, its hit rate
falls, the computed tokens per request rise, and **the prefill knee falls**.
So this resource enters through the hit rate in the prefill limit:

```
knee_prefill,tier = V_P / computed tokens per request at hit(tier, rate, N)
```

- **Unit.** Tokens the tier holds a pod. Its effect is reported as a request
  rate, through the prefill compute.
- **Demand series.** `vllm:prompt_tokens_cached_by_source` (host, disk, p2p),
  `vllm:prompt_tokens_by_source`, `vllm:kv_offload_tiering_chunk_hits` and
  `_queries` by tier, the store rate `vllm:kv_offload_total_bytes{transfer_type="GPU_to_CPU"}`,
  the reuse gaps `vllm:kv_block_reuse_gap_seconds`, and the eviction idle
  time `vllm:kv_block_idle_before_evict_seconds`. LMCache's `lmcache_*`
  series where it is the connector.
- **Capacity series.** `vllm:kv_offload_config_info` (`cpu_kv_cache_size_tokens`,
  `cpu_kv_cache_size_bytes`, per tier): stated. Where only the flags are
  known, `EngineParams.KVOffloadingSize`.
- **Learned or bounded.** The tier's horizon is `T_tier = tier bytes / store
  bytes a second`: how long a block stays before it is overwritten. The hit
  model's tier mode reads the tier hit as `F(T_tier)` over the same reuse-gap
  law the GPU mode fits. A **measured** point is a hit that falls as the store
  rate rises at a steady mix. Without one, the hit at the plan's rate is
  `derived`, and the band is the model's band.
- **Persistence.** The hit model's fit, with the shared evidence
  ([shared evidence](shared-evidence-per-consumer-estimates.md)).
- **Why it matters.** On the production days below, the CPU tier served 9 to
  22% of prompt tokens while prefill computed only 2 to 4%. If the tier's
  share were computed instead, prefill compute would grow 3 to 10 times. That
  makes the tier the largest lever on the prefill knee that neither caller
  sees today.

### 4. KV transfer bandwidth

- **Unit.** Bytes a second, a pod, by transfer kind (`domain.KVTransferRate`:
  NIXL, offload load, tier read). It is converted through bytes per token and
  the tokens each request moves: `knee_x = bandwidth / (bytes per token x
  tokens moved per request)`.
- **Bytes per token.** Stated from the model config (`capacity.ModelConfig`):
  layers x KV heads x head dimension x 2 x dtype bytes, or layers x
  (`kv_lora_rank` + rope dimension) x dtype bytes for MLA. It is checked
  against the engine's own figure (`cpu_kv_cache_size_bytes /
  cpu_kv_cache_size_tokens`) and against the counters (`TierTransfer.BytesPerToken`,
  bytes moved over the tokens of the tier). On the production days the
  counters read 1.02 to 1.05 of the engine's figure for tier loads, but 0.66 to
  1.03 of it for P to D pulls. So the counters are the source, and the formula
  is the prior.
- **Demand series.** `vllm:nixl_bytes_transferred_sum`, `vllm:nixl_xfer_time_seconds_*`,
  `vllm:kv_offload_load_*`, `vllm:kv_offload_total_*`, `vllm:kv_offload_tiering_read_*`;
  the tokens moved come from `prompt_tokens_by_source{source="external_kv_transfer"}`
  and the tier sources.
- **Capacity.** No series states a link's bandwidth. The capacity is learned:
  - **measured**: the bytes a second stop rising while the transfer time per
    byte rises, at a steady mix. That is a queue on the link.
  - **lower bound** otherwise: the most bytes a second a pod carried, held as
    a window max that only rises, like the prefill throughput bound.
  - Do not read NIXL's transfer seconds a second as a utilization. Handles
    overlap, and it reached 4 to 6 seconds a second on the production days.
    The offload load's seconds a second do behave as a busy share (0.25 to
    0.46 at the busiest pod-minute).
- **Effect on TTFT.** Already priced by `whatif.TierLoad`
  (`SecondsPerRequest`, `WaitPerRequest`) under `slo-ttft-tier-load`. The knee
  adds the rate limit. The two read the same counters.
- **Persistence.** The window max in `LowerBounds`, keyed like the prefill
  bound, cleared by an args change or a forget.

### 5. Batch and step budget

- **Unit.** Sequences an engine rank runs a step:
  `whatif.StepBudgetCap(max_num_seqs, max_num_batched_tokens, k)`, then the
  decode knee formula at those slots. For prefill, `max_num_batched_tokens`
  is a ceiling on the computed tokens a step.
- **Demand series.** `vllm:num_requests_running`, `vllm:iteration_tokens_total`,
  `vllm:num_requests_waiting_by_reason{reason="capacity"}`.
- **Capacity.** Stated by the flags (`EngineParams`) and exact. There is
  nothing to learn. The check is that `running` plateaus at the cap.
- **Persistence.** None needed. It comes from the engine's arguments.
- **Change.** The controller's `mu-at-step-budget` follows the validated
  switch rule: run the lab check below, then turn it on. The planner already
  has it on.
- **Caution.** On the production days the prefill `iteration_tokens` mean per
  minute went past its stated 8192-token budget (p99 two to four times it).
  So that series counts more than the scheduler's budget, perhaps the
  context-parallel ranks or cached tokens. Do not read it as budget fill
  until a lab run explains it.

## How it reaches each caller

| Caller | Reads | Shows |
| --- | --- | --- |
| Planner day plan (`whatifapi/dayplan.go`) | `knee_r` per bucket | a bucket past the knee is refused under the existing term `decodeKnee`, or the prefill knee. Its `DayRefusal.Detail` names `bound_by` |
| Planner sizing (`replicas-to-slo`, at-replicas) | the operating-point cap from `knee_r` | `Basis.BoundBy` with the new values |
| Planner panel | `markers.decodeKnee`, `markers.prefillKnee` | the knee marker labelled with its resource, "at least" for a lower bound |
| Controller composite | saturation's need `ceil(rate / (headroom x knee_r))` | `llmsm_service_rate_per_replica{resource}` and `{bound_by}` |

The controller and the planner call the same function with the same learned
state, so a recording replayed through `learnreplay` gives the same `knee_r`
and `bound_by` as the live cycle. That is the parity test, the same one
[predicted latency in the controller](predicted-latency-in-controller.md)
uses.

## What the production days show

These are four production days of a large MoE model served P/D, with a CPU
tier and a peer tier on prefill. No resource came close to saturation:

| Resource | Closest approach |
| --- | --- |
| GPU KV, decode | fill p99 0.25 to 0.50, max 0.48 to 0.79; no capacity wait, no preemption |
| GPU KV, prefill | fill p99 0.37 to 0.44; at or above 0.95 in at most 3 per million samples |
| Batch, decode | running at most 31% of `max_num_seqs`; step tokens 3 to 6% of the budget |
| Batch, prefill | at its `max_num_seqs` in 0.4 to 1% of samples |
| CPU tier | chunk hit 0.88 to 0.96 a day (p05 a minute 0.55 to 0.85); the tier holds 2.6 to 3.8 hours of writes |
| Tier to GPU loads | busy share median 0.01 to 0.04, p99 0.09 to 0.19, max 0.25 to 0.36 a pod |
| NIXL, P to D | mean transfer 11 to 13 ms against a decode TTFT of 0.41 to 0.53 s (2.5 to 2.7%); no failed transfers |

On the same fleet, during the inventory, two aggregated models with small
caches did saturate their GPU KV: pod p99 fill 0.94 to 0.995, a capacity wait
in 9 to 16% of minutes, and preemptions over the day. So passive production
data can measure k2 for some models, but not the tier, the transfer or the
step budget. Those need lab runs.

## Validation

Each resource needs a run that saturates it, and a control run where it is
far from saturation:

| Resource | Saturating run | Control |
| --- | --- | --- |
| Compute and latency | existing goldens `ttft-saturated`, `ttft-staircase-*` (prefill); `ols-sweep`, `throughput-sweep` (decode) | the production days: `knee_r` and `bound_by` must not change |
| GPU KV | `ols-sweep`, `throughput-sweep` (1024 decode blocks), `pd-restart`; production aggregated models | the production P/D days |
| Step budget | **new**: a small model with a drafter (`k` of 1 to 3) and a step budget under `max_num_seqs x (1 + k)`, concurrency staircase; `running` must plateau at `ceil(budget / (1 + k))` | the same model at the default budget, where nothing must move |
| CPU tier | **new**: OffloadingConnector with a small tier (2 to 4 times the GPU KV), multi-turn prompts with a working set about 10 times the tier, a rate staircase. The tier hit must fall. Fit at one rate and pod count, predict at another | the same run with a tier larger than the working set |
| KV transfer | **new**: P/D, long prompts (32k to 128k), a rate staircase, with the transport held to one slow path (for example UCX over TCP) so the link saturates first. Bytes a second must plateau while the time per byte rises. Tier loads: the tier run above, read for the load busy share reaching 1 | the same with the fast transport |

Two rules from the existing protocol apply:

- **A negative control for each resource.** Every new limit must leave the
  four production days' knees unchanged, bit for bit, with the same
  `bound_by`. On the commit before the change, the saturating run must show
  today's knee past the measured one, and the failing figure goes in the PR.
- **Lower bounds stay honest.** On every run where a resource did not
  saturate, its lower bound must sit at or under the rate where the
  saturating run saw it saturate.

## Order of work

1. **The minimum, with today's resources.** The `whatif` function that takes
   the limits and returns `knee_r`, its `Basis` and `bound_by`. Use it in
   `Decode.full()` and `computeReplicaCapacity` with only compute, KV and
   batch cap. Goldens and planner answers stay byte-identical.
2. **Step budget.** Run the lab check, then turn `mu-at-step-budget` on in
   the controller. It is the cheapest piece: built in both, stated, nothing
   to learn.
3. **GPU KV.** The planner reads measured k2 (#169 items 1 and 3), behind a
   saturation switch. Evidence: the existing goldens and the production
   aggregated models.
4. **CPU tier.** The tier info query, the tier mode of `FitHitModel`, the
   hit's effect on the prefill knee, and the tier lab run. This is the
   largest lever on the production days.
5. **KV transfer.** Bytes per token from the counters with the config as
   prior, the capacity window, and the transfer lab run. The tier and
   transfer queries move from record-only to scaling cycles only for
   variants whose arguments name a connector or an offload
   (`EngineParams.KVConnector`, `KVOffloadingSize`), so other fleets pay
   nothing.
6. **Exposure.** The `resource` and `bound_by` labels, the panel marker, and
   the day plan's refusal detail.

Each step is its own PR, with a switch where it moves a figure, and the
recordings it needs listed in its description.

## Open questions

- **Which mix the knee is read at.** The planner reads it per bucket and the
  controller per cycle. The tier and transfer limits move with the prompt
  length more than the others do, so a bucket's own mix may be needed where
  the controller uses one window.
- **A link shared by pods.** A NIC or PCIe switch shared by several GPUs
  saturates for all of them together. The per-pod window cannot see that.
  It needs the node, which the collector does not read today.
- **The peer tier.** Its hit (0.46 to 0.55 a day) depends on other pods'
  tiers, so its horizon is the fleet's, not the pod's. The tier mode may need
  the pod count as an input, as the GPU hit model already has.
