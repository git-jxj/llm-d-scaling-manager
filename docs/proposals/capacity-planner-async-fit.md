# Capacity planner: fit in the background, price against a snapshot

**Status:** proposal, 2026-11-28. Nothing here is built. It extends
[the capacity planner](capacity-planner.md) and reads the evidence that
[shared evidence](shared-evidence-per-consumer-estimates.md) (#540) proposes to store.

**Audience:** contributors to `cmd/capacity-planner` (`serve.go`, `serve_inputs.go`, `serve_price.go`) and
`internal/whatifapi`. How the server is built today is in
[Capacity planner serve: internals](../developer-guide/capacity-planner-serve.md).

## The problem, from the page

Someone opens the planner and starts moving knobs. Today every step they take waits on work the server could
have done before they asked:

- **Opening a source replays it, every time.** `POST /v1/inputs` reads the recording, replays it, reads its
  series and fits the experimental models before it answers, and it does so again when the same source is
  opened a second time (`handleInputs` resolves before it looks anything up). On a lab recording that is 1 to
  4 s; with the v2 models on (`--experimental-ttft=v2 --experimental-tpot=v2`, the in-cluster setting), 3 to
  5 s; on a 24-hour production recording, 7 minutes.
- **The first move on a new fleet prices everything.** A new replica count, an assumption, or a first plan on a
  processor-sharing fleet prices 65 curve points and the limits at five corners of V_P and f before anything is
  drawn. That is 40 to 220 ms on most lab fleets, and 3 to 24 s on the fleets where processor sharing prices
  TTFT.
- **The page's own background questions compete with the user.** After the first plan the page asks for the
  report and two growth sizes (`startExecutive`). On the processor-sharing goldens one growth size took 6 to
  57 s, holding a plan slot.

The measurements are below. The user's ask is that the page always works with a fitted model, that fitting
runs elsewhere and updates it, and that what can be priced ahead of time is.

## Measured

Origin/main `d1e1e34e`, `capacity-planner serve` run in process with its real flags and handler, driven over
HTTP in the order the page sends its requests (`planner.js`: `start`, `loadInputs`, `plan`, `startExecutive`,
then the knobs, then size mode), one request at a time. One 22-core machine, one recording at a time, with
nothing else of the measurement running; other work on the machine held the load average at 9.5 to 14.3, so
at least 5 cores were idle beside the planner, whose pricing runs on one. Wall and CPU time agreed within 15%.
Recordings: the goldens' worked fleets (`ols-sweep` model-02, `throughput-sweep`), six lab recordings from two
GPU runs (P/D and aggregated arms), and one 24-hour production recording. Each request carries a CPU profile.
The harness and its rows are kept outside the repository.

Milliseconds, wall. "Lab" is the lab recordings that priced. "W2p" is the lab fleet whose `a` and ITL B the page
user must assume, and on which processor sharing prices TTFT. "PS" is the goldens' worked fleets with V_P
assumed. "Prod" is the production recording with the v2 models; its knobs were measured only in an earlier run
at load average 70, so they are process CPU from that run.

| Interaction | Lab, default | W2p, default | PS goldens | Lab, v2 (2 h fit window) | Prod, v2 |
| --- | --- | --- | --- | --- | --- |
| `GET /v1/sources` | 1-7 | 1-3 | 1-3 | 1-3 | 1-5 |
| `POST /v1/inputs`, first open | 1,030-3,030 | 3,710 | 375-650 | 3,220-3,920 | 416,000 |
| `POST /v1/inputs`, same source again | 1,010-2,960 | 3,630 | 310-460 | 3,030-4,100 | as first open |
| first `POST /v1/plan` | 8-84 | 4,770 (a and B assumed) | 5,090-6,270 (V_P assumed) | 39-74 | 2,070 |
| rate drag, each move | 4-11 | 80-224 | 42-128 | 6-13 | 150-300 (CPU) |
| target change | 9-94 | 101-134 | 1,790-3,060 | 10-60 | 870-1,120 (CPU) |
| replica-count change | 41-217 | 4,120-11,860 | 2,760-24,290 | 33-151 | 4,940-5,620 (CPU) |
| assumption change (V_P) | 34-154 | | 3,450-4,390 | 34-50 | 190-230 (CPU) |
| `POST /v1/size` | 13-178 | 373-427 | 670-25,930 | 12-192 | 1,340-1,460 (CPU) |
| page's growth sizes, each | 12-191 | 399-464 | 6,080-57,120 | 15-146 | 1,290-1,380 (CPU) |
| same scenario again (cache) | 1-3 | 1 | 2 | 1-2 | 1 |

Where the time goes, from the profiles (shares of the stage's CPU; they overlap):

- **Opening a source.** Decoding the recording is more than half of it: `learnrec.Unmarshal` 30 to 38% and
  `encoding/json.Valid` 21 to 26% of the inputs CPU. The file is decoded once per pass, and there are four
  passes by default (the check, the model's resolve, the replay, the series) and six with the v2 models (their
  own series passes, 11 to 18% each). The analyzers' own replay work is 10 to 19%. On the production recording:
  decode 38%, replay 34%, `json.Valid` 26%, the v2 TPOT series 18%, the v2 TTFT fit 16% (69 s, of which its
  held-out folds 2%), the v2 TTFT series 11%, the series 10%, the check 3%, the self-check under 1%. The
  planner's own figures need about 47% of it; the rest is the v2 models' passes and fits.
- **Pricing a fleet.** On every fleet that prices TTFT, 96 to 98% of a new fleet's CPU is the processor-sharing
  tail (`whatif.tailQuantile`, of which the incomplete gamma functions are 63 to 66%). The curves are 55 to 96%
  of it and the limits' `RateForTTFT` bisection the rest. The five corners of V_P and f (`pricedFleet.corners`)
  are 50 to 77% of it, so the point alone would cost a half to a quarter of a new fleet. A target change
  prices the limits alone (96 to 97% `priceLimits`). A size is its search (46 to 62%) and the plan at its answer
  (38 to 54%).
- **The ITL bands.** `whatif.BootstrapLines` is up to a third of a lab rate drag's few milliseconds and under 10%
  anywhere else.
- **The switches on in `PlannerSwitches`.** Replay with them all on and all off took the same time within the
  noise on three recordings, two runs each (on 5.6 and 7.5 s against off 5.6 and 6.0 s; 5.2 and 6.1 against 4.5
  and 6.8 s; 5.6 and 5.8 against 5.6 and 5.7 s).
- **#526's held-out fold spread** (not on main; its planner-side files applied to main). On the lab recordings
  it changes nothing: the v2 TTFT model abstains before its folds run. On the production recording it takes the
  TTFT fit from 69 s to 153 s CPU (2.2x), its held-out scoring from 9 s to 88 s (10x): about +19% of that open,
  all of it on the request path today.

So the costs are of two kinds. Fitting is minutes on a real window and does not depend on the knobs. Pricing
is milliseconds to tens of seconds per fleet, depends on the knobs, and is a single core's work today.

## The design

Four parts, in the order they pay:

1. a **fitted-model snapshot** per source, built in the background and swapped in atomically;
2. **request-path pricing against the snapshot only**, the point first and the band after;
3. **pre-evaluation while idle** around the knobs on screen, which the size search reuses;
4. **in cluster, a warm start** from the controller's shared evidence (#540).

### 1. A fitted-model snapshot per source

The snapshot is what an `inputsEntry` holds today (`internal/whatifapi/server.go`): the inputs document, the
replayed state's pricer, the series, the mixture and decode series, the engine flags, and the fitted v2 TTFT
and TPOT models. It is already immutable and keyed by content (`inputsId`). What changes is who builds it and
when.

- **A fitter per source.** A source is a recording name or a Prometheus namespace with its window. Its fitter
  builds a snapshot at server start for each recording in `--recordings` (in the order of the listing, newest
  first), when a recording appears or changes (size, modification time or file identity, as
  `recordingSource.unchanged` reads them), and, for a Prometheus source, every `--refit-interval` (default 10
  minutes) once it has been opened. An upload is fitted as it lands.
- **Staged.** A snapshot is published in stages, each a new version:
  1. **replayed:** the state, the series and the inputs document, enough for every planner figure (1 to 4 s
     lab; about half of the production recording's 7-minute open);
  2. **models:** the v2 TTFT and TPOT fits added (the rest);
  3. **checked:** the self-check added.
  A plan priced on stage 1 says the experimental models are still fitting; it does not price them as
  abstained.
- **Versioned.** A snapshot's id is the `inputsId` it would have today, plus its stage. Each carries
  `fittedAt`, the window it read (`from`, `to`, the last cycle) and the planner version. The source's
  *latest* is a pointer swapped atomically when a newer snapshot is complete; a snapshot is never edited.
- **One decode.** The fitter reads the file once, gunzipping and decoding each line once, and hands each
  event to every consumer (the check's hash, the model's resolve, the replay, the series, the v2 series) in one
  pass. Decoding is more than half of an open today, done four to six times; this alone should cut the
  replayed stage by about half on the lab recordings. The memory rule stays: one line held at a time, never the file.
- **Opening is a lookup.** `POST /v1/inputs` looks the source up first. With a snapshot it answers from it in
  milliseconds, whatever the stage; a second open never replays.

### What the API returns while the first fit runs

- `POST /v1/inputs` on a source with no snapshot yet starts its fitter (or joins it) and answers **202
  Accepted** with `{"state": "fitting", "stage": "replay", "startedAt": ..., "expectedSeconds": ...}`.
  `expectedSeconds` is the last fit's time for this source, or the file's size times the server's measured
  rate; it is absent when neither is known. `Retry-After` says when to ask again. The page polls on it, shows
  the stage and the seconds, and keeps its cancel button.
- With a snapshot at any stage, it answers 200 with the snapshot and its `stage`, `fittedAt` and age. A newer
  fit in progress is named (`refitting: true`), so the page can say so.
- `POST /v1/plan` with an `inputsId` that names an older snapshot of the same source still prices against
  that snapshot while it is held (the cache keeps the latest two per source), and its answer says a newer one
  exists (`newerInputsId`). The page re-prices the knobs on screen against the newer one and says the model
  moved; Compare can pin the old answer as A.
- **Consistency.** A plan, a size and a report always name the snapshot they priced (`inputsId`, `stage`,
  `fittedAt`). A response is never priced on one snapshot and labelled with another, and a plan mixes no two:
  the snapshot is read once, at the start, by pointer.
- A fit that fails publishes no snapshot; the error is the inputs' answer, as today, and the previous snapshot
  stays the latest.

### 2. Request-path pricing against the snapshot, the point first

Nothing on the request path fits or replays. Pricing is what is left, and most of it is the corners.

- **The point first.** A plan with `detail: "point"` prices the curves and the limits at the point estimate
  of V_P and f alone, and returns the curves, the limits and the steps with the span marked `pending`. The page
  draws it, then asks again without `detail` for the span, and draws the band when it comes. The corners are
  50 to 77% of a new fleet's cost, so the first answer comes two to four times sooner. A size probes with
  no span already (`sizeOn: point`), so it is unchanged.
- **A target from the curve first.** A target change reprices the limits by bisection. The cached curve
  already holds TTFT at 65 rates, so the page can be answered at once with the rate interpolated off the
  curve, marked provisional, and the bisection's answer replaces it. Point B stays the bisection's.
- **The corners in parallel.** The five corners and the 65 curve points are independent prices, run one after
  another today. The plan slots (`MaxPlans`, the CPU count) are one per plan. A plan that runs alone may spread
  its corners and points over idle slots: on this machine, five corners over five cores is the band at the
  point's cost.
- **Precomputed resample lines for the ITL bands.** `BootstrapLines` is computed per price today. The
  snapshot keeps the resampled lines (they depend on the readings, not the knobs), and a band reads them.

### 3. Pre-evaluation while idle

The caches are already keyed by what moves them: curves by the fleet's knobs, limits by the knobs, the targets
and the headroom, plans by scenario. A pre-evaluator fills them before the page asks.

- **What it prices, in order:** the recorded fleet at the page's defaults (the first plan); each role's count
  one up and one down; the TTFT and TPOT targets at the next steps of the slider (the limits only); the
  assumptions a source refuses, at the page's suggested values (V_P 30000 tokens/s, a 9 ms, the B from the
  floor); and, after the first plan, the page's report and the two growth sizes. Each at the point first, then
  the span.
- **Driven by the page.** Each plan the page asks for re-centres the queue on its knobs: a new fleet queues
  its neighbours, and stale entries are dropped. The size search prices its probes through the same limit cache,
  so a size near a fleet already explored finds most of its probes priced.
- **Lower priority than a person.** Pre-evaluation runs on at most `--prefetch-slots` (default half the plan
  slots), and a request from a person that finds no slot cancels the oldest pre-evaluation (its context) rather
  than waiting or answering 503. A pre-evaluation that is cancelled caches nothing, as a plan whose client left.
- **Bounded.** The queue is per snapshot and at most 32 fleets. A new snapshot cancels the old snapshot's
  queue and starts the new one's from the knobs last asked.

### 4. In cluster: never fit cold

In cluster the source is a Prometheus window, captured and replayed on each open today. Two things make the
first open warm:

- **The fitter runs from start-up** for the namespaces in `--allowed-namespaces`, on the last hour (or
  `--refit-window`), and keeps refitting every `--refit-interval`. The first person to open the page finds a
  snapshot.
- **Shared evidence (#540).** Once the evidence store exists, the planner's start-up stage 0 reads it: the ITL
  readings, the k2 readings and the unsaturated exposure, the prefill minutes and the start samples. That is
  enough for the planner's own estimators (#540 step 2) to price a plan in seconds, before the Prometheus
  window is captured. Stage 0 is flagged (`FromSharedEvidence`) and is replaced by stage 1 when the window's
  replay completes. The v2 models still need the window's series; they arrive with stage 2. The planner only
  reads the store: its RBAC is `get` on the one ConfigMap, added to the capacity planner's Role.

### Memory and CPU

- **Memory.** A snapshot weighs what an inputs entry does today (`Resolved.Bytes`, under
  `--inputs-cache-size`). Two per source at most: the latest and the one being built. The building one counts
  against the bound before it starts, so a fit that would not fit is refused before it reads, not after.
  Recordings in `--recordings` past the bound are fitted on first open, not at start-up.
- **CPU.** Fitting runs on `--fit-workers` (default 1) goroutines, at most one fit per source at a time, below
  plan requests in priority: a fit yields between passes when every plan slot is taken. The production day's
  open is about 7.5 CPU-minutes on one core (10 with #526); at one worker that is the refit interval's floor for such a source, and the
  server says so in a warning at start-up when the last fit took longer than `--refit-interval`.
- **Cancellation.** A fit is cancelled when its source is deleted or rewritten (and restarted on the new
  content), and at shutdown. A page leaving does not cancel a fit: another page will want the snapshot.

## Expected latency per interaction

From the measurements above, with a snapshot ready and the pre-evaluator caught up. "Cached" is the hit the
measurements show (1 to 3 ms). Where a move falls outside what was pre-evaluated, the second column.

| Interaction | Pre-evaluated | Not pre-evaluated, point first | Today |
| --- | --- | --- | --- |
| Open a source | 10-20 ms (a lookup) | 202 until the first fit: lab 0.5-2 s (one decode), prod about 3.5 minutes to stage 1 | lab 1-4 s, v2 3-5 s, prod 7 min |
| Reopen it | 10-20 ms | 10-20 ms | as the first open |
| First plan | cached | lab 5-40 ms; PS and W2p 1.3-3 s, then the band | lab 8-84 ms; PS 5-6 s; W2p 4.8 s; prod 2 s |
| Rate drag | unchanged: lab 4-11 ms, PS and W2p 40-220 ms | the same | the same |
| Target change | cached at the next slider steps | provisional at once off the curve, exact in lab 10-100 ms, PS 1.8-3 s | lab 9-94 ms, PS 1.8-3.1 s |
| Replica count ±1 | cached | lab 15-110 ms, PS and W2p 1-12 s | lab 41-217 ms, PS 2.8-24 s, W2p 4-12 s |
| Assumption change | cached for the suggested values | lab 10-80 ms, PS 1-2.2 s | lab 34-154 ms, PS 3.5-4.4 s |
| `POST /v1/size` near the fleet | most probes cached | as today, less the probes cached | lab 13-178 ms, W2p 0.4 s, PS 0.7-26 s |
| Page's growth sizes | priced while idle, off the person's slots | the same | lab 12-191 ms, PS 6-57 s, each holding a plan slot |

The PS figures are the slowest the planner prices today; a faster tail price is engine work this does not
change. It changes when the cost is paid and who waits for it.

## Phases

Each phase ships alone and is behind nothing: none changes a figure, only when it is priced. The parity and
golden tests (`TestServeParity`, `TestSizeAnswerIsThePlan`, the CLI goldens) must pass unchanged on every one.

| Phase | Ships | Tests |
| --- | --- | --- |
| A | Timing: a `Server-Timing` header on every response (resolve passes, fits, curves, limits, corners, search), and `BenchmarkPageSession` in `cmd/capacity-planner` driving the page's request order on the goldens | The header names each stage and its sum is within 5% of the handler's time; the benchmark's counts of curves and limits priced match `TestCaching`'s hooks |
| B | Reopen is a lookup: `POST /v1/inputs` keys a recording by name, size, modification time and file identity before resolving, and answers a source already held without replaying | A second open replays nothing (a pass hook counts 0) and returns the same bytes; a file rewritten in place is resolved again (`TestServeResolvesALargeRecordingWithoutHoldingIt`'s swap) |
| C | One decode: the resolve's passes fed from one read | Every golden's inputs and plans byte-identical; one pass counted per open; memory held to one line, as today's test holds it |
| D | The snapshot and the fitter: start-up and on-change fits for recordings, staged publication, 202 while fitting, `stage`, `fittedAt`, `newerInputsId` | A source opened during its fit answers 202 then 200; a plan on an older snapshot prices on it and names the newer; a swap during a plan changes nothing in that plan; a fit that fails leaves the previous snapshot; memory bound refuses a fit before it reads |
| E | The point first (`detail: "point"`), the target off the curve, the corners and points in parallel on idle slots | A point plan equals the full plan's point figures byte for byte; the full plan is unchanged; with one slot a plan does not spread; a provisional target is replaced by the bisection's |
| F | The pre-evaluator: the queue around the knobs, lower priority, cancelled by a person's request | After the first plan, the neighbours' plans are cache hits; a person's request with every slot taken by pre-evaluation is served, not 503; a cancelled pre-evaluation caches nothing |
| G | Live sources: Prometheus refit on an interval, the page re-pricing on a newer snapshot | With a stub Prometheus whose window moves, a newer `inputsId` appears and the page's link carries the one priced |
| H | In cluster: fit from start-up, then stage 0 from the shared evidence once #540's step 1 ships | Stage 0's figures on the goldens' evidence equal the planner's estimators' on the same evidence; RBAC renders `get` on the evidence ConfigMap alone |

## Not in scope

- **A faster processor-sharing tail.** It is the floor of every PS figure here, and engine work
  (`internal/signals/whatif`).
- **Fitting less.** The v2 fits and the replay are what they are; this moves them off the request path.
- **Several models per source.** Snapshots are per source and model, as inputs are.

## Open questions

1. **202 or a stream?** A 202 with `Retry-After` needs no new transport and fits the page's retry rule
   (`retryDelay`). Server-sent events would show the stage as it moves. The proposal takes the 202.
2. **Stage 1 without the v2 models, on a server serving v2:** is a planner figure for a few minutes better
   than none? The proposal says yes, labelled; the alternative is to hold the page at 202 until stage 2.
3. **The refit interval for a Prometheus source.** Ten minutes is a guess; it should follow the fit's own time
   and the window's step.
