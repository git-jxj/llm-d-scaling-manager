// Replay mode (serve --replay): one recording played back as if it were
// live. The server holds the cursor (GET and POST v1/replay); the page polls
// it, shows the badge and the controls, loads the snapshot whose figures
// stand at the cursor (a reopen, a lookup), and draws the Live tab's window
// ending at the cursor. The What-if tab prices against that snapshot, as it
// prices against any inputs loaded. Loaded after panel.js, before planner.js.

// REPLAY_SPEEDS are the speed buttons: recorded seconds a wall second.
const REPLAY_SPEEDS = [1, 10, 60];

// REPLAY_POLL_MS is how often the page reads the cursor.
const REPLAY_POLL_MS = 1000;

// replay is replay mode's state: on once the server says it plays back;
// st the cursor last read; loaded the snapshot cycle loaded; seeking while
// the slider is held.
const replay = {on: false, st: null, loaded: 0, loading: false, seeking: false, timer: 0, fit: {cycle: 0, id: ""}};

// replayActive reports whether the page plays a recording back.
function replayActive() { return replay.on; }

// replayClock is a time as HH:MM UTC.
function replayClock(iso) { return iso ? new Date(iso).toISOString().slice(11, 16) : "--:--"; }

// replayBadge is the badge's words for a cursor state.
function replayBadge(st) {
  if (!st) return "";
  if (st.status === "warming") {
    return `REPLAY: ${st.source}, warming: reading the recording at its snapshots, once (${Math.round(st.warmingSeconds || 0)} s; a day takes minutes)`;
  }
  if (st.status === "failed") return `REPLAY: ${st.source}: could not be opened: ${st.detail || "unknown"}`;
  let s = `REPLAY: ${st.source}, cycle ${st.cycle} of ${st.totalCycles} (${replayClock(st.at)} UTC)`;
  if (st.paused) s += ", paused";
  else s += `, ${st.speed}×`;
  return s;
}

// replayFiguresNote says which snapshot the figures stand at.
function replayFiguresNote(st) {
  if (!st || st.status !== "ready") return "";
  if (!st.figuresCycle) return "no snapshot at or before the cursor yet: the figures wait for the first";
  let s = `figures at the snapshot of cycle ${st.figuresCycle} (${replayClock(st.figuresAt)} UTC)`;
  if (st.resolving) s += `; reading cycle ${st.resolving} again`;
  return s;
}

// replayWindow is the Live view's window [t0, t1), seconds since the
// epoch, ending at the cursor; null out of replay mode.
function replayWindow(st) {
  if (!st || st.status !== "ready" || !st.at) return null;
  const t1 = Date.parse(st.at) / 1000;
  return {t0: t1 - (st.windowSeconds || 6 * 3600), t1};
}

// replayClip is live cut to the window ending at the cursor: the rows past
// it are what the recording had not seen yet at t.
function replayClip(live, win) {
  if (!win) return live;
  const inside = r => r.t >= win.t0 && r.t < win.t1;
  return Object.assign({}, live, {traffic: live.traffic.filter(inside), latency: live.latency.filter(inside), t0: win.t0, t1: win.t1});
}

// replayFitRequest is the inputs request of the Live check's fit: the
// snapshot at the window's earlier edge, else the first snapshot before the
// figures'; null with none.
function replayFitRequest(st) {
  if (st.fitInputs) return st.fitInputs;
  const first = (st.snapshots || [])[0];
  if (!st.inputs || !first || first >= st.figuresCycle) return null;
  return Object.assign({}, st.inputs, {source: Object.assign({}, st.inputs.source, {cycle: first})});
}

// replayBacktestRequest is the Live check in replay mode: the planner at
// the fit snapshot predicting the snapshot at the cursor, so that every
// step drawn in the window is one the fit did not see; null with no fit.
async function replayBacktestRequest(inputsId) {
  const st = replay.st;
  const fit = st && replayFitRequest(st);
  if (!fit) return null;
  if (replay.fit.cycle !== fit.source.cycle || !replay.fit.id) {
    const doc = await api("POST", "v1/inputs", fit);
    replay.fit = {cycle: fit.source.cycle, id: doc.inputsId};
  }
  if (replay.fit.id === inputsId) return null;
  return {inputsId: replay.fit.id, testInputsId: inputsId, step: "5m"};
}

// replayFitNote says what the Live check fitted on.
function replayFitNote() {
  return replay.fit.cycle ? `Measured against predicted: the planner as it stood at the snapshot of cycle ${replay.fit.cycle}, ` +
    `before the window, predicting every step of it.` : "";
}

// replayStart asks the server whether it plays back; on yes it shows the
// bar, takes the source over and starts polling, and reports true.
async function replayStart() {
  let st;
  try {
    st = await api("GET", "v1/replay");
  } catch (e) {
    return false;
  }
  replay.on = true;
  replay.st = st;
  el("replaybar").hidden = false;
  el("kprom").checked = false;
  el("krec").checked = true;
  showKind();
  el("source").open = false;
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
  try {
    st = await api("GET", "v1/replay");
  } catch (e) {
    el("replaynote").textContent = "Could not read the cursor: " + e.message;
    return;
  }
  replay.st = st;
  renderReplay();
  if (st.status !== "ready") return;
  if (st.figuresCycle && st.figuresCycle !== replay.loaded && !replay.loading) {
    replayLoad(st);
    return;
  }
  if (panel.day && !replay.loading) renderLive();
}

// replayLoad loads the snapshot whose figures stand at the cursor, then
// reads the Live window on it.
async function replayLoad(st) {
  replay.loading = true;
  const cycle = st.figuresCycle;
  try {
    if (st.inputs && st.inputs.source) {
      el("rec").value = st.inputs.source.name;
      el("cycle").value = st.inputs.source.cycle;
    }
    await loadInputs(st.inputs);
    if (state.inputs && state.inputs.source && state.inputs.source.cycle === cycle) {
      replay.loaded = cycle;
      await runLive();
    }
  } finally {
    replay.loading = false;
  }
}

// replayMove posts a move of the cursor and redraws.
async function replayMove(body) {
  try {
    replay.st = await api("POST", "v1/replay", body);
  } catch (e) {
    el("replaynote").textContent = "The cursor did not move: " + e.message;
    return;
  }
  renderReplay();
  replayTick();
}

// renderReplay draws the badge, the controls and the slider.
function renderReplay() {
  const st = replay.st;
  if (!st) return;
  el("replaybadge").textContent = replayBadge(st);
  el("replaybadge").classList.toggle("warming", st.status === "warming");
  el("replaynote").textContent = replayFiguresNote(st);
  const ready = st.status === "ready";
  el("replayplay").disabled = !ready;
  el("replayplay").textContent = ready && !st.paused ? "Pause" : "Play";
  for (const v of REPLAY_SPEEDS) {
    const b = el("replayspeed-" + v);
    b.disabled = !ready;
    b.setAttribute("aria-pressed", String(ready && !st.paused && st.speed === v));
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
    const st = replay.st;
    replayMove({speed: st && !st.paused ? 0 : (st && st.speed > 0 ? st.speed : 1)});
  };
  for (const v of REPLAY_SPEEDS) el("replayspeed-" + v).onclick = () => replayMove({speed: v});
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
