// Replay mode (serve --replay): one recording played back as if it were
// live. The server holds the cursor (GET and POST v1/replay); the page polls
// it, shows the badge and the controls, loads the snapshot whose figures
// stand at the cursor (a reopen, a lookup), and draws the Live tab's window
// ending at the cursor. Every view prices on that snapshot, the Live check
// among them. Two pages load it, after panelcore.js: the planner's page and
// the capacity panel at /panel. Each hands replayStart its own part
// (REPLAY_PAGE): how it takes the source over, loads a snapshot, reads the
// Live window and draws it again.

// REPLAY_SPEEDS are the speed buttons: recorded seconds a wall second.
const REPLAY_SPEEDS = [1, 10, 60];

// REPLAY_POLL_MS is how often the page reads the cursor.
const REPLAY_POLL_MS = 1000;

// replay is replay mode's state: on once the server says it plays back;
// st the cursor last read; loaded the snapshot cycle loaded; seeking while
// the slider is held; intent the play or pause last asked, which the
// controls show until the server's cursor agrees with it.
const replay = {on: false, st: null, loaded: 0, loading: false, seeking: false, timer: 0, intent: null, page: null, seq: 0, applied: 0};

// replayAccept says a cursor read sent as number n (replay.seq) may stand,
// and marks it the newest that stands: the poll and a move both read the
// cursor, and a slow answer to an older read must not move it back.
function replayAccept(r, n) {
  if (n <= r.applied) return false;
  r.applied = n;
  return true;
}

// REPLAY_PAGE names what a page hands replayStart: take() takes the source
// over (the form says the recording); load(asked) loads the snapshot's
// inputs and returns the cycle it loaded, or null; live() reads the Live
// window on it; redraw() draws the window again at the cursor.
const REPLAY_PAGE = ["take", "load", "live", "redraw"];

// replayActive reports whether the page plays a recording back.
function replayActive() { return replay.on; }

// replayClock is a time as HH:MM UTC.
function replayClock(iso) { return iso ? new Date(iso).toISOString().slice(11, 16) : "--:--"; }

// replayPlaying reports whether the cursor plays: the intent asked last,
// until the server's state agrees with it, else the server's.
function replayPlaying(st, intent) {
  if (intent) return intent.playing;
  return !!st && st.status === "ready" && !st.paused;
}

// replaySettled is the intent once the server's state is read: dropped
// where the server agrees with it (or the cursor stopped at the end), kept
// while the move is still on its way.
function replaySettled(st, intent) {
  if (!intent || !st || st.status !== "ready") return intent;
  if (!intent.sent) return intent;
  if (intent.playing === !st.paused || st.cycle >= st.totalCycles) return null;
  return intent;
}

// replayBadge is the badge's words for a cursor state: the cursor's time,
// and whether it plays.
function replayBadge(st, intent) {
  if (!st) return "";
  if (st.status === "warming") {
    return `REPLAY: ${st.source}, reading the recording once (${Math.round(st.warmingSeconds || 0)} s; a day takes about a minute)`;
  }
  if (st.status === "failed") return `REPLAY: ${st.source}: could not be opened: ${st.detail || "unknown"}`;
  const speed = intent && intent.playing ? intent.speed : st.speed;
  return `REPLAY: ${st.source} at ${replayClock(st.at)} UTC, ` + (replayPlaying(st, intent) ? `playing at ${speed}×` : "paused");
}

// replayFiguresNote says, plainly, which planner the figures are: the
// snapshot they stand at, by its time, and when they next move.
function replayFiguresNote(st) {
  if (!st || st.status !== "ready") return "";
  const next = st.nextCycle ? ` (next update ${replayClock(st.nextAt)})` : "";
  if (!st.figuresCycle) {
    return st.waitingCycle ? `waiting for the fit of the planner as of ${replayClock(replayAt(st, st.waitingCycle))}` :
      "no snapshot at or before the cursor yet: the figures wait for the first" + next;
  }
  let s = `showing the planner as of ${replayClock(st.figuresAt)}` + next;
  if (st.waitingCycle) s += `; waiting for the fit of ${replayClock(replayAt(st, st.waitingCycle))}`;
  return s;
}

// replayAt is the time of snapshot cycle, from the snapshots' states; null
// where it is not one.
function replayAt(st, cycle) {
  const s = (st.snapshotStates || []).find(x => x.cycle === cycle);
  return s ? s.at : null;
}

// REPLAY_SNAPSHOT_WORDS is how each snapshot state reads on the bar.
const REPLAY_SNAPSHOT_WORDS = {queued: "queued", fitting: "fitting", held: "ready", dropped: "dropped, read again when reached", failed: "failed"};

// replaySnapshots is the snapshots' states on the bar: each one's time and
// state, and how many are ready.
function replaySnapshots(st) {
  const all = (st && st.snapshotStates) || [];
  if (!all.length) return {summary: "", items: []};
  const ready = all.filter(s => s.status === "held").length;
  const items = all.map(s => ({cycle: s.cycle, status: s.status, text: `${replayClock(s.at)} ${REPLAY_SNAPSHOT_WORDS[s.status] || s.status}`,
    title: `cycle ${s.cycle}` + (s.fitSeconds ? `, fitted in ${s.fitSeconds.toFixed(1)} s` : "") + (s.detail ? `: ${s.detail}` : "")}));
  const read = st.readSeconds ? `, recording read in ${Math.round(st.readSeconds)} s` : "";
  return {summary: `snapshots ${ready} of ${all.length} ready${read}`, items};
}

// replayWindow is the Live view's window [t0, t1), seconds since the
// epoch, ending at the cursor; null out of replay mode. It starts no
// earlier than the recording's first cycle (firstAt), so a recording
// shorter than the window fills the charts' width.
function replayWindow(st) {
  if (!st || st.status !== "ready" || !st.at) return null;
  const t1 = Date.parse(st.at) / 1000;
  const first = st.firstAt ? Date.parse(st.firstAt) / 1000 : NaN;
  let t0 = t1 - (st.windowSeconds || 6 * 3600);
  if (isFinite(first) && first > t0 && first < t1) t0 = first;
  return {t0, t1};
}

// replayClip is live cut to the window ending at the cursor: the rows past
// it are what the recording had not seen yet at t.
function replayClip(live, win) {
  if (!win) return live;
  const inside = r => r.t >= win.t0 && r.t < win.t1;
  return Object.assign({}, live, {traffic: live.traffic.filter(inside), latency: live.latency.filter(inside), t0: win.t0, t1: win.t1});
}

// replayBacktestRequest is the Live check in replay mode: the planner at
// the snapshot every other view prices on, predicting each step of its own
// source (in-sample), so that the Live charts, the candidate fleets and
// the answer take their models from one pick on one state.
function replayBacktestRequest(inputsId) {
  return {inputsId, inSample: true, step: "5m"};
}

// replayFitNote says what the Live check priced with.
function replayFitNote(st) {
  if (!st || !st.figuresAt) return "";
  const at = replayClock(st.figuresAt);
  return `Measured against predicted: the planner as of ${at}, the one every figure on this page uses, predicting each step of the window. ` +
    `Steps before ${at} are ones it learned from (in-sample); the steps after it, it had not seen.`;
}

// replayMode says whether GET v1/sources (sources) names a server in replay
// mode. Live mode, a source list without the field, or none, is not.
function replayMode(sources) {
  return !!(sources && sources.replay === true);
}

// replayStart follows a server that plays back: it shows the bar, takes the
// source over and starts polling, and reports true. page is the page's own
// part (REPLAY_PAGE); sources is GET v1/sources, whose replay says whether
// the server plays back. Where it does not (live mode, the default), the
// cursor is not asked at all: out of replay mode v1/replay is a 404, which
// a browser logs as a console error.
async function replayStart(page, sources) {
  if (!replayMode(sources)) return false;
  let st;
  try {
    st = await api("GET", "v1/replay");
  } catch (e) {
    return false;
  }
  replay.on = true;
  replay.st = st;
  replay.page = page;
  el("replaybar").hidden = false;
  page.take();
  wireReplay();
  renderReplay();
  await replayTick();
  replay.timer = setInterval(replayTick, REPLAY_POLL_MS);
  return true;
}

// replayTick reads the cursor, loads the snapshot at it when it moved on,
// and redraws the Live window.
async function replayTick() {
  let st;
  const n = ++replay.seq;
  try {
    st = await api("GET", "v1/replay");
  } catch (e) {
    el("replaynote").textContent = "Could not read the cursor: " + e.message;
    return;
  }
  if (!replayAccept(replay, n)) return;
  replay.st = st;
  replay.intent = replaySettled(st, replay.intent);
  renderReplay();
  if (st.status !== "ready") return;
  if (st.figuresCycle && st.figuresCycle !== replay.loaded && !replay.loading) {
    replayLoad(st);
    return;
  }
  if (!replay.loading) replay.page.redraw();
}

// replayLoad loads the snapshot whose figures stand at the cursor, then
// reads the Live window on it.
async function replayLoad(st) {
  replay.loading = true;
  const cycle = st.figuresCycle;
  try {
    if (await replay.page.load(st.inputs) === cycle) {
      replay.loaded = cycle;
      await replay.page.live();
    }
  } finally {
    replay.loading = false;
  }
}

// replayMove posts a move of the cursor and redraws. An intent, when given,
// is what the controls show from the click on.
async function replayMove(body, intent) {
  if (intent) {
    replay.intent = intent;
    renderReplay();
  }
  const n = ++replay.seq;
  try {
    const st = await api("POST", "v1/replay", body);
    if (replayAccept(replay, n)) replay.st = st;
  } catch (e) {
    replay.intent = null;
    el("replaynote").textContent = "The cursor did not move: " + e.message;
    renderReplay();
    return;
  }
  if (intent && replay.intent === intent) intent.sent = true;
  replay.intent = replaySettled(replay.st, replay.intent);
  renderReplay();
  replayTick();
}

// replayPlayMove is what the Play button asks, from what it shows: pause a
// cursor that plays, else play at the speed last set (1× where none was).
function replayPlayMove(st, intent) {
  if (replayPlaying(st, intent)) return {body: {speed: 0}, intent: {playing: false, speed: 0}};
  const speed = intent && intent.speed > 0 ? intent.speed : st && st.speed > 0 ? st.speed : 1;
  return {body: {speed}, intent: {playing: true, speed}};
}

// renderReplay draws the badge, the controls, the snapshots and the slider.
function renderReplay() {
  const st = replay.st;
  if (!st) return;
  const intent = replay.intent;
  el("replaybadge").textContent = replayBadge(st, intent);
  el("replaybadge").classList.toggle("warming", st.status === "warming");
  el("replaynote").textContent = replayFiguresNote(st);
  const snaps = replaySnapshots(st);
  el("replaysnaps").innerHTML = snaps.items.length ? `<span class="hint">${esc(snaps.summary)}:</span> ` +
    snaps.items.map(s => `<span class="rsnap ${esc(s.status)}" data-cycle="${s.cycle}" title="${esc(s.title)}">${esc(s.text)}</span>`).join("") : "";
  const ready = st.status === "ready";
  const playing = replayPlaying(st, intent);
  el("replayplay").disabled = !ready;
  el("replayplay").textContent = ready && playing ? "Pause" : "Play";
  const speed = intent && intent.playing ? intent.speed : st.speed;
  for (const v of REPLAY_SPEEDS) {
    const b = el("replayspeed-" + v);
    b.disabled = !ready;
    b.setAttribute("aria-pressed", String(ready && playing && speed === v));
  }
  const s = el("replayseek");
  s.disabled = !ready;
  if (ready) {
    s.max = String(st.totalCycles);
    if (!replay.seeking) s.value = String(st.cycle);
  }
}

// wireReplay wires the controls.
function wireReplay() {
  el("replayplay").onclick = () => {
    const m = replayPlayMove(replay.st, replay.intent);
    replayMove(m.body, m.intent);
  };
  for (const v of REPLAY_SPEEDS) el("replayspeed-" + v).onclick = () => replayMove({speed: v}, {playing: true, speed: v});
  const s = el("replayseek");
  s.oninput = () => {
    replay.seeking = true;
    el("replaynote").textContent = `seek to cycle ${s.value}`;
  };
  s.onchange = () => {
    replay.seeking = false;
    replayMove({seekCycle: Math.max(1, Math.floor(+s.value))});
  };
}
