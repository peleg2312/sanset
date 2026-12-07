// Smoke test of the browser demo's API in Node: builds a demo estate through
// internal/sqlitejs (SQLite's WebAssembly build) and checks the main endpoints.
//   node smoke.mjs wasm_exec.js sqlite-wasm/dist/node.mjs sanset.wasm
import fs from "node:fs";
import path from "node:path";
const [, , wasmExec, sqliteNode, wasmPath] = process.argv.map((p, i) => (i > 1 ? path.resolve(p) : p));
await import(wasmExec);
const sqlite3 = await (await import(sqliteNode)).default();
(await import(new URL("./sqlshim.js", import.meta.url))).installSQL(sqlite3);
const go = new globalThis.Go();
const { instance } = await WebAssembly.instantiate(fs.readFileSync(wasmPath), go.importObject);
const loaded = new Promise((r) => (globalThis.sansetLoaded = r));
go.run(instance);
await loaded;
console.log(await globalThis.sansetBoot(6000, 420, false, (s) => console.log(s)));
let failed = 0;
const want = {
  "/api/summary": (b) => b.Summary.VMs > 5000,
  "/api/search?q=ora-prod-db01": (b) => b.Hits.length > 0,
  "/api/vms?limit=50": (b) => b.Rows.length === 50,
  "/api/vms/vcsa-prod-01/ora-prod-db01": (b) => b.RDMs.length >= 20,
  "/api/hosts?limit=5": (b) => b.Total === 420,
  "/api/luns?slow=1&limit=10": (b) => b.Total > 0,
  "/api/estate": (b) => b.SlowTotal > 0,
  "/api/fabric": (b) => b.Switches.length === 12,
  "/api/impact?kind=fabric&value=A": (b) => b.LoseRedundancyCount > 0,
  "/api/heatmap": (b) => b.Rows.length > 0,
  "/api/capacity": (b) => b.Pools.length > 0,
  "/api/reclaim": (b) => b.Total >= 0,
  "/api/sources": (b) => b.Sources.length > 0,
};
for (const [u, ok] of Object.entries(want)) {
  const r = await globalThis.sansetFetch("GET", u);
  let pass = r.status === 200;
  try {
    pass = pass && ok(JSON.parse(r.body));
  } catch {
    pass = false;
  }
  console.log(pass ? "ok  " : "FAIL", r.status, u);
  if (!pass) failed++;
}
process.exit(failed ? 1 : 0);
