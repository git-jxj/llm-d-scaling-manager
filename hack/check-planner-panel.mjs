// Runs the capacity panel's functions (internal/whatifapi/page/panelcore.js) on
// the day plan and the backtest the CLI's goldens hold, and on figures made
// to stand for each case a figure can be in: every traffic quantity is drawn
// and C + U is lambda*I at every bucket, the latency charts draw measured
// against predicted on the window the traffic charts share, every figure
// names its model and source and never reads a bare "no result", the tied
// traffic boxes solve the sticky note's example and stop at a limit, and
// everything taken from an answer is escaped. Called by
// hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-panel.mjs [scenario.js dayplan.js panelcore.js day.json backtest.json]
import fs from "node:fs";
import vm from "node:vm";

const [scen, day, pan, dayGolden, btGolden] = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "internal/whatifapi/page/panelcore.js",
  process.argv[5] || "cmd/capacity-planner/testdata/day-plan-ols-sweep-json.golden",
  process.argv[6] || "cmd/capacity-planner/testdata/backtest-q32-split-json.golden",
];
const ctx = vm.createContext({URLSearchParams});
for (const f of [scen, day, pan]) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const {panelLive, panelTrafficCharts, panelLatencyChart, panelLatencyNow, panelProvenance, panelFigureText, panelFigureHTML, panelTieMove,
  panelTied, panelTieMix, panelGridFleets, panelGridRow, panelReplicaChart, panelWhy, panelTiming, panelCtx, panelFoot,
  panelSuggestedLabel, panelControllerReplicasNote} = ctx;
const dayPlan = JSON.parse(fs.readFileSync(dayGolden, "utf8"));
const bt = JSON.parse(fs.readFileSync(btGolden, "utf8"));

let passed = 0;
const failures = [];
function check(name, ok, detail) {
  if (ok) passed++;
  else failures.push(name + (detail === undefined ? "" : ": " + detail));
}
const near = (a, b, tol) => Math.abs(a - b) <= tol * Math.max(1, Math.abs(b));
// expectedBand is the band a predicted figure's fields say the panel shows,
// by the server's field contract (Figure.estimate, api.md): a bound none,
// a point's estimate band.spread from band.calibration, else the span over
// V_P and f where the figure carries sensitivity. Null where none applies.
function expectedBand(f) {
  if (!f) return null;
  const e = f.estimate;
  if (e && e.bound && e.value != null) return {band: null, bound: e.bound};
  if (f.value != null && e && e.band && e.band.spread != null) return {band: e.band.spread, from: e.band.calibration || "calibrated"};
  if (f.value != null && f.sensitivity) return {from: /V_P/};
  return null;
}
// bandMatches says the provenance p shows the band want names.
function bandMatches(p, want) {
  if (want.bound) return p.band == null && p.bound === want.bound;
  if (want.from instanceof RegExp) return p.band > 0 && want.from.test(p.bandFrom);
  return p.band === want.band && p.bandFrom === want.from;
}
const series = m => [...m.matchAll(/data-series="([^"]+)"/g)].map(x => x[1]);
const domain = m => (/data-t0="([^"]+)" data-t1="([^"]+)"/.exec(m) || []).slice(1).join("/");

try {
  // The goldens hold something to draw: a check that drew nothing would pass.
  check("the day plan golden has buckets", dayPlan.buckets && dayPlan.buckets.length > 5, dayPlan.buckets && dayPlan.buckets.length);
  check("the backtest golden has steps", bt.steps && bt.steps.length > 5, bt.steps && bt.steps.length);

  // The golden's engines cache no prefix (h = 0, so C = 0 and C + U = lambda*I
  // reads true of any U): a copy at a hit of 0.35 tests the identities.
  const hit = JSON.parse(JSON.stringify(dayPlan));
  for (const b of hit.buckets) if (b.shape && b.shape.prefixHitRate != null) b.shape.prefixHitRate = 0.35;
  const live = panelLive(hit, bt, {I: 900, O: 300, h: 0.2});
  check("a traffic row a bucket", live.traffic.length === dayPlan.buckets.length, `${live.traffic.length} vs ${dayPlan.buckets.length}`);
  check("a latency row a step", live.latency.length === bt.steps.length);
  const full = live.traffic.filter(r => r.lambda > 0 && r.C != null);
  check("buckets with every quantity", full.length > 3, full.length);
  check("C is lambda*I*h, above 0", full.every(r => r.C > 0 && near(r.C, r.lambda * r.I * r.h, 1e-9)));
  check("C + U is lambda*I at every bucket", full.every(r => near(r.C + r.U, r.lambda * r.I, 1e-9)));
  check("G is lambda*O at every bucket", full.every(r => near(r.G, r.lambda * r.O, 1e-9)));
  check("a bucket's own shape is read", full.some(r => r.shape === "bucket"));

  for (const mode of ["requests", "tokens"]) {
    const charts = panelTrafficCharts(live, mode);
    check(mode + ": four charts", charts.length === 4, charts.length);
    check(mode + ": each draws its series", charts.every(c => series(c.markup).includes(c.key)), charts.map(c => series(c.markup).join("+")).join(" "));
    check(mode + ": one crosshair each", charts.every(c => (c.markup.match(/class="pcross"/g) || []).length === 1));
  }
  const trafficDomain = domain(panelTrafficCharts(live, "requests")[0].markup);
  for (const kind of ["ttft", "tpot"]) {
    for (const stat of ["mean", "p50", "p90", "p95"]) {
      const m = panelLatencyChart(live, kind, stat, 1);
      const s = series(m);
      check(`${kind} ${stat}: measured and predicted drawn`, s.includes(`${kind}-${stat}-measured`) && s.includes(`${kind}-${stat}-predicted`), s.join(","));
      check(`${kind} ${stat}: on the traffic charts' window`, domain(m) === trafficDomain, domain(m) + " vs " + trafficDomain);
    }
  }
  check("the target is drawn", /class="ptarget" data-target="0.5"/.test(panelLatencyChart(live, "ttft", "p90", 0.5)));
  for (const role of ["prefill", "decode"]) {
    const s = series(panelReplicaChart(live, role));
    check(role + ": provided and suggested drawn", s.includes(role + "-provided") && s.includes(role + "-suggested"), s.join(","));
    check(role + ": why suggested differs says so", /provided/.test(panelWhy(live, role)), panelWhy(live, role));
  }
  const now = panelLatencyNow(live, "ttft", "p90", panelCtx(bt, null));
  check("the latest judged step's TTFT p90", now && now.prov.value != null, JSON.stringify(now));
  // Its band follows the field contract (api.md, latency estimates), not a
  // byte of the golden: a golden written with estimates on carries the
  // server's band, one written with them off the span over V_P and f.
  let nowFig = null;
  for (let i = live.latency.length - 1; i >= 0 && !nowFig; i--) {
    const p = live.latency[i].ttft.p90;
    if (p && !live.latency[i].excluded) nowFig = p.predicted;
  }
  const want = expectedBand(nowFig);
  check("the latest step's band is what its fields say", now && want && bandMatches(now.prov, want), JSON.stringify({want, got: now && now.prov}));
  // Each case of the contract, whatever the golden holds: the same figure
  // with no estimate, with a point's, and near the knee.
  const bare0 = JSON.parse(JSON.stringify(nowFig || {}));
  delete bare0.estimate;
  const vpf = panelProvenance(bare0, "ttft", {});
  check("with no estimate, its band is the span over V_P and f", bare0.sensitivity && vpf.band > 0 && /V_P/.test(vpf.bandFrom), JSON.stringify(vpf));
  const pt = panelProvenance({...bare0, estimate: {value: bare0.value, source: "model", band: {lo: 0.5, hi: 2, factor: 1.4, spread: 0.4, coverage: 0.8, calibration: "untested"}}}, "ttft", {});
  check("with a point's estimate, its band is the server's", pt.band === 0.4 && pt.bandFrom === "untested" && panelFigureText(pt).band === "±40 %", JSON.stringify(pt));
  const knee = {...bare0, value: 1.82, floor: 0.93, estimate: {value: 0.93, unit: "s", source: "model-near-knee", bound: "atLeast",
    reason: "near an uncertain knee (at 0.85 or more of the knee the model's queue term is not reliable); no band calibrated for it: at least its no-queue floor"}};
  const kp = panelProvenance(knee, "ttft", {});
  const kt = panelFigureText(kp);
  const kh = panelFigureHTML(kp);
  check("a near-knee TTFT is at least its floor", kt.value === "≥ 930 ms" && kt.band === "(near an uncertain knee)", JSON.stringify(kt));
  check("reads ≥ x (near an uncertain knee)", (kt.value + " " + kt.band) === "≥ 930 ms (near an uncertain knee)", kt.value + " " + kt.band);
  check("never a point or a ±", !/±/.test(kh) && !/1\.82/.test(kh) && kp.band == null && /data-bound="atLeast"/.test(kh), kh);
  check("and is no fallback: the model priced it", !kp.fallback && /model-near-knee/.test(kt.source), JSON.stringify(kt));
  const past = panelFigureText(panelProvenance({refused: {reason: "Saturated"},
    estimate: {value: 3.1, source: "bound", bound: "atLeast", reason: "past the load measured", band: {lo: 2.2, factor: 1.4, coverage: 0.8, calibration: "pooled"}}}, "ttft", {}));
  check("a trend's bound from below reaches down only", past.value === "≥ 3.10 s" && past.band === "(may read down to 2.20 s)", JSON.stringify(past));
  const under = panelFigureText(panelProvenance({refused: {reason: "Saturated"},
    estimate: {value: 0.4, source: "bound", bound: "atMost", band: {lo: 0, hi: 0.6, factor: 1.5, coverage: 0.8, calibration: "pooled"}}}, "ttft", {}));
  check("a bound from above reads ≤ and up only", under.value === "≤ 400 ms" && under.band === "(may read up to 600 ms)", JSON.stringify(under));

  // Every figure names its model and source, and never reads a bare "no result".
  const classic = panelProvenance({value: 0.02, unit: "s", band: {lo: 0.018, hi: 0.023}}, "tpot", {});
  check("a classic figure is classic", classic.model === "classic" && classic.source === "classic");
  check("its band is the bootstrap's", near(classic.band, 0.15, 1e-9) && /bootstrap/.test(classic.bandFrom), classic.band);
  check("why this model waits on the per-class table", /not yet available/.test(classic.why), classic.why);
  const v2 = panelProvenance({value: 0.8, flags: ["RankMixtureTTFT"]}, "ttft",
    {ttftModel: {model: "rank-mixture-nl-line"}, models: {ttft: {model: "rank-mixture-nl-line", reason: "validated for class R=pd"}}});
  check("a v2nl-line figure says so", v2.model === "v2nl-line", v2.model);
  check("and why it was chosen", v2.why === "validated for class R=pd", v2.why);
  check("a figure with no band says the band is not yet available", panelFigureText(v2).band === "band not yet available", panelFigureText(v2).band);
  const est = panelProvenance({value: 0.8, flags: ["RankMixtureTTFT"], estimate: {value: 0.8, source: "model", band: {lo: 0.6, hi: 1.0, spread: 0.25, coverage: 0.9, calibration: "class"}}}, "ttft", {});
  check("an estimate's band is the calibrated one", est.band === 0.25 && est.bandFrom === "class", JSON.stringify(est));
  check("printed as +-25 %", panelFigureText(est).band === "±25 %", panelFigureText(est).band);
  const fb = panelProvenance({refused: {reason: "Saturated", detail: "past the knee"},
    estimate: {value: 2.4, source: "trend", reason: "the model refused: Saturated; a line of the measured steps", band: {lo: 1.2, spread: 0.6, coverage: 0.9, calibration: "own-fit"}}}, "ttft", {});
  const fbt = panelFigureText(fb);
  check("a refused figure shows the fallback value", fb.fallback && fb.value === 2.4 && fb.source === "trend", JSON.stringify(fb));
  check("with its reason and its wider band", /Saturated/.test(fbt.note) && fbt.band === "±60 %" && /fallback/.test(fbt.source), JSON.stringify(fbt));
  const bare = panelFigureText(panelProvenance({refused: {reason: "NoPrefillCapacity", detail: "V_P unknown"}}, "ttft", {}));
  check("a refusal with no fallback still says why", /NoPrefillCapacity/.test(bare.note) && /not yet available/.test(bare.note), JSON.stringify(bare));
  check("never a bare no result", bare.note.length > 20);
  const abst = panelProvenance({value: 0.4}, "ttft", {ttftModel: {model: "rank-mixture-nl-line", abstained: "the window is short"}});
  check("a classic figure where v2 abstained says why", /abstained: the window is short/.test(abst.why), abst.why);
  const html = panelFigureHTML(panelProvenance({refused: {reason: "<script>x</script>", detail: ""}}, "ttft", {}));
  check("a reason is escaped", !html.includes("<script>") && html.includes("&lt;script&gt;"), html);

  // A provisional pick reads as a short chip, its reason on hover or in one
  // footnote per table, never repeated on every row.
  const provReason = "v2 for class cell R=pd,L=long (provisional: DEV evidence, not a scored verdict)";
  const provCtx = {models: {ttft: {model: "rank-mixture", provisional: true, reason: provReason},
    tpot: {model: "renewal-lognormal", provisional: true, reason: "TPOT v2 for class cell R=pd,L=long (provisional: DEV evidence)"}}};
  const pv = panelProvenance({value: 3.89, flags: ["RankMixtureTTFT"], estimate: {value: 3.89, source: "model", band: {spread: 0.49, calibration: "untested"}}},
    "ttft", provCtx, "p90");
  const pvt = panelFigureText(pv);
  check("a provisional v2 figure's chip is v2 · provisional", pvt.chip === "v2 · provisional", pvt.chip);
  check("its reason is the hover, not an inline note", pvt.why === provReason && pvt.note === "", JSON.stringify(pvt));
  const pvh = panelFigureHTML(pv);
  check("the chip carries the reason as its title", pvh.includes(`title="${provReason}"`) && !pvh.includes("pwhy"), pvh);
  const foot = panelFoot();
  const rows = [1, 2, 3].map(() => panelFigureHTML(pv, foot)).join("");
  check("three rows, one footnote", foot.notes.length === 1 && foot.notes[0] === provReason, JSON.stringify(foot.notes));
  check("each row marks it", (rows.match(/<sup class="pfn">1<\/sup>/g) || []).length === 3, rows);
  check("the reason reads once in the table", foot.html().split(provReason).length === 2 && rows.indexOf(">" + provReason) < 0, foot.html());
  const fbRow = panelFigureHTML(fb, foot);
  check("a fallback's reason is a footnote of its own", foot.notes.length >= 2 && /Saturated/.test(foot.notes[1]) && /<sup class="pfn">2/.test(fbRow),
    JSON.stringify(foot.notes));
  const plain = panelFigureText(panelProvenance({value: 0.02, flags: ["TPOTDistribution"], estimate: {value: 0.02, source: "model", band: {spread: 0.3}}}, "tpot",
    {models: {tpot: {model: "renewal-lognormal", reason: "TPOT v2, validated for class R=pd"}}}, "p90"));
  check("a pick not provisional has no provisional chip", plain.chip === "TPOT v2", plain.chip);

  // The TPOT mean where the class chose TPOT v2: the classic model priced
  // it, and the label and its reason say so.
  const mean = panelProvenance({value: 0.013, flags: ["AdaptedBandFloor"], estimate: {value: 0.013, source: "model", band: {spread: 0.61}}}, "tpot", provCtx, "mean");
  const mt = panelFigureText(mean);
  check("the mean's label is the classic mean beside TPOT v2", mt.chip === "classic mean (TPOT v2 prices percentiles)", mt.chip);
  check("and its reason is what priced, not the TPOT v2 pick", !/class cell/.test(mt.why) && /mean is the classic model/.test(mt.why), mt.why);
  check("not provisional: TPOT v2 did not price it", !mean.provisional);
  const p90 = panelFigureText(panelProvenance({value: 0.018, flags: ["TPOTDistribution"], estimate: {value: 0.018, source: "model", band: {spread: 0.35}}}, "tpot", provCtx, "p90"));
  check("a TPOT percentile is TPOT v2, provisional", p90.chip === "TPOT v2 · provisional", p90.chip);
  const meanNoPick = panelFigureText(panelProvenance({value: 0.013}, "tpot", {models: {tpot: {model: "", reason: "classic: no TPOT model validated for this class"}}}, "mean"));
  check("a classic pick's mean is plain classic", meanNoPick.chip === "classic" && /no TPOT model validated/.test(meanNoPick.why), JSON.stringify(meanNoPick));
  const gr = panelGridRow({fleet: {prefill: 5, decode: 11}, labels: []}, {ttft: {statistic: "p90", line: {atRate: {figure: pv && {value: 3.89, flags: ["RankMixtureTTFT"]}}}},
    tpot: {statistic: "mean", atRate: {figure: {value: 0.013}}}, limits: {fleet: {value: 24.4}}}, 13.3, provCtx);
  check("the candidate fleets read the plan's statistic", gr.tpot.meanOfClassic && gr.ttft.provisional, JSON.stringify({tpot: gr.tpot.model, ttft: gr.ttft.model}));

  // The tied boxes: the sticky note's example, then each rule and limit.
  const v = {lambda: 41.8, I: 5000, h: 0.84, O: 250};
  const t0 = panelTied(v);
  const u = panelTieMove(v, "U", 50240, {O: true}).v;
  check("U 33,440 -> 50,240 moves I to 5,401.9", near(u.I, 5401.9, 1e-4), u.I);
  check("and h to 0.7775", near(u.h, 0.7775, 1e-3), u.h);
  check("lambda, O and C held", u.lambda === 41.8 && u.O === 250 && near(panelTied(u).C, t0.C, 1e-9));
  const g = panelTieMove(v, "G", 2 * t0.G, {O: true}).v;
  check("G with O locked moves lambda", near(g.lambda, 83.6, 1e-9) && g.O === 250);
  check("and C and U scale with it", near(panelTied(g).C, 2 * t0.C, 1e-9));
  const g2 = panelTieMove(v, "G", 2 * t0.G, {lambda: true, O: false}).v;
  check("G with lambda locked moves O", near(g2.O, 500, 1e-9) && g2.lambda === 41.8);
  const g3 = panelTieMove(v, "G", 2 * t0.G, {lambda: true, O: true});
  check("G with both locked does not move, and says to unlock one", g3.v === null && /unlock/.test(g3.why), JSON.stringify(g3));
  const h = panelTieMove(v, "h", 1.5, {O: true});
  check("h stops at its limit", h.stopped && near(h.v.h, 0.99, 1e-6), JSON.stringify(h));
  const c = panelTieMove(v, "C", 1e9, {O: true});
  check("C stops where h reaches its limit", c.stopped && c.v.h <= 0.99 + 1e-9 && near(c.v.h, 0.99, 1e-3), JSON.stringify(c.v));
  const mix = panelTieMix({}, {v: u, touched: {h: true, I: true}});
  check("a moved prompt and hit go in the mix", mix.promptTokens === 5402 && near(mix.prefixHitRate, 0.7775, 1e-3), JSON.stringify(mix));
  const hOnly = panelTieMix({}, {v: u, touched: {h: true}});
  check("a moved hit sends the prompt it nets", hOnly.promptTokens === 5402 && hOnly.prefixHitRate != null, JSON.stringify(hOnly));
  check("an untouched one does not",JSON.stringify(panelTieMix({}, {v: u, touched: {}})) === "{}");

  // The grid: each candidate once, the provided and suggested named.
  const same = panelGridFleets({prefill: 2, decode: 4}, {prefill: 2, decode: 4}, true);
  check("provided = suggested is one row with both names", same[0].labels.join(",") === "provided,suggested" && same.length === 5, JSON.stringify(same));
  const one = panelGridFleets({prefill: 1, decode: 1}, {prefill: 1, decode: 1}, true);
  check("no fleet under one replica", one.every(x => x.fleet.prefill >= 1 && x.fleet.decode >= 1), JSON.stringify(one));
  const row = panelGridRow(same[0], {ttft: {line: {atRate: {figure: {value: 0.5}}}}, tpot: {atRate: {figure: {value: 0.02}}}, limits: {fleet: {value: 3}}}, 4, {});
  check("a fleet short of the rate misses", !row.meets && /misses/.test(row.verdict), row.verdict);
  const refusedRow = panelGridRow(same[0], {ttft: {line: {atRate: {figure: {refused: {reason: "Saturated"}}}}}, limits: {fleet: {refused: {reason: "NoPrefillCapacity"}}}}, 4, {});
  check("a fleet not priced says why", /not priced: NoPrefillCapacity/.test(refusedRow.verdict), refusedRow.verdict);

  // The suggested replicas: the planner's, labelled as the planner's, on a
  // source with no controller (the golden carries none); the controller's,
  // with the planner's as a faint comparison line, on one that has it.
  check("the golden carries no controller figure", !live.controller && live.traffic.every(r => r.controller == null));
  check("no controller: suggested is the planner's", live.traffic.every(r => r.suggested === r.planner));
  check("no controller: the line says it is the planner's", panelSuggestedLabel(live) === "planner (controller not on this source)", panelSuggestedLabel(live));
  check("no controller: no separate planner line", !series(panelReplicaChart(live, "decode")).includes("decode-planner"));
  check("no controller: the why names the planner", /by the planner/.test(panelWhy(live, "decode")), panelWhy(live, "decode"));
  check("no controller: the note says the controller's are not on this source", /not available on this source/.test(panelControllerReplicasNote(live)));
  const ctl = JSON.parse(JSON.stringify(hit));
  let carried = 0;
  for (const b of ctl.buckets) if (b.actual) { b.controller = {prefill: b.actual.prefill + 1, decode: b.actual.decode + 2}; carried++; }
  check("buckets to carry the controller's figure", carried > 3, carried);
  const cl = panelLive(ctl, bt, {I: 900, O: 300, h: 0.2});
  check("controller: the source has it", cl.controller === true);
  check("controller: suggested is the controller's", cl.traffic.every(r => r.suggested === r.controller));
  check("controller: the planner's is kept beside it", cl.traffic.some(r => r.planner && r.planner !== r.suggested));
  check("controller: the line says it is the controller's", panelSuggestedLabel(cl) === "suggested by the controller", panelSuggestedLabel(cl));
  for (const role of ["prefill", "decode"]) {
    const s = series(panelReplicaChart(cl, role));
    check(role + ": controller, planner drawn faint beside it", s.includes(role + "-suggested") && s.includes(role + "-planner") &&
      /class="pline planner"[^>]*data-series="[a-z]+-planner"/.test(panelReplicaChart(cl, role)), s.join(","));
    check(role + ": the why names the controller", /by the controller/.test(panelWhy(cl, role)) && !/at the SLO/.test(panelWhy(cl, role)), panelWhy(cl, role));
  }
  check("controller: never plain suggested", panelSuggestedLabel(cl) !== "suggested" && panelSuggestedLabel(live) !== "suggested");

  check("Server-Timing is read by stage", panelTiming(12.4, "resolve;dur=3.2, price;dur=7") === "priced in 12 ms (server: resolve 3 ms, price 7 ms)", panelTiming(12.4, "resolve;dur=3.2, price;dur=7"));
  check("without it the stages are not yet available", /not yet available/.test(panelTiming(12, "")));
} catch (e) {
  failures.push("threw: " + (e.stack || e));
}

if (failures.length) {
  console.error(`check-planner-panel: ${failures.length} failed, ${passed} passed`);
  for (const f of failures) console.error("  FAIL " + f);
  process.exit(1);
}
console.log(`check-planner-panel: ${passed} checks passed`);
