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
  4 s; with the v2 models at the guide's lab setting (`--experimental-ttft=v2 --experimental-tpot=v2` with a
  2 h fit window), 3 to 5 s; on a 24-hour production recording with the v2 models at the in-cluster setting,
  7 minutes. The in-cluster setting was measured on the production recording only.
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

- **Opening a source.** Decoding the recording is about half of it. `learnrec.Unmarshal` is 30 to 38% of the
  inputs CPU, and that includes the `json.Valid` it calls on what it decodes (`learnrec/decode.go`).
  `encoding/json.Valid` is 21 to 26% in all, and part of it sits outside `Unmarshal`: the reader validates each
  line a second time in `canonicalEnvelope` (`learnrec/read.go`). The profiles were not split by caller, so the
  decode share is at least `Unmarshal`'s 30 to 38% and at most the two added, 51 to 64%; the sum counts the
  nested part twice, so it is an upper bound, not the share. Validating each line once is a cheap win of its
  own, in phase C. The file is decoded once per pass, and there are four passes by default (the check, the model's resolve, the replay, the series) and six with the v2 models (their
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

- **Keyed by the source and the request's fit options.** A source is a recording name or a Prometheus
  namespace with its window. A fit also depends on options each request may set: `handleInputs` takes the
  self-check, the TTFT and TPOT models, the TPOT minimum fit steps and the main TTFT options from the request
  (`server.go`), and `inputsId` is the content id of what they resolve to. So a snapshot's key is (source,
  model, fit options). Only the server-default options are fitted ahead of time. A request with other options
  is a key of its own: it takes the 202 path below for that key, and that key's snapshot counts against the
  same memory bound and ages out the same way.
- **When a fit runs.** The fitter builds the default key's snapshot at server start for each recording in
  `--recordings` (in the order of the listing, newest first), when a recording appears or changes (size,
  modification time or file identity, as `recordingSource.unchanged` reads them), and as an upload lands. A
  Prometheus source is fitted when opened; which Prometheus sources refit on their own is bounded (see
  Memory and CPU).
- **A recording still being written.** A file that grows changes size every cycle, so "rewritten" cannot
  mean "cancel and restart": a 7-minute fit would never finish. A fit reads the prefix that existed when it
  started (the size it read at start) and publishes it with its `to`. A change during a fit does not cancel
  it; it schedules one refit, debounced to `--refit-interval`, after the running fit ends. Only a file
  replaced (its identity changed) or truncated below the prefix cancels a running fit.
- **Staged.** A snapshot is published in stages, each a new version:
  1. **replayed:** the state, the series and the inputs document, enough for every planner figure (1 to 4 s
     lab; about half of the production recording's 7-minute open);
  2. **models:** the v2 TTFT and TPOT fits added (the rest);
  3. **checked:** the self-check added.
  A plan priced on stage 1 says the experimental models are still fitting; it does not price them as
  abstained. A later stage shares its predecessor's replayed state, series and pricer by pointer, and adds
  only what it fitted; nothing is copied. The planner's own caches (curves, limits, plans for the v1 models)
  carry over from one stage to the next of the same fit, since the v1 inputs do not change between stages; a
  cache entry that reads a v2 model is keyed by the stage and does not.
- **Versioned.** A snapshot's id is the `inputsId` it would have today, plus its stage. Each carries
  `fittedAt`, the window it read (`from`, `to`, the last cycle) and the planner version. The source's
  *latest* is a pointer swapped atomically when a newer snapshot is complete; a snapshot is never edited.
- **One decode.** The fitter reads the file once, gunzipping and decoding each line once, and hands each
  event to every consumer (the check's hash, the model's resolve, the replay, the series, the v2 series) in one
  pass. Decoding is about half of an open today (see Measured: 30 to 64%, the profiles do not split it
  finer), done four to six times; decoding once instead of four times saves three quarters of it, so this
  alone should cut the replayed stage by a quarter to a half on the lab recordings. The memory rule stays: one
  line held at a time, never the file.
- **Opening is a lookup.** `POST /v1/inputs` looks the source up first. With a snapshot it answers from it in
  milliseconds, whatever the stage; a second open never replays.

### What the API returns while the first fit runs

- **The 202 is opt-in.** Scripts and remote clients call `POST /v1/inputs` today and expect the inputs
  document in a 200. That stays the default: without the opt-in, a request on a key with no snapshot waits for
  the fit, as it does today, and gets 200 or the error. A client opts in with `Prefer: respond-async` (RFC
  7240); the page sends it. The answer then says `Preference-Applied: respond-async`, so a client can tell. A
  blocking request still benefits: it joins the fit already running and gets the person-first priority below.
- With the opt-in, `POST /v1/inputs` on a key with no snapshot yet starts its fit (or joins it) and answers
  **202 Accepted** with `{"state": "fitting", "fitId": ..., "stage": "replay", "startedAt": ...,
  "expectedSeconds": ...}` and a `Location: /v1/fits/<fitId>` to poll. `GET /v1/fits/<fitId>` answers 202
  with the same body while the fit runs, and 303 to the inputs once a snapshot is published, or the error once
  it failed. A poller never re-POSTs the body. `expectedSeconds` is the last fit's time for this key, or the
  file's size times the server's measured rate; it is absent when neither is known. `Retry-After` says when
  to ask again. The page polls on it, shows the stage and the seconds, and keeps its cancel button. Phase D's
  release note lists the new header, status and endpoint; the inputs document itself does not change, so
  `SchemaVersion` does not move.
- With a snapshot at any stage, it answers 200 with the snapshot and its `stage`, `fittedAt` and age. A newer
  fit in progress is named (`refitting: true`), so the page can say so.
- `POST /v1/plan` with an `inputsId` that names an older snapshot of the same key still prices against that
  snapshot while it is held (see Memory and CPU for how many are), and its answer says a newer one exists
  (`newerInputsId`). The page re-prices the knobs on screen against the newer one and says the model moved;
  Compare can pin the old answer as A.
- **Consistency.** A plan, a size and a report always name the snapshot they priced (`inputsId`, `stage`,
  `fittedAt`). A response is never priced on one snapshot and labelled with another, and a plan mixes no two:
  the snapshot is read once, at the start, by pointer.
- **A failed fit is kept.** A fit that fails publishes no snapshot, and the previous snapshot stays the
  latest. The failure is kept per key, with its error, until the source changes (or the key ages out): a
  poller of that fit, and a later open of the same key, get the error, as a blocking open does today, rather
  than starting the fit again. An automatic refit of a failed key backs off, doubling from `--refit-interval`
  up to a day; a change to the source clears the failure and the backoff. So a broken 7-minute recording is
  fitted once per change, not once per `Retry-After`.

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
- **One scheduler for idle slots.** A person's plan spreading its corners (§2) and the pre-evaluator both
  draw on idle plan slots, through one scheduler. A person's plan wins: it takes idle slots first, and may
  cancel pre-evaluation to get them; pre-evaluation takes only what is left, up to `--prefetch-slots`.
- **Bounded.** The queue is per snapshot and at most 32 fleets. A new fit's snapshot cancels the old
  snapshot's queue and starts the new one's from the knobs last asked. A new stage of the same fit does not:
  its v1 entries carry over (§1, "Staged"), so the queue keeps them and adds only what reads a v2 model.

### 4. In cluster: never fit cold

In cluster the source is a Prometheus window, captured and replayed on each open today. Two things make the
first open warm:

- **The fitter runs from start-up** for the namespaces in `--allowed-namespaces`, on the last hour (or
  `--refit-window`), and keeps refitting every `--refit-interval`. The first person to open the page finds a
  snapshot.
- **Shared evidence (#540), off by default.** #540 splits what the controller keeps across a restart over two
  ConfigMaps, and the planner's start-up stage 0 reads both, in each allowed namespace:
  - `scaling-manager-learned-evidence`: the ITL readings, the below-band readings, the unsaturated exposure
    and the prefill minutes;
  - `scaling-manager-learned-state` (`v1`): the k2 readings (`K2`, `K2Args`, `K2Stash`) and the start samples
    (`StartCounted`, `StartSamples`), which #540 leaves there, and the forget tombstones (`Forgotten`).

  Stage 0 applies `v1`'s tombstones first, as #540's restore does: it drops a forgotten variant's evidence
  older than the forget, so a forgotten variant is never priced. The evidence store exists only with
  `LEARNED_STATE_SNAPSHOT` on and #540's step 1 switch on, and #540 ships step 1 off in the controller. So by
  default there is no evidence ConfigMap and no stage 0: the planner starts at stage 1, as in a lab. When
  either ConfigMap is absent or Forbidden, stage 0 is skipped and the reason logged once, not taken as empty
  evidence.
- **What stage 0 can price.** Neither ConfigMap holds the workload's rates or request shape, so stage 0
  cannot price a plan at the recorded load. It answers "the line and k2 are known, the load is not": the
  capacity at the recorded fleet and the ITL line, with the rate and the token shape left for the person to
  set, as the page does for an assumption a source refuses. Stage 0 is flagged (`FromSharedEvidence`) and is
  replaced by stage 1 when the window's replay completes. The v2 models still need the window's series; they
  arrive with stage 2.
- **Version rule.** #540 step 2 has the planner refit from evidence carried in a recording's restore event; a
  live reader of the ConfigMaps is new, and the controller and the planner can run different image versions.
  Stage 0 reads a document only at a format version it knows, and skips stage 0 on any other, logged; it never
  reads a newer document partly. This is added as an open question to #540, which owns the document's version.
- **RBAC.** The planner only reads: `get` on the two ConfigMaps by name, added to the capacity planner's Role.

### Memory and CPU

- **Memory.** A snapshot weighs what an inputs entry does today (`Resolved.Bytes`), and every snapshot of
  every key counts against the one bound, `--inputs-cache-size`. Per key there are at most three: the latest,
  the previous one while a plan or a page still holds it, and the one being built. The stages of one fit are
  one snapshot for this count, since a stage shares its predecessor's state by pointer and adds only its own
  fits.
  - **The building one is counted before it starts,** by an estimate: the last fit's `Resolved.Bytes` for this
    key, else the file's size times a bytes-per-file-byte ratio the server measures over the fits it has done
    (a fixed starting ratio, from phase A's benchmark, until it has one). A fit whose estimate does not fit
    after eviction is refused before it reads, and the refusal is the key's answer (kept as a failure, above).
  - **Eviction** drops the least recently opened key's previous snapshot first, then whole keys. A plan
    holding an evicted snapshot keeps it alive past the bound until the plan ends; the bound is what new fits
    are admitted against, not a hard ceiling on the heap.
  - Recordings in `--recordings` past the bound are fitted on first open, not at start-up.
- **CPU, and a person first.** Fitting runs on `--fit-workers` (default 1) goroutines, at most one fit per key
  at a time, below plan requests in priority: a fit yields between passes when every plan slot is taken.
  Pending fits are a queue, bounded (default 64 keys; past it a new key is answered 503 with `Retry-After`).
  A fit a person is waiting on (an open, blocking or 202) goes ahead of start-up fits and refits: it is put
  first, and a running start-up fit or refit yields to it at its next pass boundary and resumes later. So a
  person's open of another source starts within one pass of the fit running, not behind a lab directory's
  start-up queue. The production day's open is about 7.5 CPU-minutes on one core (about 9 with #526); at one
  worker that is the refit interval's floor for such a source, and the server says so in a warning at start-up
  when the last fit took longer than `--refit-interval`.
- **What refits on its own, bounded.** A fit outlives its request (a page leaving does not cancel it: another
  page will want the snapshot), so the work nobody cancels is capped:
  - only the server-default live window per allowed namespace (the last hour, or `--refit-window`) refits
    every `--refit-interval`; a window opened at other offsets, or an absolute window, is fitted once, and
    refitted only when opened again after its snapshot is older than the interval;
  - a key nobody has opened for `--fit-idle-expiry` (default 1 hour) is dropped, with its snapshots and its
    failure, and no longer refits;
  - a caller may start at most `--fits-per-caller` (default 4) fits of keys not held yet in a running
    `--refit-interval`; past it, its opens of new keys are answered 429 with `Retry-After`. The caller is the
    authenticated identity, else the client address.
- **Cancellation.** A fit is cancelled when its source is deleted or replaced (a new file identity), when its
  key is dropped, and at shutdown. A growing file is not cancelled (§1).

## Expected latency per interaction

From the measurements above, with a snapshot ready and the pre-evaluator caught up. "Cached" is the hit the
measurements show (1 to 3 ms). Where a move falls outside what was pre-evaluated, the second column.

| Interaction | Pre-evaluated | Not pre-evaluated, point first | Today |
| --- | --- | --- | --- |
| Open a source | 10-20 ms (a lookup) | 202 (opt-in) until the first fit: lab 0.5-2 s (one decode), prod about 3.5 minutes to stage 1 | lab 1-4 s, v2 3-5 s, prod 7 min |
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

Each phase ships alone and none changes a figure, only when it is priced. The parity and golden tests
(`TestServeParity`, `TestSizeAnswerIsThePlan`, the CLI goldens) must pass unchanged on every one. No phase
changes the API for an existing client either: the 202 is behind `Prefer: respond-async` (phase D), the point
behind `detail: "point"` (phase E), and stage 0 behind #540's switches (phase H).

| Phase | Ships | Tests |
| --- | --- | --- |
| A | Timing: a `Server-Timing` header on every response (resolve passes, fits, curves, limits, corners, search), and `BenchmarkPageSession` in `cmd/capacity-planner` driving the page's request order on the goldens | The header names each stage and its sum is within 5% of the handler's time; the benchmark's counts of curves and limits priced match `TestCaching`'s hooks |
| B | Reopen is a lookup: `POST /v1/inputs` keys a recording by name, size, modification time and file identity before resolving, and answers a source already held without replaying | A second open replays nothing (a pass hook counts 0) and returns the same bytes; a file rewritten in place is resolved again (`TestServeResolvesALargeRecordingWithoutHoldingIt`'s swap) |
| C | One decode: the resolve's passes fed from one read | Every golden's inputs and plans byte-identical; one pass counted per open; memory held to one line, as today's test holds it |
| D | The snapshot and the fitter: keys by source and fit options, start-up and on-change fits for recordings, staged publication, the opt-in 202 with `Location` and `GET /v1/fits/<id>`, `stage`, `fittedAt`, `newerInputsId`, person-first priority, kept failures with backoff, the caps on refits and fits per caller, idle expiry. Release note: the new header, status and endpoint | Without `Prefer`, an open blocks and answers 200 with today's bytes; with it, a source opened during its fit answers 202 then 200; a request with non-default fit options gets its own key and does not reuse the default snapshot; with a start-up fit running, a person's open of another source starts within one pass; a fit that fails leaves the previous snapshot, and its poller and a reopen get the error without a second fit; a file appended during its fit publishes the prefix with its `to` and is refitted once, after the debounce, not cancelled; a plan on an older snapshot prices on it and names the newer; a swap during a plan changes nothing in that plan; the memory bound refuses a fit before it reads, by the estimate; a caller past `--fits-per-caller` gets 429; an idle key is dropped and stops refitting |
| E | The point first (`detail: "point"`), the target off the curve, the corners and points in parallel on idle slots | A point plan equals the full plan's point figures byte for byte; the full plan is unchanged; with one slot a plan does not spread; a provisional target is replaced by the bisection's |
| F | The pre-evaluator: the queue around the knobs, lower priority, cancelled by a person's request | After the first plan, the neighbours' plans are cache hits; a person's request with every slot taken by pre-evaluation is served, not 503; a cancelled pre-evaluation caches nothing |
| G | Live sources: the default window per allowed namespace refits on an interval, other windows fit once, the page re-pricing on a newer snapshot | With a stub Prometheus whose window moves, a newer `inputsId` appears and the page's link carries the one priced; a window opened at another offset is fitted once and does not refit unopened |
| H | In cluster: fit from start-up, then stage 0 from the shared evidence once #540's step 1 ships | Stage 0 on the goldens' evidence and `v1` prices the line and k2 as the planner's estimators do on the same evidence; a variant tombstoned in `v1` is not priced; with either ConfigMap absent, or Forbidden, there is no stage 0 and the page starts at stage 1; a document at an unknown version is skipped; RBAC renders `get` on the two ConfigMaps by name alone |

## Not in scope

- **A faster processor-sharing tail.** It is the floor of every PS figure here, and engine work
  (`internal/signals/whatif`).
- **Fitting less.** The v2 fits and the replay are what they are; this moves them off the request path.
- **Fitting every option set ahead of time.** Snapshots are per source, model and fit options, as inputs
  are; only the server-default options are fitted before anyone asks (§1).

## Open questions

1. **202 or a stream?** A 202 with `Retry-After` needs no new transport and fits the page's retry rule
   (`retryDelay`). Server-sent events would show the stage as it moves. The proposal takes the 202.
2. **Stage 1 without the v2 models, on a server serving v2:** is a planner figure for a few minutes better
   than none? The proposal says yes, labelled; the alternative is to hold the page at 202 until stage 2.
3. **The refit interval for a Prometheus source.** Ten minutes is a guess; it should follow the fit's own time
   and the window's step.
4. **A live reader of #540's documents.** #540 defines the evidence for a recording's restore event, read by
   the same build that wrote it. Stage 0 reads the ConfigMaps live, across controller and planner versions,
   and skips a version it does not know (§4). Whether #540's document carries a version field a reader can
   check before it decodes, and how a newer controller announces a change, belongs in #540's open questions;
   phase H waits for that answer.
