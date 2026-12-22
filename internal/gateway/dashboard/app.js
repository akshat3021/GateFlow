"use strict";

const $ = id => document.getElementById(id);
const fmt = new Intl.NumberFormat();
const number = value => fmt.format(value);
const decimal = value => Number.isFinite(value) ? value.toFixed(2) : "—";
const labels = ["2xx", "3xx", "4xx", "5xx", "other", "aborted"];
const colors = ["#40d6ab", "#67a9ff", "#f7bd6b", "#ff777d", "#9da8ba", "#b995f5"];
const historyLimit = 60;
let snapshot = null, previous = null, samples = [], paused = false, timer = null, controller = null;

function aggregate(data) {
  const result = { count: 0, sum: 0, outcomes: Object.fromEntries(labels.map(k => [k, 0])), buckets: data.latency_bounds_seconds.map(() => 0) };
  for (const row of data.routes) {
    result.count += row.count;
    result.sum += row.sum_seconds;
    labels.forEach(k => result.outcomes[k] += row.outcomes[k] || 0);
    row.buckets.forEach((v, i) => result.buckets[i] += v);
  }
  return result;
}

function interval(current, prior, sampledAt, priorAt) {
  const seconds = (Date.parse(sampledAt) - Date.parse(priorAt)) / 1000;
  const count = current.count - prior.count, sum = current.sum - prior.sum;
  const errors = current.outcomes["5xx"] + current.outcomes.aborted - prior.outcomes["5xx"] - prior.outcomes.aborted;
  if (!(seconds > 0) || count < 0 || sum < 0 || errors < 0) return null;
  return { at: Date.parse(sampledAt), rate: count / seconds, errors: errors / seconds, mean: count ? sum * 1000 / count : null };
}

function element(tag, value, className) {
  const el = document.createElement(tag);
  if (value !== undefined) el.textContent = String(value);
  if (className) el.className = className;
  return el;
}

function stateChip(state, variant) { return element("span", state, "state " + variant); }

function table(id, rows, columns, empty) {
  const body = $(id);
  body.replaceChildren();
  if (!rows.length) {
    const row = element("tr"), cell = element("td", empty, "empty");
    cell.colSpan = columns;
    row.append(cell); body.append(row); return;
  }
  for (const values of rows) {
    const row = element("tr");
    for (const value of values) {
      const cell = element("td");
      if (value instanceof Node) cell.append(value); else cell.textContent = value;
      row.append(cell);
    }
    body.append(row);
  }
}

function renderRoutes() {
  if (!snapshot) return;
  const query = $("filter").value.toLowerCase();
  const rows = snapshot.routes.filter(r => r.name.toLowerCase().includes(query)).map(r => [
    r.name, number(r.count), number(r.outcomes["2xx"]), number(r.outcomes["4xx"]),
    number(r.outcomes["5xx"] + r.outcomes.aborted), r.count ? decimal(r.sum_seconds * 1000 / r.count) : "—"
  ]);
  table("routes", rows, 6, "No matching routes");
}

function renderDetails(data, totals) {
  $("outcomes").replaceChildren(); $("outcome-bar").replaceChildren();
  labels.forEach((key, i) => {
    const count = totals.outcomes[key], pct = totals.count ? count / totals.count * 100 : 0;
    const segment = element("span"); segment.style.backgroundColor = colors[i]; segment.style.width = pct + "%";
    $("outcome-bar").append(segment);
    const name = element("span", undefined, "outcome-label"), swatch = element("i", undefined, "swatch");
    swatch.style.backgroundColor = colors[i]; name.append(swatch, document.createTextNode(key));
    const row = element("div", undefined, "outcome-row");
    row.append(name, element("strong", number(count)), element("small", decimal(pct) + "%")); $("outcomes").append(row);
  });
  const bounds = data.latency_bounds_seconds, bins = totals.buckets.map((v, i) => v - (i ? totals.buckets[i - 1] : 0));
  bins.push(totals.count - totals.buckets[totals.buckets.length - 1]);
  $("histogram").replaceChildren();
  const max = Math.max(1, ...bins);
  bins.forEach((count, i) => {
    const name = i < bounds.length ? "≤ " + number(bounds[i] * 1000) + " ms" : "> " + number(bounds[bounds.length - 1] * 1000) + " ms";
    const row = element("div", undefined, "hist-row"), track = element("div", undefined, "hist-track"), fill = element("div", undefined, "hist-fill");
    fill.style.width = count / max * 100 + "%"; track.append(fill);
    row.append(element("span", name), track, element("span", number(count))); $("histogram").append(row);
  });
  renderRoutes();
  table("upstreams", data.upstreams.map(u => {
    const state = data.circuits[u.name];
    return [u.name, number(u.count), number(u.active), number(u.outcomes["2xx"]), number(u.outcomes["5xx"] + u.outcomes.aborted),
      stateChip(state === "half_open" ? "Half-open" : state || "Not enabled", state === "closed" ? "good" : state === "open" ? "bad" : state === "half_open" ? "warn" : "")];
  }), 6, "No configured upstreams");
  table("members", data.members.map(m => [m.pool, m.upstream, stateChip(m.healthy ? "Healthy" : "Not healthy", m.healthy ? "good" : "bad")]), 3, "No health-checked pool members configured");
}

function draw(id, series) {
  const canvas = $(id), ctx = canvas.getContext("2d"), width = canvas.clientWidth, height = canvas.clientHeight;
  if (!width || !height || !ctx) return;
  const ratio = Math.min(window.devicePixelRatio || 1, 2);
  canvas.width = width * ratio; canvas.height = height * ratio; ctx.scale(ratio, ratio);
  const left = 48, right = width - 10, top = 12, bottom = height - 24;
  const max = Math.max(1, ...samples.flatMap(s => series.map(line => s[line.key] ?? 0)));
  const first = samples[0]?.at || 0, last = samples.at(-1)?.at || first, span = Math.max(1, last - first);
  const x = s => samples.length < 2 ? right : left + (s.at - first) / span * (right - left);
  const y = v => bottom - v / max * (bottom - top);
  ctx.font = "11px system-ui"; ctx.lineWidth = 1;
  for (let i = 0; i <= 4; i++) {
    const value = max * i / 4, level = y(value);
    ctx.strokeStyle = "#273446"; ctx.beginPath(); ctx.moveTo(left, level); ctx.lineTo(right, level); ctx.stroke();
    ctx.fillStyle = "#93a3b7"; ctx.textAlign = "right"; ctx.fillText(value >= 10 ? value.toFixed(0) : value.toFixed(1), left - 8, level + 4);
  }
  if (samples.length) {
    ctx.textAlign = "left"; ctx.fillText(new Date(first).toLocaleTimeString(), left, height - 5);
    if (last !== first) { ctx.textAlign = "right"; ctx.fillText(new Date(last).toLocaleTimeString(), right, height - 5); }
  }
  for (const line of series) {
    ctx.strokeStyle = line.color; ctx.fillStyle = line.color; ctx.lineWidth = 2;
    let prior = null;
    for (const sample of samples) {
      const value = sample[line.key];
      if (value === null) { prior = null; continue; }
      if (prior) { ctx.beginPath(); ctx.moveTo(x(prior), y(prior[line.key])); ctx.lineTo(x(sample), y(value)); ctx.stroke(); }
      ctx.beginPath(); ctx.arc(x(sample), y(value), 2.3, 0, Math.PI * 2); ctx.fill();
      prior = sample;
    }
  }
}

function drawCharts() {
  draw("traffic-chart", [{key:"rate",color:"#67a9ff"},{key:"errors",color:"#ff777d"}]);
  draw("latency-chart", [{key:"mean",color:"#40d6ab"}]);
}

function render(data) {
  const totals = aggregate(data);
  if (previous && previous.startedAt !== data.started_at) { previous = null; samples = []; }
  const point = previous ? interval(totals, previous.totals, data.sampled_at, previous.sampledAt) : null;
  if (previous && !point) samples = [];
  if (point) { samples.push(point); if (samples.length > historyLimit) samples.shift(); }
  previous = { startedAt:data.started_at, sampledAt:data.sampled_at, totals };
  snapshot = data;
  $("total").textContent = number(totals.count);
  $("rate").textContent = point ? decimal(point.rate) : "—";
  $("success").textContent = totals.count ? decimal(totals.outcomes["2xx"] / totals.count * 100) + "%" : "—";
  $("mean").textContent = totals.count ? decimal(totals.sum * 1000 / totals.count) : "—";
  $("active").textContent = number(data.active);
  $("updated").textContent = "Updated " + new Date(data.sampled_at).toLocaleTimeString();
  $("traffic-note").textContent = point ? "Latest: " + decimal(point.rate) + " req/s · " + decimal(point.errors) + " 5xx or aborted/s" : "Waiting for two samples.";
  $("latency-note").textContent = point && point.mean !== null ? "Latest interval: " + decimal(point.mean) + " ms" : "No completed requests in latest interval.";
  renderDetails(data, totals); drawCharts();
}

function connection(text, state = "") { $("connection").textContent = text; $("connection").className = "connection " + state; }

async function poll() {
  if (paused || controller) return;
  const current = new AbortController(); controller = current;
  const deadline = setTimeout(() => current.abort(), 5000);
  try {
    const response = await fetch("/_gateflow/snapshot", { cache:"no-store", signal:current.signal });
    if (!response.ok) throw new Error("Snapshot unavailable");
    const data = await response.json();
    if (!paused && !current.signal.aborted) { render(data); connection("Live", "live"); }
  } catch (err) {
    if (!paused) { connection("Disconnected — stale data", "offline"); previous = null; samples = []; $("rate").textContent = "—"; drawCharts(); $("traffic-note").textContent = "Waiting to reconnect."; $("latency-note").textContent = "Waiting to reconnect."; }
  } finally {
    clearTimeout(deadline); controller = null;
    if (!paused) timer = setTimeout(poll, 2000);
  }
}

$("filter").addEventListener("input", renderRoutes);
$("pause").addEventListener("click", () => {
  paused = !paused;
  $("pause").textContent = paused ? "Resume live updates" : "Pause live updates";
  $("pause").setAttribute("aria-pressed", String(paused));
  if (paused) { clearTimeout(timer); controller?.abort(); previous = null; samples = []; $("rate").textContent = "—"; drawCharts(); $("traffic-note").textContent = "Updates paused."; $("latency-note").textContent = "Updates paused."; connection("Paused"); }
  else { connection("Connecting"); if (!controller) poll(); }
});
window.addEventListener("resize", drawCharts);
poll();
