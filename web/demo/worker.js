// Browser demo worker: SQLite's WebAssembly build + the real SANset API
// (cmd/sanset-wasm) over a prebuilt demo topology.db. See src/demo.ts.
import "./wasm_exec.js"; // Go's loader: sets globalThis.Go
import sqliteInit from "./sqlite3/index.mjs";
import { installSQL } from "./sqlshim.js";

const say = (text, frac) => postMessage({ kind: "progress", text, frac });

// Reads one of the wrapped files (web/demo/wrap.mjs), reporting bytes, and
// returns the gunzipped payload of its "sanset" custom section.
async function load(url, label, from, to) {
  const r = await fetch(url);
  if (!r.ok) throw new Error(`${url}: HTTP ${r.status}`);
  const total = Number(r.headers.get("Content-Length")) || 0;
  const reader = r.body.getReader();
  const parts = [];
  let got = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    parts.push(value);
    got += value.length;
    const mb = (got / 1048576).toFixed(1);
    say(`${label}: ${mb} MB${total ? ` of ${(total / 1048576).toFixed(1)} MB` : ""}`, total ? from + ((to - from) * got) / total : undefined);
  }
  const mod = await WebAssembly.compile(await new Blob(parts).arrayBuffer());
  const [gz] = WebAssembly.Module.customSections(mod, "sanset");
  if (!gz) throw new Error(`${url}: no payload`);
  const out = new Response(new Blob([gz]).stream().pipeThrough(new DecompressionStream("gzip")));
  return new Uint8Array(await out.arrayBuffer());
}

let ready = false;
const queue = [];

async function boot(meta) {
  say("Starting SQLite…", 0.02);
  const sqlite3 = await sqliteInit();
  installSQL(sqlite3);
  const [wasm, db] = await Promise.all([
    load("api.wasm", "Loading the SANset API", 0.02, 0.3),
    load("topology.wasm", "Loading the topology snapshot", 0.3, 0.85),
  ]);
  say("Opening the topology snapshot…", 0.87);
  sqlite3.capi.sqlite3_js_posix_create_file("/topology.db", db);
  const go = new globalThis.Go();
  const { instance } = await WebAssembly.instantiate(wasm, go.importObject);
  const loaded = new Promise((r) => (globalThis.sansetLoaded = r));
  go.run(instance);
  await loaded;
  await globalThis.sansetBoot(meta.vms, meta.hosts, true, (text) => say(text, 0.92));
  ready = true;
  postMessage({ kind: "ready" });
  for (const m of queue.splice(0)) answer(m);
}

// The API calls back as soon as an answer is ready (not through a promise,
// which would wait until Go has finished every other request).
function answer(m) {
  globalThis.sansetFetch(m.method, m.url, m.body, (r, err) => {
    if (err != null) postMessage({ kind: "answer", id: m.id, error: String(err) });
    else postMessage({ kind: "answer", id: m.id, status: r.status, body: r.body, type: r.type });
  }, m.practice || "");
}

onmessage = async (ev) => {
  const m = ev.data;
  if (m.boot) {
    try {
      const meta = await (await fetch("estate.json")).json();
      await boot(meta);
    } catch (err) {
      postMessage({ kind: "failed", text: String(err && err.message ? err.message : err) });
    }
    return;
  }
  if (ready) answer(m);
  else queue.push(m);
};
