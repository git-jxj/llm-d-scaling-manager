// Runs replay mode's page functions (internal/whatifapi/page/replay.js) on
// the day plan and the backtest the CLI's goldens hold: the badge names the
// source, the cycle of all and the time; the Live window ends at the cursor,
// so that nothing past it is drawn and the readouts are the latest at or
// before it; and the Live check fits on a snapshot before the window. Called
// by hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-replay.mjs [scenario.js dayplan.js panel.js replay.js day.json backtest.json]
import fs from "node:fs";
import vm from "node:vm";

const [scen, day, pan, rep, dayGolden, btGolden] = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "internal/whatifapi/page/panel.js",
  process.argv[5] || "internal/whatifapi/page/replay.js",
  process.argv[6] || "cmd/capacity-planner/testdata/day-plan-ols-sweep-json.golden",
  process.argv[7] || "cmd/capacity-planner/testdata/backtest-q32-split-json.golden",
];
const ctx = vm.createContext({URLSearchParams});
for (const f of [scen, day, pan, rep]) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const {panelLive, panelLatencyNow, replayBadge, replayFiguresNote, replayWindow, replayClip, replayFitRequest} = ctx;
const dayPlan = JSON.parse(fs.readFileSync(dayGolden, "utf8"));
const bt = JSON.parse(fs.readFileSync(btGolden, "utf8"));

let passed = 0;
const failures = [];
function check(name, ok, detail) {
  if (ok) passed++;
  else failures.push(name + (detail === undefined ? "" : ": " + detail));
}
const iso = t => new Date(t * 1000).toISOString().replace(/\.000Z$/, "Z");

try {
  const ready = {status: "ready", source: "day.jsonl.gz", cycle: 1441, totalCycles: 5761, at: "2026-11-18T00:40:00Z", speed: 60, paused: false,
    windowSeconds: 3600, snapshots: [121, 242, 363, 5761], figuresCycle: 1331, figuresAt: "2026-11-18T00:12:30Z",
    inputs: {selfCheck: false, source: {kind: "recording", name: "day.jsonl.gz", cycle: 1331}}};
  check("the badge names the source, the cycle of all and the time", replayBadge(ready) === "REPLAY: day.jsonl.gz, cycle 1441 of 5761 (00:40 UTC), 60×", replayBadge(ready));
  check("a paused cursor says so", /, paused$/.test(replayBadge(Object.assign({}, ready, {paused: true}))), replayBadge(Object.assign({}, ready, {paused: true})));
  const warm = replayBadge({status: "warming", source: "day.jsonl.gz", warmingSeconds: 93.4});
  check("warming is a state of its own, with how long", /^REPLAY: day\.jsonl\.gz, warming: .*93 s/.test(warm), warm);
  check("a failed open says why", /could not be opened: the recording broke/.test(replayBadge({status: "failed", source: "x", detail: "the recording broke"})));
  check("the figures name their snapshot", replayFiguresNote(ready) === "figures at the snapshot of cycle 1331 (00:12 UTC)", replayFiguresNote(ready));
  check("before the first snapshot the figures wait", /no snapshot/.test(replayFiguresNote(Object.assign({}, ready, {figuresCycle: 0}))));
  check("no window while warming", replayWindow({status: "warming"}) === null);

  // The window ends at the cursor, placed inside the goldens' span.
  const live = panelLive(dayPlan, bt, {I: 900, O: 300, h: 0.2});
  check("the goldens hold rows to clip", live.traffic.length > 10 && live.latency.length > 5, `${live.traffic.length} ${live.latency.length}`);
  const ts = live.latency.map(r => r.t).sort((a, b) => a - b);
  const t = ts[Math.floor(ts.length / 2)] + 1;
  const win = replayWindow({status: "ready", at: iso(t), windowSeconds: 1800});
  check("the window is the 30 min ending at the cursor", win.t1 === t && win.t0 === t - 1800, JSON.stringify(win));
  const cut = replayClip(live, win);
  check("the chart's span is the window", cut.t0 === win.t0 && cut.t1 === win.t1);
  check("no traffic row past the cursor", cut.traffic.every(r => r.t < t), cut.traffic.map(r => r.t).join(","));
  check("no latency step past the cursor", cut.latency.every(r => r.t < t));
  check("nothing older than the window", cut.traffic.concat(cut.latency).every(r => r.t >= t - 1800));
  check("the clip keeps the steps inside", cut.latency.length > 0 && cut.latency.length < live.latency.length, `${cut.latency.length} of ${live.latency.length}`);
  check("the full view is left as it was", live.latency.length === bt.steps.length);
  const stat = Object.keys(cut.latency.find(r => Object.keys(r.ttft).length).ttft)[0];
  const now = panelLatencyNow(cut, "ttft", stat, {});
  const later = live.latency.filter(r => r.t >= t);
  check("the readout is the latest step at or before the cursor", now && now.t < t && (later.length === 0 || now.t < later[0].t), now && now.t);
  check("the readout out of replay is the source's last", panelLatencyNow(live, "ttft", stat, {}).t >= now.t);

  check("the fit is the window's earlier edge when the server names it", replayFitRequest(Object.assign({}, ready, {fitInputs: {source: {cycle: 121}}})).source.cycle === 121);
  const first = replayFitRequest(ready);
  check("else the first snapshot before the figures", first.source.cycle === 121 && first.source.name === "day.jsonl.gz" && first.selfCheck === false, JSON.stringify(first));
  check("the figures' own request is left as it was", ready.inputs.source.cycle === 1331);
  check("no fit at the first snapshot", replayFitRequest(Object.assign({}, ready, {figuresCycle: 121})) === null);
} catch (e) {
  failures.push("threw: " + (e.stack || e));
}

if (failures.length) {
  console.error(`check-planner-replay: ${failures.length} failed, ${passed} passed`);
  for (const f of failures) console.error("  FAIL " + f);
  process.exit(1);
}
console.log(`check-planner-replay: ${passed} checks passed`);
