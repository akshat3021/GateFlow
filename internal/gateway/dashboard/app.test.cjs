// Optional frontend logic tests: node --test internal/gateway/dashboard/app.test.cjs
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const path = require("node:path");

class FakeNode {
  constructor() { this.children = []; this.style = {}; this.events = {}; this.value = ""; this.textContent = ""; }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; }
  addEventListener(name, fn) { this.events[name] = fn; }
  setAttribute(key, value) { this[key] = value; }
  getContext() { return null; }
}

function load() {
  const nodes = new Map();
  const document = {
    getElementById(id) { if (!nodes.has(id)) nodes.set(id, new FakeNode()); return nodes.get(id); },
    createElement() { return new FakeNode(); },
    createTextNode(text) { return text; }
  };
  const context = vm.createContext({document, Node: FakeNode, window: {addEventListener(){}}, AbortController,
    setTimeout(){return 1;}, clearTimeout(){}, fetch: async () => { throw new Error("offline"); }});
  const source = fs.readFileSync(path.join(__dirname, "app.js"), "utf8").replace(/\npoll\(\);\s*$/, "");
  vm.runInContext(source, context);
  return {run: code => vm.runInContext(code, context), nodes, context};
}

function data(count, sum, at, start = "2026-12-21T00:00:00Z") {
  return {started_at:start, sampled_at:at, active:0, latency_bounds_seconds:[0.005,0.01,0.025,0.05,0.1,0.5,1,5],
    routes:[{name:"/api/users",count,sum_seconds:sum,outcomes:{"2xx":count,"3xx":0,"4xx":0,"5xx":0,other:0,aborted:0},buckets:Array(8).fill(count)}],
    upstreams:[],members:[],circuits:{}};
}

test("interval rate, mean and restart are derived from counter deltas", () => {
  const app = load();
  app.context.first = data(10, 0.04, "2026-12-21T00:00:02Z");
  app.context.second = data(20, 0.09, "2026-12-21T00:00:04Z");
  app.run("render(first); render(second)");
  assert.equal(app.nodes.get("total").textContent, "20");
  assert.equal(app.nodes.get("rate").textContent, "5.00");
  assert.equal(app.run("samples.length"), 1);
  assert.equal(app.run("samples[0].mean").toFixed(2), "5.00");
  app.context.reset = data(1, 0.001, "2026-12-21T00:00:06Z", "2026-12-21T00:00:05Z");
  app.run("render(reset)");
  assert.equal(app.nodes.get("rate").textContent, "—");
  assert.equal(app.run("samples.length"), 0);
});

test("idle interval has zero throughput and no invented latency; history capped", () => {
  const app = load();
  for (let i = 0; i < 70; i++) {
    app.context.frame = data(1, 0.004, new Date(Date.UTC(2026, 11, 21, 0, 0, i * 2)).toISOString());
    app.run("render(frame)");
  }
  assert.equal(app.run("samples.length"), 60);
  assert.equal(app.run("samples.at(-1).mean"), null);
  assert.equal(app.nodes.get("rate").textContent, "0.00");
  const filter = app.nodes.get("filter");
  filter.value = "not-present";
  filter.events.input();
  assert.equal(app.nodes.get("routes").children[0].children[0].textContent, "No matching routes");
});

test("failed poll clears rate and labels retained data stale; pause toggles controls", async () => {
  const app = load();
  app.context.first = data(10, 0.04, "2026-12-21T00:00:02Z");
  app.run("render(first)");
  await app.run("poll()");
  assert.match(app.nodes.get("connection").textContent, /Disconnected/);
  assert.equal(app.nodes.get("total").textContent, "10");
  assert.equal(app.nodes.get("rate").textContent, "—");
  app.nodes.get("pause").events.click();
  assert.equal(app.nodes.get("pause").textContent, "Resume live updates");
  assert.equal(app.nodes.get("connection").textContent, "Paused");
});
