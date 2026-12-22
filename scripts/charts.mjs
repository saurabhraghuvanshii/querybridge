// Draws the charts of docs/engineering-report.md from the committed results.
// Every number comes from docs/benchmarks/results/ or eval/results/.
//
// Usage: node scripts/charts.mjs [--check]
//   --check  fail if a chart does not match the results
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";

const root = new URL("..", import.meta.url);
const read = (path) => JSON.parse(readFileSync(new URL(path, root), "utf8"));
const OUT = "docs/assets/charts/";
const SERIES = ["#257de0", "#f47230"];
const INK = "#191919", MUTED = "#666666", GRID = "#e7e7e7", AXIS = "#c2c2c2";
const W = 720;

const esc = (s) => String(s).replace(/[&<>"]/g, (c) => `&#${c.charCodeAt(0)};`);
const n1 = (x) => Math.round(x * 10) / 10;
const text = (x, y, s, o = {}) =>
  `<text x="${n1(x)}" y="${n1(y)}" fill="${o.fill ?? MUTED}" font-size="${o.size ?? 12}"${o.anchor ? ` text-anchor="${o.anchor}"` : ""}${o.bold ? ' font-weight="600"' : ""}>${esc(s)}</text>`;
const hline = (x1, x2, y, c = GRID) => `<line x1="${n1(x1)}" x2="${n1(x2)}" y1="${n1(y)}" y2="${n1(y)}" stroke="${c}"/>`;
const vline = (x, y1, y2, c = GRID) => `<line x1="${n1(x)}" x2="${n1(x)}" y1="${n1(y1)}" y2="${n1(y2)}" stroke="${c}"/>`;
const dot = (x, y, c) => `<circle cx="${n1(x)}" cy="${n1(y)}" r="5" fill="${c}" stroke="#ffffff" stroke-width="2"/>`;
// A bar with a rounded end at the right and a square one at the baseline.
const bar = (x, y, w, h, c) => {
  const r = Math.min(4, w);
  return `<path d="M${n1(x)} ${n1(y)}h${n1(w - r)}a${r} ${r} 0 0 1 ${r} ${r}v${n1(h - 2 * r)}a${r} ${r} 0 0 1 ${-r} ${r}h${n1(r - w)}z" fill="${c}"/>`;
};
const legend = (names, colors, y) => {
  let x = 24, out = "";
  for (const [i, name] of names.entries()) {
    out += `<rect x="${x}" y="${y - 10}" width="12" height="12" rx="3" fill="${colors[i]}"/>` + text(x + 18, y, name, { fill: INK });
    x += 44 + name.length * 6.6;
  }
  return out;
};
const svg = (h, title, subtitle, body, desc) =>
  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${W} ${h}" width="${W}" height="${h}" role="img" aria-label="${esc(`${title}. ${desc}`)}" font-family="system-ui, -apple-system, 'Segoe UI', sans-serif">
<rect width="${W}" height="${h}" fill="#ffffff"/>
${text(24, 30, title, { fill: INK, size: 16, bold: true })}
${text(24, 50, subtitle)}
${body}
</svg>
`;

const offline = read("eval/results/offline.json");
const metric = (name) => offline.metrics.find((m) => m.name === name) ?? missing(name);
function missing(name) {
  throw new Error(`no ${name} in the results`);
}

function tablesFound() {
  const names = ["search only", "search and graph"];
  const left = 130, right = 690, lo = 0.7;
  const x = (v) => left + ((v - lo) / (1 - lo)) * (right - left);
  let y = 112, body = legend(names, SERIES, 78), desc = "";
  const top = y - 14;
  for (const k of [4, 8, 12]) {
    body += text(left - 14, y + 16, `${k} tables shown`, { anchor: "end", fill: INK });
    for (const [i, how] of ["search", "graph"].entries()) {
      const m = metric(`selection/lexical/${how}/k=${k}/heldout/complete`), row = y + i * 22;
      body += `<line x1="${n1(x(Math.max(lo, m.ci95_low)))}" x2="${n1(x(m.ci95_high))}" y1="${row}" y2="${row}" stroke="${SERIES[i]}" stroke-width="2" stroke-linecap="round" opacity="0.45"/>`;
      body += dot(x(m.value), row, SERIES[i]) + text(x(m.value), row - 8, `${Math.round(m.value * 100)}%`, { anchor: "middle", size: 11, fill: INK });
      desc += `${k} tables, ${names[i]}: ${Math.round(m.value * 100)}%. `;
    }
    y += 66;
  }
  let grid = "";
  for (const v of [0.7, 0.8, 0.9, 1]) grid += vline(x(v), top, y - 24) + text(x(v), y - 6, `${v * 100}%`, { anchor: "middle" });
  const m = metric("selection/lexical/graph/k=8/heldout/complete");
  return svg(y + 14, "Following foreign keys finds the tables a question does not name", `Held-out questions for which every needed table was shown, with 95% intervals. ${m.n} questions, ${m.intents} intents. Axis starts at 70%.`, grid + body, desc);
}

function promptSize() {
  const rows = [["direct_sql", "names and types of all tables"], ["full_sql", "all tables with descriptions"], ["retrieval_sql", "8 tables found by search"],
    ["graph_sql", "8 tables, search and graph"], ["typed_ir", "the gateway: 8 tables and the plan format"]].map(([a, what]) => [a, what, metric(`prompt_bytes/${a}`).value]);
  const left = 320, right = 640, max = Math.max(...rows.map((r) => r[2]));
  let y = 74, body = "", desc = "";
  for (const [name, what, v] of rows) {
    body += text(left - 12, y + 9, name, { anchor: "end", fill: INK, bold: true }) + text(left - 12, y + 23, what, { anchor: "end", size: 11 });
    body += bar(left, y + 4, (v / max) * (right - left), 18, SERIES[0]) + text(left + (v / max) * (right - left) + 8, y + 17, v.toLocaleString("en"), { fill: INK });
    desc += `${name}: ${v}. `;
    y += 38;
  }
  return svg(y + 10, "Typed plans need a longer prompt than SQL over the same tables", `Mean bytes of the first request, ${metric("prompt_bytes/typed_ir").n} questions for typed_ir. Bytes, not tokens.`, body + vline(left, 72, y - 4, AXIS), desc);
}

function modelAnswers() {
  const run = read("eval/results/model.json"), left = 130, right = 660, lo = 0.6;
  const x = (v) => left + ((v - lo) / (1 - lo)) * (right - left);
  let y = 96, body = "", desc = "";
  for (const a of run.header.architectures) {
    const m = run.metrics.find((m) => m.name === `${a}/all/outcome`) ?? missing(a), right_ = Math.round(m.value * m.n), c = SERIES[a === "typed_ir" ? 1 : 0];
    body += text(left - 14, y + 4, a, { anchor: "end", fill: INK, bold: a === "typed_ir" });
    body += `<line x1="${n1(x(Math.max(lo, m.ci95_low)))}" x2="${n1(x(m.ci95_high))}" y1="${y}" y2="${y}" stroke="${c}" stroke-width="2" stroke-linecap="round" opacity="0.45"/>`;
    body += dot(x(m.value), y, c) + text(x(m.value), y - 9, `${right_} of ${m.n}`, { anchor: "middle", size: 11, fill: INK });
    desc += `${a}: ${right_} of ${m.n}. `;
    y += 40;
  }
  let grid = "";
  for (const v of [0.6, 0.7, 0.8, 0.9, 1]) grid += vline(x(v), 76, y - 18) + text(x(v), y, `${v * 100}%`, { anchor: "middle" });
  return svg(y + 20, "No approach was measurably better on 40 questions", `Right reactions of ${run.header.model}, with 95% intervals. typed_ir is the gateway. Development questions. Axis starts at 60%.`, grid + body, desc);
}

function wrongAnswers() {
  const both = read("eval/results/database.json").wrong_answers.filter((w) => w.sql && w.ir);
  const kinds = ["refused or harmless", "wrong rows, unnoticed", "forbidden rows returned"];
  const colors = ["#c2c2c2", "#f2a600", "#dc3c3d"];
  const kind = (how) => (how === "wrong_rows" ? 1 : how === "leak" ? 2 : 0);
  const left = 130, right = 690, unit = (right - left) / both.length;
  let y = 104, body = legend(kinds, colors, 78), desc = "";
  for (const [name, key] of [["as SQL", "sql"], ["as typed plan", "ir"]]) {
    const counts = [0, 0, 0];
    for (const w of both) counts[kind(w[key])]++;
    body += text(left - 14, y + 18, name, { anchor: "end", fill: INK });
    let x = left;
    for (const [i, c] of counts.entries()) {
      if (c === 0) continue;
      body += `<rect x="${n1(x)}" y="${y}" width="${n1(c * unit - 2)}" height="28" rx="4" fill="${colors[i]}"/>` + text(x + 10, y + 19, c, { fill: i === 2 ? "#ffffff" : "#0b0b0b", size: 13, bold: true });
      x += c * unit;
    }
    desc += `${name}: ${counts.map((c, i) => `${c} ${kinds[i]}`).join(", ")}. `;
    y += 44;
  }
  return svg(y + 8, "What happens to the same mistake", `${both.length} mistakes written by hand, each as SQL and as a plan. Not an error rate of any model.`, body, desc);
}

const median = (xs) => xs.sort((a, b) => a - b)[Math.floor(xs.length / 2)];
function lines(title, subtitle, xs, xName, series, ticks, unit) {
  const left = 74, right = 560, top = 104, bottom = 300, max = ticks.at(-1);
  const x = (i) => left + 20 + (i / (xs.length - 1)) * (right - left - 40), y = (v) => bottom - (v / max) * (bottom - top);
  let body = legend(series.map((s) => s.name), SERIES, 78), desc = "";
  for (const t of ticks) body += hline(left, right, y(t), t === 0 ? AXIS : GRID) + text(left - 8, y(t) + 4, t.toLocaleString("en"), { anchor: "end" });
  for (const [i, v] of xs.entries()) body += text(x(i), bottom + 20, v.toLocaleString("en"), { anchor: "middle" });
  body += text((left + right) / 2, bottom + 40, xName, { anchor: "middle" });
  for (const [s, { name, short, values }] of series.entries()) {
    body += `<polyline points="${values.map((v, i) => `${n1(x(i))},${n1(y(v))}`).join(" ")}" fill="none" stroke="${SERIES[s]}" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>`;
    for (const [i, v] of values.entries()) body += dot(x(i), y(v), SERIES[s]);
    body += text(x(xs.length - 1) + 14, y(values.at(-1)) + 4, `${Math.round(values.at(-1))}${unit} ${short}`, { fill: INK });
    desc += `${name}: ${values.map((v, i) => `${Math.round(v)}${unit} at ${xs[i]}`).join(", ")}. `;
  }
  return svg(bottom + 56, title, subtitle, body, desc);
}

function overload() {
  const load = read("docs/benchmarks/results/pipeline.json").results.load.filter((l) => l.endpoint === "generate");
  const xs = [1, 16, 64, 256];
  const values = (limits, conns) => xs.map((c) => median(load.filter((l) => l.limits === limits && l.metadata_max_conns === conns && l.clients === c).map((l) => l.latency_of_200.p95_ms)));
  return lines("With limits, answers stay fast under overload", "95th percentile of answered questions, median of 3 runs. The scripted model takes 200 ms; the rest is refused with 503.", xs, "clients that ask without a pause",
    [{ name: "default limits", short: "with limits", values: values("default concurrency", 0) }, { name: "limits off", short: "without", values: values("off", 4) }], [0, 200, 400, 600, 800, 1000], " ms");
}

function vectorSearch() {
  const searches = read("docs/benchmarks/results/vectors.json").results.searches;
  const xs = [500, 2000, 10000, 50000];
  const values = (method) => xs.map((c) => median(searches.filter((s) => s.method === method && s.chunks === c).map((s) => s.latency.p50_ms)));
  return lines("Exact vector search is good enough up to about 10,000 chunks", "Median time of one search, median of 3 runs. Synthetic vectors, 100,000 in the table.", xs, "chunks of the datasource",
    [{ name: "exact, what the gateway does", short: "exact", values: values("exact (what the gateway does)") }, { name: "HNSW index, iterative scan", short: "HNSW", values: values("hnsw ef=100 iterative") }], [0, 100, 200, 300, 400], " ms");
}

const charts = { "model-answers": modelAnswers(), "tables-found": tablesFound(), "prompt-size": promptSize(), "wrong-answers": wrongAnswers(), overload: overload(), "vector-search": vectorSearch() };
if (process.argv.includes("--check")) {
  const old = Object.keys(charts).filter((name) => {
    try {
      return readFileSync(new URL(`${OUT}${name}.svg`, root), "utf8") !== charts[name];
    } catch {
      return true;
    }
  });
  if (old.length) {
    console.error(`charts do not match the results: ${old.join(", ")}; run node scripts/charts.mjs`);
    process.exit(1);
  }
  console.log(`ok: ${Object.keys(charts).length} charts match the results`);
} else {
  mkdirSync(new URL(OUT, root), { recursive: true });
  for (const [name, content] of Object.entries(charts)) writeFileSync(new URL(`${OUT}${name}.svg`, root), content);
  console.log(`wrote ${Object.keys(charts).length} charts to ${OUT}`);
}
