// Runs replay mode's page functions (internal/whatifapi/page/replay.js) on
// the day plan and the backtest the CLI's goldens hold: the badge names the
// source, the cursor's time and whether it plays, and a play asked keeps
// showing until the server agrees; the note names the planner the figures
// are, by time, and the next update; each snapshot names its state; the Live
// window ends at the cursor, so that nothing past it is drawn and the
// readouts are the latest at or before it; and the Live check prices on the
// figures' own snapshot. Called by hack/check-planner-scenarios.sh.
//
// Usage: node hack/check-planner-replay.mjs [scenario.js dayplan.js panelcore.js replay.js day.json backtest.json]
import fs from "node:fs";
import vm from "node:vm";

const [scen, day, pan, rep, dayGolden, btGolden] = [
  process.argv[2] || "internal/whatifapi/page/scenario.js",
  process.argv[3] || "internal/whatifapi/page/dayplan.js",
  process.argv[4] || "internal/whatifapi/page/panelcore.js",
  process.argv[5] || "internal/whatifapi/page/replay.js",
  process.argv[6] || "cmd/capacity-planner/testdata/day-plan-ols-sweep-json.golden",
  process.argv[7] || "cmd/capacity-planner/testdata/backtest-q32-split-json.golden",
];
const ctx = vm.createContext({URLSearchParams});
for (const f of [scen, day, pan, rep]) vm.runInContext(fs.readFileSync(f, "utf8"), ctx, {filename: f});
const {panelLive, panelLatencyNow, replayBadge, replayFiguresNote, replayWindow, replayClip, replayBacktestRequest, replayFitNote,
  replayPlaying, replaySettled, replayPlayMove, replaySnapshots} = ctx;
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
    inputs: {selfCheck: false, source: {kind: "recording", name: "day.jsonl.gz", cycle: 1331}}, nextCycle: 1452, nextAt: "2026-11-18T00:42:45Z",
    snapshotStates: [{cycle: 1331, at: "2026-11-18T00:12:30Z", status: "held", fitSeconds: 41.2},
      {cycle: 1452, at: "2026-11-18T00:42:45Z", status: "fitting"}, {cycle: 5761, at: "2026-11-18T18:40:00Z", status: "queued"}],
    readSeconds: 63.4};
  const paused = Object.assign({}, ready, {paused: true, speed: 0});
  check("the badge names the source, the cursor's time and the speed", replayBadge(ready) === "REPLAY: day.jsonl.gz at 00:40 UTC, playing at 60×", replayBadge(ready));
  check("the badge names no cycle, so it reads as one time", !/cycle/.test(replayBadge(ready)), replayBadge(ready));
  check("a paused cursor says so", /, paused$/.test(replayBadge(paused)), replayBadge(paused));
  const warm = replayBadge({status: "warming", source: "day.jsonl.gz", warmingSeconds: 93.4});
  check("warming is a state of its own, with how long", /^REPLAY: day\.jsonl\.gz, reading the recording once \(93 s/.test(warm), warm);
  check("a failed open says why", /could not be opened: the recording broke/.test(replayBadge({status: "failed", source: "x", detail: "the recording broke"})));
  check("the note names the planner by its time, and the next update", replayFiguresNote(ready) === "showing the planner as of 00:12 (next update 00:42)", replayFiguresNote(ready));
  const waiting = Object.assign({}, ready, {cycle: 1460, waitingCycle: 1452, nextCycle: 5761, nextAt: "2026-11-18T18:40:00Z"});
  check("a cursor past a snapshot not fitted yet waits for it, on the one held", replayFiguresNote(waiting) ===
    "showing the planner as of 00:12 (next update 18:40); waiting for the fit of 00:42", replayFiguresNote(waiting));
  check("with none held, the figures wait for the fit", /^waiting for the fit of the planner as of 00:42/.test(replayFiguresNote(Object.assign({}, waiting, {figuresCycle: 0}))));
  check("before the first snapshot the figures wait", /no snapshot/.test(replayFiguresNote(Object.assign({}, ready, {figuresCycle: 0, waitingCycle: 0}))));
  check("no window while warming", replayWindow({status: "warming"}) === null);

  // Each snapshot names its state, and how many are ready.
  const snaps = replaySnapshots(ready);
  check("the snapshots' summary", snaps.summary === "snapshots 1 of 3 ready, recording read in 63 s", snaps.summary);
  check("each snapshot by its time and state", snaps.items.map(s => s.text).join(" | ") === "00:12 ready | 00:42 fitting | 18:40 queued",
    snaps.items.map(s => s.text).join(" | "));
  check("a held snapshot says how long its fit took", /fitted in 41\.2 s/.test(snaps.items[0].title), snaps.items[0].title);
  check("no snapshots while warming", replaySnapshots({status: "warming"}).items.length === 0);

  // A play asked shows at once and stays while its move is on its way: a
  // poll that still reads the cursor paused does not turn it back, and a
  // second press reads what the button shows.
  const play = replayPlayMove(paused, null);
  check("Play on a paused cursor plays at 1×", play.body.speed === 1 && play.intent.playing, JSON.stringify(play));
  const tenX = {playing: true, speed: 10};
  check("10× pressed shows playing before the server answers", replayPlaying(paused, tenX) && replayBadge(paused, tenX) === "REPLAY: day.jsonl.gz at 00:40 UTC, playing at 10×",
    replayBadge(paused, tenX));
  check("a stale poll while the move is on its way keeps the intent", replaySettled(paused, tenX) === tenX);
  check("the button then reads Pause, so a press pauses", replayPlayMove(paused, tenX).body.speed === 0);
  const sent = Object.assign({}, tenX, {sent: true});
  check("once sent, a server that agrees drops the intent", replaySettled(Object.assign({}, ready, {speed: 10}), sent) === null);
  check("once sent, a stale paused state keeps it until the server agrees", replaySettled(paused, sent) === sent);
  check("a cursor at the end drops it", replaySettled(Object.assign({}, paused, {cycle: 5761}), sent) === null);
  check("with no intent, the server's state shows", replayPlaying(ready, null) && !replayPlaying(paused, null));

  // The window ends at the cursor, placed inside the goldens' span.
  const live = panelLive(dayPlan, bt, {I: 900, O: 300, h: 0.2});
  check("the goldens hold rows to clip", live.traffic.length > 10 && live.latency.length > 5, `${live.traffic.length} ${live.latency.length}`);
  const ts = live.latency.map(r => r.t).sort((a, b) => a - b);
  const t = ts[Math.floor(ts.length / 2)] + 1;
  const win = replayWindow({status: "ready", at: iso(t), windowSeconds: 1800});
  check("the window is the 30 min ending at the cursor", win.t1 === t && win.t0 === t - 1800, JSON.stringify(win));
  // A recording shorter than the window: 1 h recorded, a 6 h window. The
  // window starts at the recording's first cycle, so the charts fill their
  // width; the cursor still ends it.
  const t1h = Date.parse("2026-11-18T12:00:00Z") / 1000;
  const short = replayWindow({status: "ready", at: iso(t1h + 3600), firstAt: iso(t1h), windowSeconds: 6 * 3600});
  check("a 1 h recording in a 6 h window spans the recording", short.t0 === t1h && short.t1 === t1h + 3600, JSON.stringify(short));
  const midway = replayWindow({status: "ready", at: iso(t1h + 1200), firstAt: iso(t1h), windowSeconds: 6 * 3600});
  check("midway, the window is the recording so far", midway.t0 === t1h && midway.t1 === t1h + 1200, JSON.stringify(midway));
  const long = replayWindow({status: "ready", at: iso(t1h + 8 * 3600), firstAt: iso(t1h), windowSeconds: 6 * 3600});
  check("a recording longer than the window keeps the window", long.t0 === t1h + 2 * 3600 && long.t1 === t1h + 8 * 3600, JSON.stringify(long));
  const zero = replayWindow({status: "ready", at: iso(t1h + 3600), firstAt: "0001-01-01T00:00:00Z", windowSeconds: 6 * 3600});
  check("with no first cycle known, the window is the window", zero.t0 === t1h + 3600 - 6 * 3600, JSON.stringify(zero));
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

  // The Live check prices on the figures' own snapshot, in-sample, so every
  // view takes its models from one pick on one state.
  const req = replayBacktestRequest("sha256:fig");
  check("the Live check is the figures' own inputs, in-sample", req.inputsId === "sha256:fig" && req.inSample === true && !req.testInputsId && !req.split,
    JSON.stringify(req));
  const note = replayFitNote(ready);
  check("the Live note names the planner by time and the in-sample steps", /the planner as of 00:12, the one every figure on this page uses/.test(note) &&
    /Steps before 00:12 are ones it learned from \(in-sample\)/.test(note), note);
  // A slow answer to an older cursor read does not move the cursor back.
  const accept = vm.runInContext("typeof replayAccept === \"function\" ? replayAccept : () => true", ctx);
  const r = {applied: 0};
  check("cursor reads: the first answer stands", accept(r, 1) === true);
  check("cursor reads: a newer answer stands", accept(r, 3) === true);
  check("cursor reads: an older answer landing later is dropped", accept(r, 2) === false, JSON.stringify(r));
  check("cursor reads: the newest stays the one applied", r.applied === 3);

  // Live mode is the default: a server whose sources say no replay is never
  // asked for the cursor (out of replay mode v1/replay is a 404, a console
  // error in the browser). One that says replay is asked.
  const {replayMode, replayStart} = ctx;
  check("sources in live mode are not replay mode", !replayMode({prometheus: true, recordings: []}) && !replayMode(null) && !replayMode({replay: "yes"}));
  check("sources in replay mode are", replayMode({replay: true, recordings: ["day.jsonl.gz"]}));
  vm.runInContext("var apiCalls = []; api = async (m, p) => { apiCalls.push(m + \" \" + p); throw new Error(\"404\"); };", ctx);
  const livePage = {take() { throw new Error("live mode took the page over"); }};
  const liveStarted = await replayStart(livePage, {prometheus: true, namespaces: ["ns"], recordings: []});
  check("live mode: replayStart declines without asking the cursor", liveStarted === false && vm.runInContext("apiCalls.length", ctx) === 0,
    vm.runInContext("JSON.stringify(apiCalls)", ctx));
  const replayStarted = await replayStart(livePage, {replay: true, recordings: ["day.jsonl.gz"]});
  check("replay mode: replayStart asks the cursor", replayStarted === false && vm.runInContext("apiCalls.join()", ctx) === "GET v1/replay",
    vm.runInContext("JSON.stringify(apiCalls)", ctx));
} catch (e) {
  failures.push("threw: " + (e.stack || e));
}

if (failures.length) {
  console.error(`check-planner-replay: ${failures.length} failed, ${passed} passed`);
  for (const f of failures) console.error("  FAIL " + f);
  process.exit(1);
}
console.log(`check-planner-replay: ${passed} checks passed`);
