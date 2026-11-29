// The capacity panel: the Live view (the source's window, measured, beside
// what the planner predicts and the replicas it suggests) and the What-if
// view's traffic, tied by C = lambda*I*h, U = lambda*I*(1-h), G = lambda*O.
// The functions above the DOM part take answers and return values or
// markup, so hack/check-planner-panel.mjs runs them under node.
//
// Every predicted figure says which model priced it, why that model, and
// how far to trust it (a band, "+-xx %"). Where the model refused, the page
// shows the fallback figure the server gives (Figure.estimate) with its
// reason, never a bare "no result". Two of those pieces come from the
// server only once it serves them: the per-class choice of model
// (models.ttft, models.tpot) and the estimate with its band
// (Figure.estimate). Until then each one says "not yet available".

// PANEL_STATS are the statistics the Live charts offer: the backtest's.
const PANEL_STATS = ["mean", "p50", "p90", "p95"];

// PANEL_NOT_YET is what a piece the server does not serve yet says.
const PANEL_NOT_YET = "not yet available";

// PANEL_NEAR_KNEE is the estimate source of a TTFT the planner priced near
// its knee (Figure.estimate.source), and PANEL_NEAR_KNEE_WORDS what the
// panel says beside it: such a TTFT is a bound from below, "≥ x".
const PANEL_NEAR_KNEE = "model-near-knee";
const PANEL_NEAR_KNEE_WORDS = "near an uncertain knee";

// PANEL_MODEL_NAMES are the models' short names, as the panel prints them.
const PANEL_MODEL_NAMES = {
  "rank-mixture-nl-line": "v2nl-line", "rank-mixture": "v2",
  "renewal-lognormal": "TPOT v2", "per-length-mixture": "TPOT v2 (per length)",
};

// PANEL_TPOT_V2 are the TPOT v2 models: they price the percentiles, never
// the mean. PANEL_CLASSIC_MEAN is what a TPOT mean says where the class
// chose one of them, and PANEL_CLASSIC_MEAN_WHY why.
const PANEL_TPOT_V2 = {"renewal-lognormal": true, "per-length-mixture": true};
const PANEL_CLASSIC_MEAN = "classic mean (TPOT v2 prices percentiles)";
const PANEL_CLASSIC_MEAN_WHY = "the class chose TPOT v2, which prices the percentiles alone: the mean is the classic model's";

// panelModelName is a model's short name, or the model as given.
function panelModelName(m) { return PANEL_MODEL_NAMES[m] || m; }

// panelV2Flag is the flag a figure the experimental model priced carries.
function panelV2Flag(kind) { return kind === "ttft" ? "RankMixtureTTFT" : "TPOTDistribution"; }

// panelSpread is how far a band [lo, hi] reaches either side of v, as a
// share: the larger side. Null where it says nothing.
function panelSpread(v, lo, hi) {
  if (!(v > 0) || lo == null || hi == null || !isFinite(lo) || !isFinite(hi)) return null;
  return Math.max(hi / v - 1, 1 - lo / v, 0);
}

// panelProvenance is where a latency figure came from: the model that
// priced it and why that one, its value or the fallback value the server
// gave, the source of that value, the reason where the model refused, and
// its band. ctx holds what the answer says of the models: models (the
// per-class choice, where served), ttftModel and tpotModel (the
// experimental models as fitted). stat is the figure's statistic, where the
// caller knows it: TPOT v2 prices the percentiles alone, so a TPOT mean is
// the classic model's even where the class chose TPOT v2, and says so.
function panelProvenance(fig, kind, ctx, stat) {
  fig = fig || {};
  ctx = ctx || {};
  const flags = fig.flags || [];
  const sel = ctx.models ? ctx.models[kind] : null;
  const info = kind === "ttft" ? ctx.ttftModel : ctx.tpotModel;
  const out = {model: "classic", why: "", value: null, unit: fig.unit || "s", source: "", reason: "", band: null, bandFrom: "",
    fallback: false, bound: "", nearKnee: false, boundBand: null, provisional: false, meanOfClassic: false};
  const v2 = flags.includes(panelV2Flag(kind));
  if (v2) {
    out.model = panelModelName((sel && sel.model) || (info && info.model) || (kind === "ttft" ? "rank-mixture" : "renewal-lognormal"));
    out.provisional = !!(sel && sel.provisional);
  }
  if (!v2 && kind === "tpot" && stat === "mean" && sel && PANEL_TPOT_V2[sel.model]) {
    out.model = PANEL_CLASSIC_MEAN;
    out.meanOfClassic = true;
    out.why = PANEL_CLASSIC_MEAN_WHY;
  } else if (sel && sel.reason) out.why = sel.reason;
  else if (out.model === "classic" && info && info.abstained) out.why = "the experimental model abstained: " + info.abstained;
  else out.why = "why this model: " + PANEL_NOT_YET;
  const est = fig.estimate || null;
  if (est && est.bound && est.value != null) {
    // A bound is shown as a bound, never as a point or with a "±": its
    // value is the bound (a near-knee TTFT's no-queue floor, not the
    // figure's value), and its band reaches one side only.
    out.value = est.value;
    out.source = est.source;
    out.bound = est.bound;
    out.nearKnee = est.source === PANEL_NEAR_KNEE;
    out.fallback = fig.value == null;
    out.reason = est.reason || est.modelRefused || (fig.refused ? fig.refused.reason : "");
    if (est.band) out.boundBand = est.bound === "atLeast" ? {side: "lo", v: est.band.lo} : {side: "hi", v: est.band.hi};
    return out;
  }
  if (fig.value != null) {
    out.value = fig.value;
    out.source = est && est.source ? est.source : out.model;
  } else if (est && est.value != null) {
    out.value = est.value;
    out.source = est.source;
    out.fallback = true;
    out.bound = est.bound || "";
    out.reason = est.reason || est.modelRefused || (fig.refused ? fig.refused.reason : "");
  } else {
    out.source = "none";
    out.reason = fig.refused ? fig.refused.reason + (fig.refused.detail ? ": " + fig.refused.detail : "") : "the answer carries no figure";
  }
  if (out.value != null && est && est.band && est.band.spread != null) {
    out.band = est.band.spread;
    out.bandFrom = est.band.calibration || "calibrated";
  } else if (fig.value != null && fig.band) {
    out.band = panelSpread(fig.value, fig.band.lo, fig.band.hi);
    out.bandFrom = "bootstrap of the ITL line";
  } else if (fig.value != null && fig.sensitivity) {
    out.band = panelSpread(fig.value, fig.sensitivity.lo, fig.sensitivity.hi);
    out.bandFrom = out.band != null ? "span over V_P and f" : "";
  }
  return out;
}

// panelPct is a share as a whole percent.
function panelPct(x) { return Math.round(100 * x) + " %"; }

// panelSec is seconds as ms under one second, else s.
function panelSec(v) {
  if (v == null || !isFinite(v)) return "-";
  return v < 1 ? (v * 1000).toFixed(v < 0.01 ? 2 : 0) + " ms" : v.toFixed(2) + " s";
}

// panelChip is the short label of the model that priced a figure: its
// name, "· provisional" where a provisional entry of the class table chose
// it, and the estimate's source where it is not the model's own; a
// fallback's source; or the classic mean beside TPOT v2.
function panelChip(p) {
  if (p.fallback) return p.source + " (fallback)";
  if (p.meanOfClassic) return p.model;
  const via = p.source && p.source !== p.model && p.source !== "model" ? " via " + p.source : "";
  return p.model + (p.provisional ? " · provisional" : "") + via;
}

// panelFigureText is a figure's provenance in one line: the value and its
// band, the chip, the note to read beside it (why the model refused, or a
// bound's reason) and why that model (the class table's reason, for a
// hover or a footnote). A figure with no value still says why, and that no
// fallback was given.
function panelFigureText(p) {
  if (p.value == null) {
    return {value: "no figure", band: "", source: p.model, chip: p.model, why: p.why, note: p.reason + "; a fallback figure is " + PANEL_NOT_YET};
  }
  const chip = panelChip(p);
  if (p.bound) {
    // A bound: "≥ x" or "≤ x", and the one side its band reaches, never a "±".
    const reach = p.boundBand && p.boundBand.v != null && isFinite(p.boundBand.v)
      ? (p.boundBand.side === "lo" ? "may read down to " : "may read up to ") + panelSec(p.boundBand.v) : "";
    const band = p.nearKnee ? "(" + PANEL_NEAR_KNEE_WORDS + (reach ? "; " + reach : "") + ")" : reach ? "(" + reach + ")" : "(a bound: no band)";
    const value = (p.bound === "atLeast" ? "≥ " : "≤ ") + panelSec(p.value);
    const source = p.fallback ? p.source + " (fallback)" : p.model + " via " + p.source;
    const note = p.fallback ? "the model refused: " + p.reason : p.reason;
    return {value, band, source, chip, why: p.why, note};
  }
  const band = p.band != null ? "±" + panelPct(p.band) : "band " + PANEL_NOT_YET;
  const value = (p.fallback ? "≈ " : "") + panelSec(p.value);
  const source = p.fallback ? p.source + " (fallback)" : p.source === p.model ? p.model : p.model + " via " + p.source;
  const note = p.fallback ? "the model refused: " + p.reason : "";
  return {value, band, source, chip, why: p.why, note};
}

// panelFigureHTML is panelFigureText as markup, escaped: the chip carries
// why that model as its hover. With foot, a table's footnotes (panelFoot),
// the note and the why are footnotes, each said once however many rows
// share it; without, the note reads below the figure.
function panelFigureHTML(p, foot) {
  const t = panelFigureText(p);
  const cls = p.value == null ? "pfig refused" : p.fallback ? "pfig fallback" : "pfig";
  const head = `<span class="${cls}" data-model="${esc(p.model)}" data-source="${esc(p.source)}"${p.bound ? ` data-bound="${esc(p.bound)}"` : ""}><b>${esc(t.value)}</b>` +
    (t.band ? ` <span class="pband">${esc(t.band)}</span>` : "") +
    ` <span class="psrc"${t.why ? ` title="${esc(t.why)}"` : ""}>${esc(t.chip)}</span>`;
  if (foot) {
    const marks = [t.note, t.why].filter(Boolean).map(n => foot.mark(n));
    return head + (marks.length ? `<sup class="pfn">${[...new Set(marks)].join(",")}</sup>` : "") + `</span>`;
  }
  return head + (t.note ? `<span class="pwhy">${esc(t.note)}</span>` : "") + `</span>`;
}

// panelFoot is a table's footnotes: mark numbers a note, the same note the
// same number, and html is the list of them.
function panelFoot() {
  const notes = [];
  return {
    mark(note) {
      const i = notes.indexOf(note);
      if (i >= 0) return i + 1;
      notes.push(note);
      return notes.length;
    },
    notes,
    html() {
      return notes.length ? `<ol class="pfoot">` + notes.map(n => `<li>${esc(n)}</li>`).join("") + `</ol>` : "";
    },
  };
}

// panelCtx is what an answer says of the models, for panelProvenance.
function panelCtx(answer, inputs) {
  const a = answer || {}, i = inputs || {};
  return {models: a.models || i.models || null, ttftModel: a.ttftModel || i.ttftModel || null, tpotModel: a.tpotModel || i.tpotModel || null};
}

// panelLive is the Live view's series: per day-plan bucket the traffic
// (lambda, I, h, O, and lambda*I, C, U, G from them), the replicas
// provided and those the planner suggests at the SLO; per backtest step
// each statistic measured and predicted. win is the source's own shape
// (inputs.observed), for a bucket priced at it.
function panelLive(day, bt, win) {
  win = win || {};
  const traffic = [];
  for (const b of (day && day.buckets) || []) {
    const sh = b.shape || {};
    const lam = b.rate ? b.rate.mean : null;
    const I = sh.promptTokens != null ? sh.promptTokens : win.I != null ? win.I : null;
    const O = sh.outputTokens != null ? sh.outputTokens : win.O != null ? win.O : null;
    const h = sh.prefixHitRate != null ? sh.prefixHitRate : win.h != null ? win.h : null;
    const row = {t: dayTime(b.start), lambda: lam, I, h, O, shape: sh.source || "", status: b.status || "",
      provided: b.actual || null, suggested: b.needed || null, verdict: b.verdict || ""};
    const ok = x => x != null && isFinite(x);
    row.lI = ok(lam) && ok(I) ? lam * I : null;
    row.C = ok(row.lI) && ok(h) ? row.lI * h : null;
    row.U = ok(row.lI) && ok(h) ? row.lI * (1 - h) : null;
    row.G = ok(lam) && ok(O) ? lam * O : null;
    traffic.push(row);
  }
  const latency = [];
  for (const s of (bt && bt.steps) || []) {
    const row = {t: dayTime(s.start), excluded: s.excluded || "", ttft: {}, tpot: {}};
    for (const k of ["ttft", "tpot"]) {
      for (const p of s[k] || []) row[k][p.statistic] = {measured: p.measured != null ? p.measured : null, predicted: p.predicted || {}};
    }
    latency.push(row);
  }
  const ts = traffic.map(r => r.t).concat(latency.map(r => r.t));
  const step = (day && day.step) || (bt && bt.step) || 300;
  return {traffic, latency, t0: ts.length ? Math.min(...ts) : 0, t1: ts.length ? Math.max(...ts) + step : 1, step};
}

// PANEL_TRAFFIC are the traffic charts of each mode: the key, its symbol,
// its unit and what it is read from.
const PANEL_TRAFFIC = {
  requests: [
    {key: "lambda", sym: "λ", unit: "r/s", label: "Request rate", from: "measured, router"},
    {key: "I", sym: "I", unit: "tokens", label: "Prompt length", from: "measured, mean"},
    {key: "h", sym: "h", unit: "", label: "Prefix hit", from: "measured, decode rows"},
    {key: "O", sym: "O", unit: "tokens", label: "Output length", from: "measured, mean"},
  ],
  tokens: [
    {key: "lI", sym: "λ·I", unit: "tok/s", label: "Prompt tokens", from: "λ × I"},
    {key: "C", sym: "C", unit: "tok/s", label: "Cached prompt tokens", from: "λ × I × h"},
    {key: "U", sym: "U", unit: "tok/s", label: "Computed prompt tokens", from: "λ × I × (1 − h)"},
    {key: "G", sym: "G", unit: "tok/s", label: "Generated tokens", from: "λ × O"},
  ],
};

// panelNum is a number short: k and M past a thousand.
function panelNum(v, unit) {
  if (v == null || !isFinite(v)) return "-";
  if (unit === "") return v.toFixed(2);
  const a = Math.abs(v);
  if (a >= 1e6) return (v / 1e6).toFixed(2) + "M";
  if (a >= 1e4) return (v / 1e3).toFixed(1) + "k";
  if (a >= 100) return v.toFixed(0);
  return v.toFixed(a >= 10 ? 1 : 2);
}

// PANEL_W and PANEL_H are a chart's viewBox; PANEL_PAD its margins.
const PANEL_W = 640, PANEL_H = 150;
const PANEL_PAD = {l: 48, r: 10, t: 8, b: 20};

// panelX maps a time onto a chart's x.
function panelX(t, t0, t1) { return PANEL_PAD.l + (t - t0) / Math.max(t1 - t0, 1) * (PANEL_W - PANEL_PAD.l - PANEL_PAD.r); }

// panelChart is one chart's markup: each series a path over the window,
// broken where a point is missing, on a y axis from 0 to the most any
// series reaches (or the target drawn). series is [{name, cls, pts: [[t,
// v]], dashed}]; o.target draws a horizontal line, o.fmt the y labels.
function panelChart(series, t0, t1, o) {
  o = o || {};
  let ymax = o.target != null ? o.target * 1.2 : 0;
  for (const s of series) for (const [, v] of s.pts) if (v != null && isFinite(v)) ymax = Math.max(ymax, v);
  if (!(ymax > 0)) ymax = 1;
  ymax *= 1.08;
  const y = v => PANEL_H - PANEL_PAD.b - v / ymax * (PANEL_H - PANEL_PAD.t - PANEL_PAD.b);
  const fmt = o.fmt || (v => panelNum(v, o.unit));
  let m = `<svg class="pchart" viewBox="0 0 ${PANEL_W} ${PANEL_H}" role="img" aria-label="${esc(o.aria || "")}" data-t0="${t0}" data-t1="${t1}">`;
  for (const f of [0, 0.5, 1]) {
    const yy = y(ymax / 1.08 * f).toFixed(1);
    m += `<line class="pgrid" x1="${PANEL_PAD.l}" x2="${PANEL_W - PANEL_PAD.r}" y1="${yy}" y2="${yy}"/>` +
      `<text class="ptick" x="${PANEL_PAD.l - 4}" y="${yy}" text-anchor="end" dy="0.3em">${esc(fmt(ymax / 1.08 * f))}</text>`;
  }
  if (o.target != null) {
    const yy = y(o.target).toFixed(1);
    m += `<line class="ptarget" data-target="${o.target}" x1="${PANEL_PAD.l}" x2="${PANEL_W - PANEL_PAD.r}" y1="${yy}" y2="${yy}"/>`;
  }
  for (const s of series) {
    let d = "", pen = false;
    for (const [t, v] of s.pts) {
      if (v == null || !isFinite(v)) { pen = false; continue; }
      d += (pen ? "L" : "M") + panelX(t, t0, t1).toFixed(1) + "," + y(v).toFixed(1);
      pen = true;
    }
    if (d) m += `<path class="pline ${esc(s.cls || "")}" data-series="${esc(s.name)}" d="${d}"${s.dashed ? ' stroke-dasharray="5 4"' : ""}/>`;
  }
  const hrs = (t1 - t0) / 3600;
  for (const f of [0, 0.5, 1]) {
    const t = t0 + f * (t1 - t0);
    const label = f === 1 ? "end" : "−" + (hrs * (1 - f)).toFixed(hrs >= 10 ? 0 : 1) + " h";
    m += `<text class="ptick" x="${panelX(t, t0, t1).toFixed(1)}" y="${PANEL_H - 4}" text-anchor="${f === 0 ? "start" : f === 1 ? "end" : "middle"}">${label}</text>`;
  }
  m += `<line class="pcross" x1="0" x2="0" y1="${PANEL_PAD.t}" y2="${PANEL_H - PANEL_PAD.b}" visibility="hidden"/>`;
  return m + "</svg>";
}

// panelNearest is the row of rows (each with t) nearest t, or null.
function panelNearest(rows, t) {
  let best = null;
  for (const r of rows) if (best == null || Math.abs(r.t - t) < Math.abs(best.t - t)) best = r;
  return best;
}

// panelTrafficCharts is the traffic charts of a mode, one per quantity.
function panelTrafficCharts(live, mode) {
  return PANEL_TRAFFIC[mode].map(c => ({key: c.key, title: `${c.label} (${c.sym}${c.unit ? ", " + c.unit : ""})`, from: c.from,
    markup: panelChart([{name: c.key, cls: "measured", pts: live.traffic.map(r => [r.t, r[c.key]])}], live.t0, live.t1,
      {unit: c.unit, aria: c.label + " over the window"})}));
}

// panelLatencyChart is one latency's chart at a statistic: measured and
// predicted over the backtest's steps, and the target.
function panelLatencyChart(live, kind, stat, target) {
  const meas = live.latency.map(r => [r.t, r[kind][stat] ? r[kind][stat].measured : null]);
  const pred = live.latency.map(r => {
    const p = r[kind][stat];
    if (!p) return [r.t, null];
    const f = p.predicted;
    return [r.t, f.value != null ? f.value : f.estimate && f.estimate.value != null ? f.estimate.value : null];
  });
  return panelChart([{name: kind + "-" + stat + "-measured", cls: "measured", pts: meas},
    {name: kind + "-" + stat + "-predicted", cls: "predicted", pts: pred, dashed: true}], live.t0, live.t1,
  {target, fmt: panelSec, aria: kind.toUpperCase() + " " + stat + ", measured against predicted"});
}

// panelLatencyNow is the latest step's predicted figure at a statistic,
// with its provenance, and the measured one.
function panelLatencyNow(live, kind, stat, ctx) {
  for (let i = live.latency.length - 1; i >= 0; i--) {
    const p = live.latency[i][kind][stat];
    if (p && !live.latency[i].excluded) return {t: live.latency[i].t, measured: p.measured, prov: panelProvenance(p.predicted, kind, ctx, stat)};
  }
  return null;
}

// panelCounts reads a role's count off a day plan's fleet, null where none.
function panelCounts(f, role) { return f && f[role] != null ? f[role] : null; }

// panelReplicaChart is one role's provided and suggested replicas.
function panelReplicaChart(live, role) {
  return panelChart([{name: role + "-provided", cls: "measured", pts: live.traffic.map(r => [r.t, panelCounts(r.provided, role)])},
    {name: role + "-suggested", cls: "predicted", pts: live.traffic.map(r => [r.t, panelCounts(r.suggested, role)]), dashed: true}],
  live.t0, live.t1, {fmt: v => v.toFixed(0), aria: role + " replicas, provided and suggested"});
}

// panelWhy is why the suggested count of a role differs from the one
// provided, at the latest bucket the plan sized.
function panelWhy(live, role) {
  for (let i = live.traffic.length - 1; i >= 0; i--) {
    const r = live.traffic[i];
    const has = panelCounts(r.provided, role), wants = panelCounts(r.suggested, role);
    if (has == null || wants == null) continue;
    const at = r.suggested.atLeast ? "at least " : "";
    if (wants > has) return `${at}${wants} suggested, ${has} provided: ${wants - has} short at the SLO`;
    if (wants < has) return `${at}${wants} suggested, ${has} provided: ${has - wants} to spare at the SLO`;
    return `${has} provided, as suggested`;
  }
  return "no bucket of the window was sized";
}

// panelGridFleets is the candidate fleets the grid prices: the provided
// one, the suggested one, and the suggested one a replica either side of
// each role, each once.
function panelGridFleets(provided, suggested, hasPrefill) {
  const out = [], seen = new Set();
  const add = (p, d, label) => {
    if (!(d >= 1) || (hasPrefill && !(p >= 1))) return;
    const f = {prefill: hasPrefill ? p : 0, decode: d};
    const key = f.prefill + "/" + f.decode;
    const had = out.find(x => x.key === key);
    if (had) { if (label && !had.labels.includes(label)) had.labels.push(label); return; }
    if (seen.size >= 8) return;
    seen.add(key);
    out.push({key, fleet: f, labels: label ? [label] : []});
  };
  const pv = provided || {}, sv = suggested || provided || {};
  add(pv.prefill, pv.decode, "provided");
  add(sv.prefill, sv.decode, "suggested");
  if (hasPrefill) { add(sv.prefill - 1, sv.decode); add(sv.prefill + 1, sv.decode); }
  add(sv.prefill, sv.decode - 1);
  add(sv.prefill, sv.decode + 1);
  return out;
}

// panelGridRow is one candidate fleet's row from its plan at the rate:
// the TTFT and TPOT there with their provenance, the most it serves under
// the SLO, and whether that reaches the rate.
function panelGridRow(cand, plan, rate, ctx) {
  const ttft = panelProvenance(plan.ttft && plan.ttft.line ? plan.ttft.line.atRate.figure : null, "ttft", ctx, plan.ttft && plan.ttft.statistic);
  const tpot = plan.tpot ? panelProvenance(plan.tpot.atRate.figure, "tpot", ctx, plan.tpot.statistic) : null;
  const lim = plan.limits && plan.limits.fleet ? plan.limits.fleet : {};
  let verdict;
  if (lim.value == null) verdict = "not priced: " + (lim.refused ? lim.refused.reason : "no limit");
  else if (lim.value >= rate) verdict = "meets the SLO at " + panelNum(rate, "r/s") + " r/s";
  else verdict = "misses: serves " + panelNum(lim.value, "r/s") + " r/s";
  return {cand, ttft, tpot, max: lim.value != null ? lim.value : null, verdict, meets: lim.value != null && lim.value >= rate};
}

// panelController is the controller's own figures for the window: the
// server reads none yet, so null, and the panel shows the planner's alone.
function panelController() { return null; }

// PANEL_TIE_LIMITS bound each traffic quantity on the What-if sliders.
const PANEL_TIE_LIMITS = {lambda: [0.01, 10000], I: [1, 1048576], h: [0, 0.99], O: [1, 1048576], U: [1, Infinity]};

// panelTied is the token rates of the request quantities.
function panelTied(v) {
  return {lambda: v.lambda, I: v.I, h: v.h, O: v.O, lI: v.lambda * v.I, C: v.lambda * v.I * v.h, U: v.lambda * v.I * (1 - v.h), G: v.lambda * v.O};
}

// panelTieWithin says every quantity of v is within its limits.
function panelTieWithin(v) {
  const t = panelTied(v);
  for (const [k, [lo, hi]] of Object.entries(PANEL_TIE_LIMITS)) {
    if (!(t[k] >= lo - 1e-12 && t[k] <= hi + 1e-12)) return false;
  }
  return true;
}

// panelTieAt is v with one slider set to x, by the sticky note's rules:
// lambda, I, h or O moves alone, and C, U and G follow; C or U moves I and
// h, lambda and O held, the other prompt rate held; G moves lambda with O
// locked (the default), O with lambda locked. A lock says what G holds; a
// locked quantity still moves on its own slider. Null where the move is
// locked out: lambda and O both locked, and G moved.
function panelTieAt(v, key, x, locks) {
  locks = locks || {O: true};
  const n = {lambda: v.lambda, I: v.I, h: v.h, O: v.O};
  const t = panelTied(v);
  switch (key) {
    case "lambda": case "I": case "h": case "O":
      n[key] = x;
      return n;
    case "C": case "U": {
      const C = key === "C" ? x : t.C, U = key === "U" ? x : t.U;
      if (!(C + U > 0)) return null;
      n.I = (C + U) / n.lambda;
      n.h = C / (C + U);
      return n;
    }
    case "G":
      if (locks.lambda && locks.O) return null;
      if (locks.lambda) n.O = x / n.lambda;
      else n.lambda = x / n.O;
      return n;
  }
  return null;
}

// panelTieMove is panelTieAt held to the limits: where the move takes a
// linked quantity past its limit, the moved slider stops where the first
// one reaches it. It returns the new quantities and whether it stopped
// short, or null with the reason where the move is locked out.
function panelTieMove(v, key, x, locks) {
  const full = panelTieAt(v, key, x, locks);
  if (full == null) {
    return {v: null, why: key === "G" ? "λ and O are both locked: unlock one to move G" : "this move leaves no prompt tokens"};
  }
  if (panelTieWithin(full)) return {v: full, stopped: false};
  const from = panelTied(v)[key];
  let lo = 0, hi = 1;
  for (let i = 0; i < 50; i++) {
    const mid = (lo + hi) / 2;
    const at = panelTieAt(v, key, from + (x - from) * mid, locks);
    if (at && panelTieWithin(at)) lo = mid; else hi = mid;
  }
  const at = panelTieAt(v, key, from + (x - from) * lo, locks);
  return {v: at && panelTieWithin(at) ? at : v, stopped: true, why: "a linked quantity reached its limit"};
}

// panelTieMix is the plan's mix from the tied quantities: the prompt and
// the hit only where they were moved off the source's own (touched). A hit
// nets the prompt the plan states, so a hit moved sends the prompt beside
// it: on a P/D fleet the observed prompt is what the prefill pods
// computed, and a hit alone would move no prefill figure.
function panelTieMix(mix, tie) {
  if (!tie || !tie.v) return mix;
  if (tie.touched.I || tie.touched.h) mix.promptTokens = Math.max(1, Math.round(tie.v.I));
  if (tie.touched.h) mix.prefixHitRate = Math.round(tie.v.h * 1e4) / 1e4;
  return mix;
}

// panelTiming is what a priced answer says of its own time: the page's
// round trip, and the server's stages where it names them (Server-Timing).
function panelTiming(ms, header) {
  let s = "priced in " + Math.round(ms) + " ms";
  if (!header) return s + " (server stages: " + PANEL_NOT_YET + ")";
  const parts = [];
  for (const m of String(header).split(",")) {
    const name = m.split(";")[0].trim();
    const dur = /dur=([0-9.]+)/.exec(m);
    if (name && dur) parts.push(name + " " + Math.round(+dur[1]) + " ms");
  }
  return s + (parts.length ? " (server: " + parts.join(", ") + ")" : "");
}

// ---- The DOM: the Live view and the tied sliders ----

// panel is the Live view's state: the answers it draws, the traffic mode,
// the crosshair, and the tied sliders' quantities.
const panel = {day: null, bt: null, grid: null, mode: "requests", running: false, tie: null, lastHeader: "", lastMs: 0};

// panelWin is the source's own shape, from the inputs.
function panelWin(inputs) {
  const o = (inputs && inputs.observed) || {};
  return {I: o.promptTokens ? o.promptTokens.value : null, O: o.outputTokens ? o.outputTokens.value : null,
    h: o.prefixHitRate ? o.prefixHitRate.value : null};
}

// runLive asks the day plan (traffic, provided and suggested replicas) and
// the check of the planner (measured against predicted), then the grid's
// plans at the latest rate, and draws them.
async function runLive() {
  if (!state.inputs || panel.running) return;
  panel.running = true;
  const inputsId = state.inputs.inputsId, t0 = performance.now();
  el("liverun").disabled = true;
  el("liveout").classList.add("stale");
  setStatus("Reading the live window: the day plan, then the check of the planner...");
  try {
    const day = await api("POST", "v1/dayplan", dayRequest());
    if (!state.inputs || inputsId !== state.inputs.inputsId) return;
    panel.day = day;
    renderLive();
    let bt = null;
    try {
      // In replay mode the check is the planner at a snapshot before the
      // window predicting it (replay.js): no refit of the source.
      const replayed = typeof replayActive === "function" && replayActive();
      const req = replayed ? await replayBacktestRequest(inputsId) : {inputsId, step: "5m", split: (el("btsplit").value || "50") + "%"};
      if (req) bt = await api("POST", "v1/backtest", req);
      else el("livelatnote").textContent = "Measured against predicted: no snapshot before the window to fit on yet.";
    } catch (e) {
      el("livelatnote").textContent = "Measured against predicted: the check of the planner could not run (" + e.message + ").";
    }
    if (!state.inputs || inputsId !== state.inputs.inputsId) return;
    panel.bt = bt;
    renderLive();
    await runLiveGrid(inputsId);
    setStatus(`Read the live window in ${((performance.now() - t0) / 1000).toFixed(1)} s.`);
  } catch (e) {
    setStatus("Could not read the live window: " + e.message, true);
  } finally {
    panel.running = false;
    el("liverun").disabled = !state.inputs;
    el("liveout").classList.remove("stale");
  }
}

// runLiveGrid prices each candidate fleet at the latest bucket's rate.
async function runLiveGrid(inputsId) {
  let live = panelLive(panel.day, panel.bt, panelWin(state.inputs));
  if (typeof replayActive === "function" && replayActive()) live = replayClip(live, replayWindow(replay.st));
  const last = [...live.traffic].reverse().find(r => r.lambda > 0 && r.provided);
  if (!last) { panel.grid = {rate: null, rows: []}; renderLiveGrid(); return; }
  const hasPrefill = !!state.inputs.fleet.prefill;
  const base = planRequest();
  delete base.views;
  delete base.bucketEdges;
  const rows = [];
  for (const cand of panelGridFleets(last.provided, last.suggested, hasPrefill)) {
    const req = Object.assign({}, base, {fleet: hasPrefill ? {prefill: cand.fleet.prefill, decode: cand.fleet.decode} : {decode: cand.fleet.decode},
      traffic: Object.assign({}, base.traffic || {}, {classes: {critical: {rate: last.lambda}}})});
    try {
      const p = await api("POST", "v1/plan", req);
      if (!state.inputs || inputsId !== state.inputs.inputsId) return;
      rows.push(panelGridRow(cand, p, last.lambda, panelCtx(null, state.inputs)));
    } catch (e) {
      rows.push({cand, error: e.message});
    }
    panel.grid = {rate: last.lambda, rows};
    renderLiveGrid();
  }
}

// renderLive draws the Live view from the answers held.
function renderLive() {
  const box = el("liveout");
  if (!panel.day) { box.hidden = true; return; }
  box.hidden = false;
  let live = panelLive(panel.day, panel.bt, panelWin(state.inputs));
  // In replay mode the window ends at the cursor (replay.js).
  const replayed = typeof replayActive === "function" && replayActive();
  if (replayed) live = replayClip(live, replayWindow(replay.st));
  panel.live = live;
  const ctx = panelCtx(panel.bt, state.inputs);
  for (const m of ["requests", "tokens"]) el("livemode-" + m).setAttribute("aria-pressed", String(panel.mode === m));
  el("livetraffic").innerHTML = panelTrafficCharts(live, panel.mode).map(c =>
    `<figure class="pcell" data-key="${esc(c.key)}"><figcaption>${esc(c.title)} <span class="hint">${esc(c.from)}</span>` +
    ` <span class="pval" data-val="${esc(c.key)}"></span></figcaption>${c.markup}</figure>`).join("");
  const k = state.k || {};
  const lat = [["ttft", k.ttftStat, k.ttftTarget], ["tpot", k.tpotStat, k.tpotTarget]];
  el("livelatency").innerHTML = lat.map(([kind, stat, target]) => {
    const s = PANEL_STATS.includes(stat) ? stat : "p90";
    const now = panel.bt ? panelLatencyNow(live, kind, s, ctx) : null;
    const buttons = PANEL_STATS.map(x => `<button type="button" class="pstat" data-kind="${kind}" data-stat="${x}" aria-pressed="${x === s}">${x}</button>`).join("");
    const note = PANEL_STATS.includes(stat) ? "" : `<span class="hint">the SLO's ${esc(stat)} is not one the check scores; ${s} is drawn</span>`;
    const fig = now ? `predicted now ${panelFigureHTML(now.prov)} · measured ${esc(panelSec(now.measured))}` :
      panel.bt ? "no step of the check was judged" : "the check of the planner has not run";
    return `<figure class="pcell plat" data-kind="${kind}"><figcaption>${kind.toUpperCase()} ${esc(s)} <span class="pstats">${buttons}</span> ${note}` +
      `<div class="pnow">${fig}</div></figcaption>` +
      (panel.bt ? panelLatencyChart(live, kind, s, target) : "") +
      `<div class="hint">measured (solid) · predicted by the planner (dashed) · the SLO target (line). Controller: ${esc(PANEL_CONTROLLER_NOTE)}</div></figure>`;
  }).join("");
  const roles = state.inputs.fleet.prefill ? ["prefill", "decode"] : ["decode"];
  el("livereplicas").innerHTML = roles.map(r => `<figure class="pcell" data-role="${r}"><figcaption>${r[0].toUpperCase() + r.slice(1)} replicas` +
    ` <span class="hint">provided (solid) · suggested by the planner at this SLO (dashed)</span> <span class="pval" data-role-val="${r}"></span></figcaption>` +
    panelReplicaChart(live, r) + `<div class="pwhyline">${esc(panelWhy(live, r))}</div></figure>`).join("");
  el("livelatnote").textContent = !panel.bt ? "" : replayed ? replayFitNote() :
    `Measured against predicted over the check's test steps (${panel.bt.split || "split"}): the planner fitted on the part before them.`;
  wireCrosshair();
  renderLiveGrid();
}

// PANEL_CONTROLLER_NOTE is what the panel says of the controller's own
// figures, which no endpoint serves yet.
const PANEL_CONTROLLER_NOTE = "its own figures (llmsm_slo_predicted_*, llmsm_replicas_suggested) are " + PANEL_NOT_YET +
  " on this page, so the planner's are shown alone";

// renderLiveGrid draws the candidate-fleet grid.
function renderLiveGrid() {
  const g = panel.grid;
  const box = el("livegrid");
  if (!g) { box.innerHTML = ""; return; }
  if (g.rate == null) { box.innerHTML = `<p class="hint">No bucket of the window served traffic: nothing to price the fleets at.</p>`; return; }
  const k = state.k || {};
  // Each reason is said once, in a footnote under the table, and marked
  // on every row it applies to.
  const foot = panelFoot();
  let m = `<table class="ptable"><caption>Each fleet at ${esc(panelNum(g.rate, "r/s"))} r/s, the latest bucket's rate</caption>` +
    `<thead><tr><th>Replicas P / D</th><th>TTFT ${esc(k.ttftStat || "")}</th><th>TPOT ${esc(k.tpotStat || "")}</th><th>Most at the SLO, r/s</th><th>Verdict</th></tr></thead><tbody>`;
  for (const r of g.rows) {
    const name = `${r.cand.fleet.prefill} / ${r.cand.fleet.decode}` + (r.cand.labels.length ? ` <span class="hint">${esc(r.cand.labels.join(", "))}</span>` : "");
    if (r.error) { m += `<tr><td>${name}</td><td colspan="4">could not price: ${esc(r.error)}</td></tr>`; continue; }
    m += `<tr class="${r.meets ? "pmeets" : "pmisses"}"><td>${name}</td><td>${panelFigureHTML(r.ttft, foot)}</td><td>${r.tpot ? panelFigureHTML(r.tpot, foot) : "no TPOT asked"}</td>` +
      `<td>${esc(panelNum(r.max, "r/s"))}</td><td>${esc(r.verdict)}</td></tr>`;
  }
  box.innerHTML = m + "</tbody></table>" + foot.html();
}

// wireCrosshair makes one crosshair across every Live chart: a pointer
// over any of them moves the line on all and reads each one's value there.
function wireCrosshair() {
  const view = el("liveout");
  const charts = () => [...view.querySelectorAll("svg.pchart")];
  const move = e => {
    const svg = e.currentTarget, live = panel.live;
    if (!live) return;
    const r = svg.getBoundingClientRect();
    const x = (e.clientX - r.left) / r.width * PANEL_W;
    const t = live.t0 + (x - PANEL_PAD.l) / (PANEL_W - PANEL_PAD.l - PANEL_PAD.r) * (live.t1 - live.t0);
    showCrosshair(t);
  };
  for (const svg of charts()) {
    svg.onpointermove = move;
    svg.onpointerleave = () => showCrosshair(null);
  }
}

// showCrosshair puts the crosshair at t on every chart (null hides it) and
// writes each chart's value there.
function showCrosshair(t) {
  const live = panel.live, view = el("liveout");
  for (const svg of view.querySelectorAll("svg.pchart")) {
    const line = svg.querySelector(".pcross");
    if (t == null) { line.setAttribute("visibility", "hidden"); continue; }
    const x = panelX(t, live.t0, live.t1).toFixed(1);
    line.setAttribute("x1", x);
    line.setAttribute("x2", x);
    line.setAttribute("visibility", "visible");
  }
  const row = t == null ? null : panelNearest(live.traffic, t);
  for (const span of view.querySelectorAll("[data-val]")) {
    const c = PANEL_TRAFFIC[panel.mode].find(x => x.key === span.dataset.val);
    span.textContent = row && c ? panelNum(row[c.key], c.unit) + (c.unit ? " " + c.unit : "") : "";
  }
  for (const span of view.querySelectorAll("[data-role-val]")) {
    const role = span.dataset.roleVal;
    span.textContent = row ? `${panelCounts(row.provided, role) ?? "-"} → ${panelCounts(row.suggested, role) ?? "-"}` : "";
  }
  el("liveat").textContent = row ? new Date(row.t * 1000).toISOString().slice(0, 16).replace("T", " ") + " UTC" : "";
}

// wireLive wires the Live view's buttons.
function wireLive() {
  el("liverun").onclick = runLive;
  for (const m of ["requests", "tokens"]) el("livemode-" + m).onclick = () => { panel.mode = m; renderLive(); };
  // A statistic picked on a chart is the SLO's: the bar above the tabs and
  // the What-if view move with it.
  el("livelatency").onclick = e => {
    const b = e.target.closest("button.pstat");
    if (!b) return;
    const sel = el(b.dataset.kind + "stat");
    if (![...sel.options].some(o => o.value === b.dataset.stat)) return;
    sel.value = b.dataset.stat;
    sel.onchange();
    renderLive();
  };
  wireTie();
}

// panelTieReset starts the tied sliders from the source's own traffic and
// the rate the knobs hold.
function panelTieReset(inputs, k) {
  const w = panelWin(inputs);
  panel.tie = {v: {lambda: k && k.rate > 0 ? k.rate : 1, I: w.I > 0 ? w.I : 1000, h: w.h != null ? Math.min(w.h, 0.99) : 0, O: w.O > 0 ? w.O : 200},
    touched: {}, locks: {O: true, lambda: false}, note: w.h == null ? "h: the source states no prefix hit; 0 is assumed until moved" : ""};
}

// PANEL_TIE_KEYS are the seven sliders, in order.
const PANEL_TIE_KEYS = ["lambda", "I", "h", "O", "C", "U", "G"];

// renderTie writes the tied sliders' values from panel.tie.
function renderTie() {
  const tie = panel.tie;
  if (!tie) return;
  if (state.k && state.k.rate > 0 && Math.abs(state.k.rate - tie.v.lambda) > 1e-9) tie.v.lambda = state.k.rate;
  if (state.k && state.k.outputTokens > 0 && Math.abs(state.k.outputTokens - tie.v.O) > 0.5) tie.v.O = state.k.outputTokens;
  const t = panelTied(tie.v);
  for (const key of PANEL_TIE_KEYS) {
    const box = el("tie-" + key);
    if (!box || document.activeElement === box) continue;
    box.value = key === "h" ? t[key].toFixed(4) : String(Math.round(t[key] * 100) / 100);
  }
  el("tie-lock-lambda").checked = !!tie.locks.lambda;
  el("tie-lock-o").checked = !!tie.locks.O;
  el("tienote").textContent = [tie.note, tie.why || "", panel.lastMs ? panelTiming(panel.lastMs, panel.lastHeader) : ""].filter(Boolean).join(" · ");
}

// wireTie moves the tied quantities as a box changes, and asks a plan.
function wireTie() {
  for (const key of PANEL_TIE_KEYS) {
    const box = el("tie-" + key);
    box.onchange = () => {
      const tie = panel.tie, x = +box.value;
      if (!tie || !state.k || !isFinite(x)) return;
      const r = panelTieMove(tie.v, key, x, tie.locks);
      tie.why = r.v ? (r.stopped ? r.why : "") : r.why;
      if (r.v) {
        for (const q of ["I", "h"]) if (Math.abs(r.v[q] - tie.v[q]) > 1e-9) tie.touched[q] = true;
        tie.v = r.v;
        state.k.rate = r.v.lambda;
        state.k.concurrency = null;
        state.k.outputTokens = r.v.O;
        el("outtok").value = Math.round(r.v.O);
        schedule(150);
      }
      renderTie();
    };
  }
  el("tie-lock-lambda").onchange = () => { if (panel.tie) { panel.tie.locks.lambda = el("tie-lock-lambda").checked; renderTie(); } };
  el("tie-lock-o").onchange = () => { if (panel.tie) { panel.tie.locks.O = el("tie-lock-o").checked; renderTie(); } };
  el("tie-reset").onclick = () => { if (state.inputs) { panelTieReset(state.inputs, state.k); schedule(0); renderTie(); } };
}
