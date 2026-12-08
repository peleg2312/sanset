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
  "/api/reclaim/idle": (b) => b.Rows.some((r) => r.Name === "SG_MIGR_2023" && r.Hosts > 0) && b.Young.powermax === 1,
  "/api/sources": (b) => b.Sources.length > 0,
  "/api/freshness": (b) => b.StaleCount === 1 && b.Sources[0].Name === "unis04" && b.Sources[0].Covers.length > 0,
  "/api/flows": (b) => b.Total > 0 && b.OffArray > 0 && b.Rows[0].Initiator.Host !== "",
  "/api/neighbours": (b) => b.Resources.some((r) => r.Greedy.some((g) => g.ID === "SG_ORA_RAC")),
  "/api/fabric/congestion": (b) => b.Culprits > 0 && b.Victims > 0 && b.Spreading > 0,
  "/api/fabric/optics": (b) => b.Weak >= 2 && b.Dropping >= 2 && b.Total > 100,
  "/api/replication": (b) => b.Items.some((i) => i.Kind === "srdf" && i.Severity === "crit") && b.SnapMirror.Crit > 0,
  "/api/fabric/switch-health": (b) => b.Fail >= 2 && b.Warn >= 3 && b.Unread === 0,
  "/api/health/scores": (b) => b.Kinds.length === 5 && b.Scores[0].Score <= 40 && b.Scores[0].Color === "poor" && b.Kinds.every((k) => k.Kind === "netapp" || k.Total > 0) && b.Kinds.find((k) => k.Kind === "powermax").Uncertain > 0,
  "/api/outliers": (b) => b.Outliers.some((o) => o.Kind === "host-storage"),
  "/api/estate/slow/shared": (b) => b.SlowVMs > 0 && b.Shared.length > 0,
  "/api/incidents?since=24h&limit=5": (b) => b.Incidents.length > 0,
  "/api/capacity/surges": (b) => b.Surges.length > 0,
  "/api/ocp/pvcfull": (b) => b.Full.length > 0,
  "/api/ontap/events": (b) => b.items.length > 0,
  "/api/checks": (b) => b.Checks.some((c) => c.ID === "mp_not_rr" && c.Findings > 0),
  "/api/alerts": (b) => b.Catalogue.length > 0,
  "/api/report": (b) => b.Today && b.Sections.length === 7 && b.Problems > 0 &&
    b.Sections.find((s) => s.ID === "fabric").Counts.some((c) => c.Label === "Congestion culprits" && c.N > 0) &&
    b.Sections.find((s) => s.ID === "replication").Tables[0].Rows.some((r) => r.includes("SG_EXCH_02")),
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
// The on-demand reads go to the demo's fake collector.
const get = async (u) => JSON.parse((await globalThis.sansetFetch("GET", u)).body);
const lun = (await get("/api/luns?slow=1&limit=1")).Rows[0];
const flow = (await get("/api/flows?limit=1")).Rows[0];
const extra = {
  [`/api/luns/${lun.NAA}/device-latency`]: (b) => b.Points.length >= 10,
  [`/api/flows/luns?switch=${flow.Switch}&fabric=${flow.Fabric}&side=${flow.Side}&port=${encodeURIComponent(flow.Port)}&vsan=${flow.VSAN}&initiator=${flow.Initiator.FCID}`]: (b) => b.Rows.length > 0,
};
for (const [u, ok] of Object.entries(extra)) {
  const r = await globalThis.sansetFetch("GET", u);
  let pass = r.status === 200;
  try {
    pass = pass && ok(JSON.parse(r.body));
  } catch {
    pass = false;
  }
  console.log(pass ? "ok  " : "FAIL", r.status, u.split("?")[0]);
  if (!pass) failed++;
}
process.exit(failed ? 1 : 0);
