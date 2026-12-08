// Contract check: fetches each API answer from a running SANset and asks the
// TypeScript compiler whether it fits the type the UI reads it as. Catches a
// field the UI reads that the API never sends, null where the UI expects an
// array, a number sent as a string, an enum value the UI does not know.
//
//   node web/scripts/contract-check.mjs http://127.0.0.1:18100
//
// Extra fields the API sends are fine (the UI may not show them). Needs a
// running api with a topology (sansim works); not part of CI (no live calls).
import { execFileSync } from "node:child_process";
import { mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const web = join(dirname(fileURLToPath(import.meta.url)), "..");
const base = process.argv[2] || "http://127.0.0.1:18100";

async function first(path, pick) {
  const r = await fetch(base + path);
  if (!r.ok) return "";
  return pick(await r.json());
}

const vm = await first("/api/vms?limit=1", (j) => j.Rows[0]);
const host = await first("/api/hosts?limit=1", (j) => j.Rows[0]);
const lun = await first("/api/luns?limit=1&sort=-hosts", (j) => j.Rows[0]);
const pmLun = await first("/api/luns?limit=1&kind=datastore&q=naa.6000097", (j) => j.Rows[0]);
const sw = await first("/api/fabric", (j) => j.Switches[0]);
const check = await first("/api/checks", (j) => (j.Checks || []).find((c) => c.Findings > 0) || j.Checks?.[0]);
const e = encodeURIComponent;

// [type expression, url]; types come from src/api.ts unless imported below.
const cases = [
  ["Summary", "/api/summary"],
  ["{ Hits: Hit[] | null; More?: boolean; TookMs: number }", "/api/search?q=db0001"],
  ["Page<VMRow>", "/api/vms?limit=200"],
  ["Page<VMRow>", "/api/vms?limit=50&sort=-lat"],
  ["Page<HostRow>", "/api/hosts?limit=200"],
  ["Page<LUNRow>", "/api/luns?limit=200"],
  ["Page<LUNRow>", "/api/luns?limit=50&sort=-size"],
  ["Page<PVRow>", "/api/ocp/pvs?limit=200"],
  ["VmCluster[]", "/api/clusters"],
  ["VMDetail", `/api/vms/${e(vm.VC)}/${e(vm.Name)}`],
  ["Latency", `/api/vms/${e(vm.VC)}/${e(vm.Name)}/latency?range=1h`],
  ["HopHealth", `/api/vms/${e(vm.VC)}/${e(vm.Name)}/hops`],
  ["Diagnosis", `/api/vms/${e(vm.VC)}/${e(vm.Name)}/diagnosis`],
  ["HostDetail", `/api/hosts/${e(host.VC)}/${e(host.Name)}`],
  ["LUNDetail", `/api/luns/${e(lun.NAA)}`],
  ["LUNDetail", pmLun ? `/api/luns/${e(pmLun.NAA)}` : ""],
  ["DeviceHealth", pmLun ? `/api/luns/${e(pmLun.NAA)}/health` : ""],
  ["Estate", "/api/estate"],
  ["SlowList", "/api/estate/slow"],
  ["Shared", "/api/estate/slow/shared"],
  ["Outliers", "/api/outliers"],
  ["Contention", `/api/contention?kind=vm&vc=${e(vm.VC)}&name=${e(vm.Name)}`],
  ["FabricHealth", "/api/fabric/health"],
  ["CongestionResp", "/api/fabric/congestion"],
  ["OpticsResp", "/api/fabric/optics"],
  ["ReplicationResp", "/api/replication"],
  ["SwitchHealthResp", "/api/fabric/switch-health"],
  ["HealthResp", "/api/health/scores"],
  ["Problems", "/api/problems"],
  ["FlowsResp", "/api/flows"],
  ["FabricOverview", "/api/fabric"],
  ["SwitchDetail", sw ? `/api/fabric/${e(sw.Name)}` : ""],
  ["Impact", sw ? `/api/impact?kind=switch&value=${e(sw.Name)}` : ""],
  ["Impact", `/api/impact?kind=host&value=${e(host.VC + "/" + host.Name)}`],
  ["ChangePage", "/api/changes?limit=200"],
  ["OntapEventsResp", "/api/ontap/events"],
  ["ChecksResp", "/api/checks"],
  ["Page<Finding>", check ? `/api/checks/${e(check.ID)}?limit=200` : ""],
  ["Insights", "/api/insights"],
  ["NeighboursResp", "/api/neighbours"],
  ["Capacity", "/api/capacity?window=30d"],
  ["CapSummary", "/api/capacity/summary"],
  ["Surges", "/api/capacity/surges"],
  ["PVCFullResp", "/api/ocp/pvcfull"],
  ["OCPSummary", "/api/ocp"],
  ["Heatmap", "/api/heatmap"],
  ["Sources", "/api/sources"],
  ["Freshness", "/api/freshness"],
  ["Report", "/api/report"],
  ["Brief", "/api/brief?hours=12"],
  ["Reclaim", "/api/reclaim?limit=200"],
  ["NetAppSizing", "/api/reclaim/netapp?limit=200"],
  ["IdleResp", "/api/reclaim/idle?limit=200"],
  ["IncidentsResp", "/api/incidents?since=24h&limit=50"],
  ["AlertsInfo", "/api/alerts"],
  ["NoiseState", "/api/alerts/noise"],
  ["AIStatus", "/api/ai"],
  ["Upgrade", "/api/system/upgrade"],
  ["LunArrayGroup[]", "/api/groups"],
  ["{ Rows: OntapVol[]; Total: number }", "/api/ontap/volumes?limit=200"],
  // Empty answers: a list that matches nothing must still be a list.
  ["Page<VMRow>", "/api/vms?q=zzzz-no-such"],
  ["Page<VMRow>", "/api/vms?q=zzzz-no-such&sort=-lat"],
  ["Page<HostRow>", "/api/hosts?q=zzzz-no-such"],
  ["Page<LUNRow>", "/api/luns?q=zzzz-no-such"],
  ["Page<LUNRow>", "/api/luns?q=zzzz-no-such&sort=-size"],
  ["Page<LUNRow>", "/api/luns?slow=1"],
  ["Page<PVRow>", "/api/ocp/pvs?q=zzzz-no-such"],
  ["ChangePage", "/api/changes?q=zzzz-no-such"],
  ["SlowList", "/api/estate/slow?q=zzzz-no-such"],
  ["HealthResp", "/api/health/scores?q=zzzz-no-such"],
  ["HealthResp", "/api/health/scores?kind=port"],
  ["Heatmap", "/api/heatmap?platform=netapp"],
  ["Heatmap", "/api/heatmap?platform=powerflex"],
  ["Reclaim", "/api/reclaim?kind=lun&limit=50"],
  ["IdleResp", "/api/reclaim/idle?q=zzzz-no-such"],
  ["NetAppSizing", "/api/reclaim/netapp?q=zzzz-no-such"],
  ["OntapEventsResp", "/api/ontap/events?q=zzzz-no-such"],
  ["IncidentsResp", "/api/incidents?q=zzzz-no-such"],
  ["FlowsResp", "/api/flows?q=zzzz-no-such"],
  ["ReplicationResp", "/api/replication?q=zzzz-no-such"],
  ["Capacity", "/api/capacity?window=7d"],
  ["Report", "/api/report?date=" + new Date(Date.now() - 86400e3).toISOString().slice(0, 10)],
  ["Brief", "/api/brief?hours=1"],
  ["{ Hits: Hit[] | null; More?: boolean; TookMs: number }", "/api/search?q=zzzz-no-such"],
  ["Page<Finding>", check ? `/api/checks/${e(check.ID)}?q=zzzz-no-such` : ""],
  ["Impact", `/api/impact?kind=fabric&value=A`],
  ["Impact", `/api/impact?kind=fi&value=A`],
].filter(([, u]) => u);

// Keep a JSON answer small but keep its variety: of an array, the items that
// show each key both null and set (and each string value of short enums).
function shrink(v) {
  if (Array.isArray(v)) {
    if (!v.length) return v;
    if (typeof v[0] !== "object" || v[0] === null || Array.isArray(v[0])) return v.slice(0, 3).map(shrink);
    const keep = new Set([0]);
    const seen = new Set();
    v.forEach((item, i) => {
      if (!item || typeof item !== "object") return;
      for (const [k, x] of Object.entries(item)) {
        const sig = k + ":" + (x === null ? "null" : Array.isArray(x) ? (x.length ? "arr" : "empty") : typeof x === "string" && x.length < 16 ? "s:" + x : typeof x);
        if (!seen.has(sig) && seen.size < 400) {
          seen.add(sig);
          keep.add(i);
        }
      }
    });
    return [...keep].slice(0, 40).map((i) => shrink(v[i]));
  }
  if (v && typeof v === "object") {
    const o = {};
    const ents = Object.entries(v);
    for (const [k, x] of ents.slice(0, 60)) o[k] = shrink(x); // big maps (Record<string, …>)
    return o;
  }
  return v;
}

let src = `import type * as A from "../src/api";\n`;
src += `import type { Outliers, Contention, Shared } from "../src/components/Analysis";\n`;
src += `import type { FabricHealth } from "../src/pages/FabricPage";\n`;
src += `import type { FlowsResp } from "../src/pages/FlowsPage";\n`;
src += `import type { Cluster as VmCluster } from "../src/pages/VmList";\n`;
src += `import type { ArrayGroup as LunArrayGroup, OntapVol } from "../src/pages/LunList";\n`;
src += `import type { Upgrade } from "../src/pages/SettingsUpgrade";\n`;
const local = new Set(["Outliers", "Contention", "Shared", "FabricHealth", "FlowsResp", "VmCluster", "LunArrayGroup", "OntapVol", "Upgrade"]);
// Type names (not field names, which are followed by ":") come from api.ts.
const qual = (t) => t.replace(/\b([A-Z][A-Za-z]+)\b(?!\??:)/g, (m) => (local.has(m) || m === "Record" ? m : `A.${m}`));
const lines = [];
let skipped = [];
for (const [type, url] of cases) {
  const r = await fetch(base + url);
  if (!r.ok) {
    skipped.push(`${url}: HTTP ${r.status}`);
    continue;
  }
  const body = shrink(await r.json());
  lines.push(url);
  src += `// ${url}\nexport const c${lines.length}: ${qual(type)} = ${JSON.stringify(body)};\n`;
}
const dir = mkdtempSync(join(web, ".contract-"));
try {
  writeFileSync(join(dir, "check.ts"), src);
  writeFileSync(join(dir, "tsconfig.json"), JSON.stringify({
    extends: "../tsconfig.json", compilerOptions: { noEmit: true, noUnusedLocals: false, resolveJsonModule: true }, include: ["check.ts"],
  }));
  let out = "";
  try {
    execFileSync(join(web, "node_modules/.bin/tsc"), ["-p", join(dir, "tsconfig.json")], { encoding: "utf8", maxBuffer: 64 << 20 });
  } catch (err) {
    out = String(err.stdout || err);
  }
  // Excess properties are fine: the API may send more than a page shows.
  const errs = out.split("\n").filter((l) => /error TS/.test(l) && !/TS2353|TS2561/.test(l));
  for (const s of skipped) console.log("skipped", s);
  if (!errs.length) {
    console.log(`ok: ${lines.length} answers fit their UI types`);
  } else {
    const srcLines = src.split("\n");
    for (const l of errs) {
      const m = /check\.ts\((\d+),/.exec(l);
      const at = m ? srcLines[Number(m[1]) - 2] : "";
      console.log(at.slice(0, 120), "\n  ", l.replace(/^.*error /, "").slice(0, 400));
    }
    process.exitCode = 1;
  }
} finally {
  if (!process.env.KEEP) rmSync(dir, { recursive: true });
  else console.log("kept", dir);
}
