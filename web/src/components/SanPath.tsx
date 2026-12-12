import { useLayoutEffect, useMemo, useRef, useState, type JSX } from "react";
import { Link, useNavigate } from "react-router-dom";
import { naLIFHref, objLink } from "../data/objects";
import { dellPoolHref, pmaxPortHref } from "../dellLinks";
import { type AluaState, anaTag, arrayLabel, arrayLink, enc, fiLink, latState, ms, ratio, shortNAA, type FEPortHealth, type FIHealth, type GroupHealth, type HopHealth, type Measure, type NALUN, type PathRow, type Platform, type PortHealth, type Target, type VMDetail, type VolumeHealth, portLink, txWaitCauseText } from "../api";
import { boxDevices, devNoun, dsName, isNamespace } from "../vmds";
import { fiLane } from "../fistate";
import { useQuery } from "@tanstack/react-query";
import { hostAriaQ } from "../queries";
import { copyText } from "../format";
import { objectHref } from "../links";

// The SAN path, drawn as one SVG: VM and ESXi host on the left, one lane per
// fabric in the middle (a row per HBA: HBA, fabric interconnect, MDS port,
// array port), storage groups and devices on the right. Built to stay
// readable for a VM with 30 RDMs and 4 HBAs: by default the lanes are shared
// by every device (the host side of an RDM is the same as the datastore's),
// devices fold into one card per storage group, and long lanes collapse.

export type State = "crit" | "warn" | "ok" | "none" | "unknown";
export type PathMode = "grouped" | "all" | "problems";
/** A numbered problem; at names the card that carries its number. */
export type Problem = { n: number; state: "crit" | "warn"; at: string; also?: string[]; title: string; text: string; link?: { to: string; label: string } };

const COL = 145, W = 124, H = 70, X0 = 10, ROW = 82, RSTEP = 84;
const FAB: Record<string, { stroke: string; text: string }> = {
  IP: { stroke: "#2f7d6d", text: "#2f7d6d" },
  A: { stroke: "#4b3a9c", text: "#4b3a9c" },
  B: { stroke: "#e8902a", text: "#a35a0c" },
  "": { stroke: "#8f86a0", text: "#6a6175" },
};
const STATE: Record<State, { stroke: string; fill: string; text: string; sw: number }> = {
  crit: { stroke: "#cf3f1c", fill: "#ffffff", text: "#cf3f1c", sw: 1.75 },
  warn: { stroke: "#8a5a00", fill: "#ffffff", text: "#8a5a00", sw: 1.5 },
  ok: { stroke: "#ddd2c5", fill: "#ffffff", text: "#463c55", sw: 1.2 },
  none: { stroke: "#ddd2c5", fill: "#ffffff", text: "#463c55", sw: 1.2 },
  unknown: { stroke: "#b9afc4", fill: "#fbf7f2", text: "#6a6175", sw: 1.2 },
};
const RANK: State[] = ["crit", "warn", "unknown", "ok", "none"];
export const worst = (...s: State[]): State => RANK.find((x) => s.includes(x)) ?? "none";

/** One device the VM uses, with what every path to it says. */
export type Disk = {
  naa: string; via: string; array: string; device: string; group: string;
  paths: number; seen: number; up: number; fabrics: string[]; // up: seen on a working path (HBA logged in, or SDC over IP)
  platform: Platform; ip: boolean; // ip: PowerFlex, reached over IP by the SDC (no FC path)
  noPath?: string; // the path type is not known: no lanes, this says so
  pfSystem: string; pfPool: string; pfVolume: string;
  na?: NALUN; // NetApp: cluster, SVM, volume and LUN (topology, from Harvest)
  nvme?: "tcp" | "fc"; // reached over NVMe-oF (ESXi's controller list): TCP lanes have no HBA, FI or switch
  srp?: string; // PowerMax: the SRP the device draws from (set on single-SRP arrays only)
};

export function disksOf(paths: PathRow[]): Disk[] {
  const by = new Map<string, Disk>();
  for (const p of paths) {
    let d = by.get(p.NAA);
    if (!d) {
      d = { naa: p.NAA, via: p.Via, array: p.Array, device: p.Device || p.PFVolume || "", group: (p.StorageGroups ?? [])[0] ?? "", paths: 0, seen: 0, up: 0, fabrics: [],
        platform: p.Platform ?? "", ip: p.WWPN === "" && p.Transport !== "unknown", noPath: p.Transport === "unknown" ? p.TransportWhy || "path type not known" : undefined, pfSystem: p.PFSystem ?? "", pfPool: p.PFPool ?? "", pfVolume: p.PFVolume ?? "", na: p.NetApp, srp: p.SRP || undefined };
      by.set(p.NAA, d);
    }
    const nv = (p.NVMe ?? [])[0]?.Transport;
    if (nv === "tcp" || nv === "fc") d.nvme = d.nvme === "fc" ? "fc" : nv;
    d.paths++;
    if (p.HostSeesLUN) {
      d.seen++;
      // Zoned only to ports outside the device's port group: no path, as impact counts it.
      const unmasked = !!p.WWPN && (p.Targets ?? []).length === 0 && (p.Unmasked ?? []).length > 0;
      if (!unmasked && (p.Switch || p.WWPN === "" || p.FabricPolled === false)) d.up++;
      if (p.Switch && p.Fabric && !d.fabrics.includes(p.Fabric)) d.fabrics.push(p.Fabric);
      if (p.WWPN === "" && !d.fabrics.includes("IP")) d.fabrics.push("IP");
    }
  }
  return [...by.values()].sort((a, b) => (a.via === b.via ? (a.device || a.naa).localeCompare(b.device || b.naa) : a.via === "datastore" ? -1 : 1));
}

export const devName = (d: { device: string; naa: string }) => d.device || shortNAA(d.naa);
/** A device card's hover: the array's device ID and the NAA ESXi shows, named apart (they are different numbers). */
const d0Title = (d: { device: string; naa: string }) => (d.device ? `device ID ${d.device} on the array; NAA ${d.naa} in ESXi` : d.naa);
const shortW = (w: string) => w.split(":").slice(-3).join(":");
/** "120 MB/s", "1.4 GB/s". */
export const mbText = (mb: number) => (mb >= 1000 ? `${(mb / 1024).toFixed(1)} GB/s` : `${Math.round(mb)} MB/s`);
/** A host's name without its domain ("esx-prd-0412" for esx-prd-0412.dc1.corp.example): the card holds ~17 characters. IPs stay whole. */
export const shortHost = (h: string) => (/^[\d.]+$/.test(h) || h.includes(":") ? h : h.split(".")[0]);
const gkey = (array: string, group: string) => `${array}/${group}`;

/** Where a disk's latency is read: its own PowerFlex volume, ONTAP LUN or PowerMax device (per-device pull on), else its PowerMax storage group. */
export function diskHealth(d: Disk, hops?: HopHealth): (Measure & { Read?: number | null; label: string }) | undefined {
  if (d.platform === "powerflex" || d.platform === "netapp") {
    const v = (hops?.Volumes ?? []).find((x) => x.NAA === d.naa);
    return v ? { ...v, label: d.platform === "netapp" ? "LUN" : "volume" } : undefined;
  }
  const own = (hops?.Volumes ?? []).find((x) => x.NAA === d.naa && x.Platform === "powermax");
  if (own) return { ...own, label: "device" };
  const g = (hops?.Groups ?? []).find((x) => x.Array === d.array && x.Name === d.group);
  return g ? { ...g, label: "storage group" } : undefined;
}

/** The storage-side box a disk sits in on the path: a PowerMax group, a NetApp SVM, a PowerFlex pool. */
export function boxKey(d: Disk, vols: Map<string, VolumeHealth>): string {
  if (d.platform === "powerflex") return `pf:${d.pfSystem}/${d.pfPool}`;
  if (d.platform === "netapp") {
    if (d.na) return `na:${d.na.Cluster}/${d.na.SVM}/${d.na.Volume}`; // cluster / svm/volume: the ONTAP volume is the LUN's group
    const v = vols.get(d.naa);
    return `na:${v?.System || "?"}/${v?.Pool || "?"}`;
  }
  return d.array ? gkey(d.array, d.group) : "?";
}

type Card = { direct?: boolean; alua?: AluaState; at?: string; label: string; value: string; sub: string; state: State; to?: string; title?: string; score?: number; why?: string };
/** The FI card of a lane (fistate.ts): crit or warn from its uplinks, faults, load and errors; links to the FI page. */
function fiCard(p: PathRow, h?: FIHealth): Card {
  const l = fiLane(p, h);
  return { at: l.state === "ok" ? undefined : `fi:${p.UCSDomain}/${p.FISide}`, label: p.UCSDomain, value: `FI-${p.FISide}`, sub: l.sub, title: l.title, state: l.state, to: fiLink(p.UCSDomain, p.FISide), why: l.text };
}

/** Narrow screens draw the HBA and FI as one card: a problem on the FI shows on it. */
function hbaWithFI(r: Row): Card {
  const label = `${r.fi.label} ${r.fi.value}`;
  if (r.hba.state === "ok" && (r.fi.state === "crit" || r.fi.state === "warn")) return { ...r.hba, label, at: r.fi.at, sub: r.fi.sub, state: r.fi.state, title: `${r.hba.title}; ${r.fi.title}`, to: r.fi.to };
  return { ...r.hba, label };
}

/** A row's FI state for the lane's worst: a FI outside UCS ("unknown") does not mark the lane. */
const fiRank = (c: Card): State => (c.state === "crit" || c.state === "warn" ? c.state : "ok");

// off: an array port the HBA is zoned to but outside the device's port group ("all" mode only): drawn greyed, carries no I/O.
/** fan: grouped view, an HBA zoned to several array ports: every one of them, worst first (target is the worst). */
type Row = { key: string; fabric: string; wwpn: string; hba: Card; fi: Card; port: Card; target: Card; state: State; collapsed?: number; off?: boolean; fan?: Card[]; notReporting?: number; nodes?: string[] };

// Array-port chips of a fanned row: one per zoned port, stacked in the array port column.
const CHIP = 34, CGAP = 4, MAXCHIP = 8; // smart zoning: one zone can hold 8 LIFs for one HBA
/** A chip's state in n characters: "55% busy" becomes "55%" before it is cut. */
const CHIPSHORT: Record<string, string> = { "no counters yet": "no data", "not logged in": "no login", "LIF down in ONTAP": "LIF down" };
const chipSub = (sub: string, n: number) => (sub.length <= n ? sub : / busy$/.test(sub) ? sub.replace(/ busy$/, "") : CHIPSHORT[sub] && CHIPSHORT[sub].length <= n + 2 ? CHIPSHORT[sub] : clip(sub, n));
const fanN = (r: Row) => (r.fan && r.fan.length > 1 ? Math.min(r.fan.length, MAXCHIP) : 0);
/** Height of a row's cards: a fanned row grows to hold its chips. */
// Three or more ports (smart zoning: up to 8 LIFs in one zone): one card with a 2-column grid of cells.
const GRIDMIN = 3, CELLH = 26, CELLG = 3, GHEAD = 38, MAXCELL = 8;
const isGrid = (r: Row) => !!r.fan && (r.fan.length >= GRIDMIN || (r.notReporting ?? 0) > 0);
const gridRows = (r: Row) => Math.ceil(Math.min(r.fan!.length, MAXCELL) / 2);
const rowCardH = (r: Row) => {
  if (isGrid(r)) return GHEAD + gridRows(r) * (CELLH + CELLG) + 4 + (r.notReporting ? 14 : 0);
  const n = fanN(r);
  return n ? Math.max(H, n * CHIP + (n - 1) * CGAP) : H;
};
/** The names without the part they all share up to a "_", "-" or ":" ("lif_fc_a1", "lif_fc_a2" -> "a1", "a2"). */
export function shortNames(ns: string[]): string[] {
  if (ns.length < 2) return ns;
  let p = ns[0];
  for (const n of ns) while (!n.startsWith(p)) p = p.slice(0, -1);
  const cut = Math.max(p.lastIndexOf("_"), p.lastIndexOf("-"), p.lastIndexOf(":")) + 1;
  return ns.map((n) => n.slice(cut) || n);
}
const rowSlot = (r: Row) => rowCardH(r) + (ROW - H);

function portState(ports: Map<string, PortHealth>, sw: string, port: string): { state: State; sub: string } {
  const h = ports.get(`${sw}/${port}`);
  if (!h) return { state: "ok", sub: "no counters yet" };
  if (h.CRC != null && h.CRC > 100) return { state: "crit", sub: `${Math.round(h.CRC).toLocaleString("en-US")} CRC errors/h` };
  if (h.CRC != null && h.CRC > 0) return { state: "warn", sub: `${Math.round(h.CRC)} CRC errors/h` };
  // TxWait: % of time with frames queued at zero credits: slow drain, or a busy link when the link is
  // over the busy threshold (the congestion page's rule, txWaitCauseText).
  if (h.TxWait != null && h.TxWait >= 10) return { state: "crit", sub: `${txWaitCauseText(h.Util)} ${Math.round(h.TxWait)}%` };
  if (h.Util != null && h.Util >= 0.9) return { state: "crit", sub: `${Math.round(Math.min(h.Util, 1) * 100)}% busy` };
  if (h.TxWait != null && h.TxWait >= 1) return { state: "warn", sub: `credit wait ${h.TxWait.toFixed(1)}%` };
  if (h.Util != null && h.Util >= 0.7) return { state: "warn", sub: `${Math.round(Math.min(h.Util, 1) * 100)}% busy` };
  return { state: "ok", sub: h.Util != null ? `${Math.round(Math.min(h.Util, 1) * 100)}% busy` : "no errors" };
}

/** How hot a switch port is, to pick the hottest of a folded set: busy %, or more for errors and slow drain. */
function swScore(ports: Map<string, PortHealth>, sw: string, port: string): number {
  const h = ports.get(`${sw}/${port}`);
  if (!h) return 0;
  return (h.CRC ?? 0) > 0 ? 1000 + (h.CRC ?? 0) : Math.max((h.Util ?? 0) * 100, h.TxWait ?? 0);
}

/** A PowerMax front-end port's busy %, against Unisphere's limits. */
function feState(fe: Map<string, FEPortHealth> | undefined, array: string, port: string): { state: State; sub: string } | null {
  const h = fe?.get(`${array}/${port}`);
  if (!h || h.Busy == null) return null;
  const st: State = h.Busy >= h.BusyBad ? "crit" : h.Busy >= h.BusyWarn ? "warn" : "ok";
  return { state: st, sub: `${Math.round(h.Busy)}% busy` };
}

/** PowerMax arrays as every page names them ("PowerMax 000120000412"). */
const pmaxName = arrayLabel;
/** The LUN list filtered to one storage group: the group's own page. */
const groupLink = (array: string, group: string) => objectHref("sg", { array, sg: group }) || `/luns?group=${enc(gkey(array, group))}`;

/** " against a 4-week normal of 3.0 ms", or ", no 4-week normal yet" (the first weeks after install: slow on the 5 ms mark alone). */
export const vsNormal = (n: number | null | undefined) => (n != null ? ` against a 4-week normal of ${ms(n)}` : ", no 4-week normal yet");

export function groupState(h: GroupHealth | undefined, hops?: HopHealth): { state: State; sub: string } {
  if (!h || h.Now == null) return { state: hops ? "unknown" : "none", sub: hops ? "no stats" : "" };
  const st = latState(h.Now, h.Normal, hops?.SlowMs, hops?.SlowRatio);
  const x = h.Normal ? h.Now / h.Normal : 0;
  return { state: st === "none" ? "ok" : st, sub: `${ms(h.Now)}${x >= 1.5 ? `, ${ratio(x)} normal` : h.Normal != null ? ", normal" : ""}` };
}

/** "3 more paths" for a folded lane; zoned ports outside the port group are not paths and are counted apart. */
function moreText(rest: Row[]): string {
  const real = rest.filter((r) => !r.off).length, off = rest.length - real;
  const outside = off ? `${off} zoned port${off > 1 ? "s" : ""} outside the port group` : "";
  return real ? `${real} more path${real > 1 ? "s" : ""}${outside ? `, ${outside}` : ""}` : outside;
}

/** What the folded paths hold: the worst card by name ("FA-2D:4 90% busy"), never a blanket "down"
 * (a busy array port is red too, and the HBAs above may all be up). */
function foldSub(rest: Row[], st: State): string {
  if (st !== "crit" && st !== "warn") return st === "unknown" ? "some not read" : "all healthy";
  const bad = rest.filter((r) => r.state === st);
  const r = bad[0];
  const c = r && [r.hba, r.fi, r.port, r.target].find((x) => x.state === st);
  const what = c ? `${c.value}${c.sub ? ` ${c.sub}` : ""}`.trim() : "";
  const n = bad.length === rest.length ? (rest.length === 1 ? "it" : "all") : `${bad.length}`;
  return `${n} ${st === "crit" ? "in trouble" : "need a look"}${what ? `, worst ${what}` : ""}`;
}

/** Rows for the lanes: one per HBA (grouped) or one per HBA and zoned array port (all). */
function buildRows(paths: PathRow[], ports: Map<string, PortHealth>, every: boolean, fe?: Map<string, FEPortHealth>, outsidePG = false, fis?: Map<string, FIHealth>): Row[] {
  const byHBA = new Map<string, PathRow[]>();
  for (const p of paths) if (p.WWPN) byHBA.set(p.WWPN, [...(byHBA.get(p.WWPN) ?? []), p]);
  const rows: Row[] = [];
  for (const [wwpn, ps] of byHBA) {
    const p0 = ps.find((x) => x.HostSeesLUN) ?? ps[0];
    // One lane per HBA for every disk: the ports it is zoned to for any of them.
    const tseen = new Set<string>();
    const p = { ...p0, Targets: ps.flatMap((x) => x.Targets ?? []).filter((t) => !tseen.has(t.WWPN) && !!tseen.add(t.WWPN)) };
    // Zoned ports in no port group of any of these devices: they carry none of their I/O, so they are not drawn.
    const useen = new Set<string>();
    const unmasked = ps.flatMap((x) => x.Unmasked ?? []).filter((t) => !tseen.has(t.WWPN) && !useen.has(t.WWPN) && !!useen.add(t.WWPN));
    const pgs = [...new Set(ps.flatMap((x) => x.PortGroups ?? []))].sort();
    // NetApp with the LUN map read: the zoned LIFs left out are on nodes that do not report the LUN (Selective LUN Map).
    const nodes = [...new Set(ps.flatMap((x) => x.ReportingNodes ?? []))].sort();
    const slm = nodes.length > 0;
    const outside = unmasked.length && slm
      ? `; zoned but on a node that does not report the LUN (reporting: ${nodes.join(", ")}): ${unmasked.map((t) => t.LIF || t.WWPN).join(", ")}`
      : unmasked.length
      ? `; zoned but not in port group ${pgs.join(", ") || "?"} (no I/O for these disks): ${unmasked.map((t) => t.FEPort || t.WWPN).join(", ")}`
      : "";
    // The ONTAP cluster the NetApp LIFs belong to, when this HBA reaches one NetApp cluster's LUNs.
    const naCl = [...new Set(ps.flatMap((x) => (x.NetApp ? [x.NetApp.Cluster] : [])))];
    const lif = naCl.length === 1 ? `${naCl[0]} LIF` : "NetApp LIF";
    const seen = ps.filter((x) => x.HostSeesLUN).length;
    const fabric = p.Switch ? p.Fabric || "" : p.FISide || "";
    // No switch on this fabric is polled (no MDS source, or a site without one):
    // "not logged in" would be a guess, so the hop is shown as unknown.
    const blind = !p.Switch && p.FabricPolled === false;
    const hba: Card = {
      at: `hba:${wwpn}`, label: fabric ? `Fabric ${fabric}` : "Fabric unknown", value: `HBA ${shortW(wwpn)}`, title: p.LoginUnknown && blind ? `${wwpn}: ${p.LoginUnknown}` : wwpn,
      sub: blind ? (seen < ps.length ? `sees ${seen} of ${ps.length}` : p.LoginUnknown ? "login not known" : "switches not polled") : !p.Switch ? "not logged in" : seen < ps.length ? `sees ${seen} of ${ps.length}` : ps.length > 1 ? `sees all ${ps.length}` : "logged in",
      state: blind ? (seen < ps.length ? "warn" : "unknown") : !p.Switch ? "crit" : seen < ps.length ? "warn" : "ok",
      // The HBA's own place: its host's paths tab (every HBA, its fabric, login and LUNs seen).
      to: p.Host ? `/hosts/${enc(p.VC)}/${enc(p.Host)}?sec=paths` : undefined,
    };
    const fi: Card = p.UCSDomain
      ? fiCard(p, fis?.get(`${p.UCSDomain}/${p.FISide}`))
      : { label: "Fabric interconnect", value: p.FI || "unknown", sub: p.FI ? "HBA not in UCS list" : "not in UCS Central", state: "unknown" };
    const mh = p.Switch ? portState(ports, p.Switch, p.SwitchPort) : null;
    const port: Card = p.Switch
      ? { at: `port:${p.Switch} ${p.SwitchPort}`, label: p.Switch, title: `VSAN ${p.VSAN}${p.SwitchPCMembers?.length ? `, members ${p.SwitchPCMembers.join(", ")}` : ""}`, value: p.SwitchPort,
          sub: mh!.state === "ok" && p.SwitchPCMembers?.length ? (/% busy$/.test(mh!.sub) ? `${mh!.sub} · ${p.SwitchPCMembers.length} links` : `${p.SwitchPCMembers.length} links: ${p.SwitchPCMembers.join(", ")}`) : mh!.sub, state: mh!.state, to: portLink(p.Switch, p.SwitchPort) }
      : blind ? { label: "Switch port", value: p.LoginUnknown ? "not known" : "not polled", sub: p.LoginUnknown ? "switch not read" : "no switch source", title: p.LoginUnknown, state: "unknown" }
        : { label: "MDS switch port", value: "no login", sub: "not in FLOGI", state: "crit" };
    const targets = p.Targets ?? [];
    // NetApp: the nodes owning the LUNs each LIF serves; a LIF homed there is the direct (optimized) path.
    const lunNodes = new Map<string, Set<string>>();
    for (const x of ps) if (x.NetApp?.Node) for (const t of x.Targets ?? []) lunNodes.set(t.WWPN, (lunNodes.get(t.WWPN) ?? new Set()).add(x.NetApp.Node));
    const tcard = (t: Target, extra: number): Card => {
      const th0 = t.Switch ? portState(ports, t.Switch, t.SwitchPort) : { state: "unknown" as State, sub: "not logged in" };
      // ONTAP says the LIF is down: worse than any switch counter.
      const th = t.LIFState === "down" ? { state: "crit" as State, sub: "LIF down in ONTAP" } : th0;
      const more = extra > 0 ? ` +${extra}` : "";
      if (t.FEPort || t.Vendor === "netapp") {
        // The array's own port is the value; the switch port it plugs into
        // is the label. The card shows whichever of the two is worse.
        const fh = t.FEPort ? feState(fe, t.Array ?? "", t.FEPort) : null;
        const swWorse = !fh || RANK.indexOf(th.state) < RANK.indexOf(fh.state);
        const h = swWorse ? th : fh!;
        const score = swWorse ? swScore(ports, t.Switch, t.SwitchPort) : fe?.get(`${t.Array}/${t.FEPort}`)?.Busy ?? 0;
        const ln = lunNodes.get(t.WWPN);
        return {
          // ALUA from the server (the LIF's current node against the LUN's node); "not known" is no guess.
          direct: t.ALUA ? (t.ALUA === "not known" ? undefined : t.ALUA === "optimized") : t.HomeNode && ln?.size ? ln.has(t.HomeNode) : undefined,
          alua: t.ALUA,
          score,
          at: swWorse ? (t.Switch ? `port:${t.Switch} ${t.SwitchPort}` : undefined) : `fe:${t.Array}/${t.FEPort}`,
          // The switch and port the array port logs in on (it may be another switch than the HBA's;
          // that is no proof of an ISL, so nothing is claimed about one).
          label: t.Switch ? `${t.Switch} ${t.SwitchPort}` : "not logged in",
          // the LIF alone: the card has room for ~17 characters, and the NetApp volume card names the cluster
          value: `${t.FEPort || t.LIF || lif}${more}`,
          title: `${t.FEPort ? `${pmaxName(t.Array ?? "")} port ${t.FEPort}` : t.LIF ? `NetApp ${t.Cluster} SVM ${t.SVM} FC LIF ${t.LIF}${t.HomeNode ? ` (home ${t.HomeNode} ${t.HomePort ?? ""})`.replace(" )", ")") : ""}${t.Node && t.Node !== t.HomeNode ? ` now on ${t.Node}` : ""}${t.ALUA ? `, ${t.ALUA}` : ""}` : `NetApp ONTAP FC LIF${naCl.length ? ` (${naCl.join(", ")}, from the LUNs on this HBA)` : ""}`} ${t.WWPN}, zone ${t.Zone}${extra > 0 ? `; ${extra} more port${extra > 1 ? "s" : ""}, the worst is shown` : ""}${outside}`,
          // The array's port is the card's value, so the card opens the array (a NetApp LIF its own page); the switch port is one hop left.
          sub: h.sub, state: h.state, to: t.FEPort && t.Array ? pmaxPortHref(t.Array, t.FEPort) : t.LIF ? naLIFHref(t.WWPN) : t.Cluster ? arrayLink(t.Cluster, "ontap") : t.Switch ? portLink(t.Switch, t.SwitchPort) : undefined,
        };
      }
      return {
        score: t.Switch ? swScore(ports, t.Switch, t.SwitchPort) : 0,
        at: t.Switch ? `port:${t.Switch} ${t.SwitchPort}` : undefined,
        label: t.Switch ? `${t.Switch}${extra > 0 ? ` +${extra}` : ""}` : extra > 0 ? `Array port +${extra}` : "Array port", value: t.Switch ? t.SwitchPort : shortW(t.WWPN),
        title: `${t.Vendor === "netapp" ? "NetApp LIF " : t.FEPort ? `PowerMax ${t.FEPort} ` : ""}${t.WWPN}, zone ${t.Zone}${outside}`, sub: th.sub, state: th.state, to: t.Switch ? portLink(t.Switch, t.SwitchPort) : undefined,
      };
    };
    if (targets.length === 0) {
      const none: Card = !p.Switch ? { label: "Array port", value: "unknown", sub: "", state: "unknown" }
        : unmasked.length && slm ? { at: `pg:${wwpn}`, label: "NetApp LIF", value: "no reporting LIF", sub: `${unmasked.length} zoned, none reporting`, state: "crit", title: `Zoned to ${unmasked.map((t) => t.LIF || t.WWPN).join(", ")}, none on a node that reports the LUN (${nodes.join(", ")}): this HBA has no path to these disks` }
        : unmasked.length ? { at: `pg:${wwpn}`, label: "Array port", value: "not in port group", sub: `${unmasked.length} zoned, none masked`, state: "crit", title: `Zoned to ${unmasked.map((t) => t.FEPort || t.WWPN).join(", ")}, none in port group ${pgs.join(", ") || "?"}: this HBA has no path to these disks` }
        : !p.ZonesRead ? { label: "Array port", value: "zones not read", sub: `fabric ${fabric || "?"}`, state: "unknown" }
          : { at: `zone:${wwpn}`, label: "Array port", value: "no zone", sub: "HBA in no active zone", state: "crit" };
      rows.push({ key: wwpn, fabric, wwpn, hba, fi, port, target: none, state: worst(hba.state, fiRank(fi), port.state, none.state === "unknown" ? "ok" : none.state) });
      continue;
    }
    // Grouped: one row per HBA; the array port column lists every zoned port of it (worst first),
    // since one HBA reaches the storage through all the array ports its zone holds.
    const byWorst = (a: Card, b: Card) => RANK.indexOf(a.state) - RANK.indexOf(b.state) || (b.score ?? 0) - (a.score ?? 0);
    if (every) targets.map((t) => tcard(t, 0)).forEach((c, k) => rows.push({ key: `${wwpn}-${k}`, fabric, wwpn, hba, fi, port, target: c, state: worst(hba.state, fiRank(fi), port.state, c.state) }));
    else {
      const fan = targets.map((t) => tcard(t, 0)).sort(byWorst);
      const c = fan[0];
      const nr = slm ? unmasked.length : 0;
      rows.push({ key: `${wwpn}-0`, fabric, wwpn, hba, fi, port, target: c, state: worst(hba.state, fiRank(fi), port.state, c.state), fan: fan.length > 1 || nr ? fan : undefined, notReporting: nr || undefined, nodes: slm ? nodes : undefined });
    }
    // "All paths": the zoned ports outside the port group are named too, greyed, so the count of zoned ports adds up.
    if (every && outsidePG) {
      unmasked.forEach((t, k) => rows.push({
        key: `${wwpn}-off-${k}`, fabric, wwpn, hba, fi, port, off: true, state: worst(hba.state, port.state),
        target: {
          label: t.Switch ? `${t.Switch} ${t.SwitchPort}` : "Array port", value: t.FEPort || t.LIF || shortW(t.WWPN), sub: slm ? "node not reporting" : "not in port group", state: "unknown",
          title: `${t.FEPort ? `${pmaxName(t.Array ?? "")} port ${t.FEPort}` : "Array port"} ${t.WWPN}, zone ${t.Zone}: zoned, but not in port group ${pgs.join(", ") || "?"}, so no I/O for these disks goes here`,
        },
      }));
    }
  }
  return rows.sort((a, b) => a.fabric.localeCompare(b.fabric) || a.wwpn.localeCompare(b.wwpn));
}

/**
 * Problems on the path, worst first, numbered. With selected = "" every disk
 * counts. clean lists the hops that were checked and are within normal.
 */
export function pathProblems(vm: { Host: string }, paths: PathRow[], disks: Disk[], selected: string, hops?: HopHealth): { problems: Problem[]; clean: string[] } {
  const ps = selected ? paths.filter((p) => p.NAA === selected) : paths;
  const ds = selected ? disks.filter((d) => d.naa === selected) : disks;
  const ports = new Map((hops?.Ports ?? []).map((p) => [`${p.Switch}/${p.Port}`, p]));
  const groups = new Map((hops?.Groups ?? []).map((g) => [gkey(g.Array, g.Name), g]));
  const out: Omit<Problem, "n">[] = [];
  let platSlow = false;
  const fe = new Map((hops?.FEPorts ?? []).map((f) => [`${f.Array}/${f.Port}`, f]));
  const fis = new Map((hops?.FIs ?? []).map((h) => [`${h.Domain}/${h.Side}`, h]));
  const rows = buildRows(ps, ports, true, fe, false, fis);
  const fabrics = [...new Set(rows.filter((r) => r.hba.state !== "crit").map((r) => r.fabric).filter(Boolean))];
  const seenHBA = new Set<string>();
  for (const r of rows) {
    if (r.hba.state === "crit" && !seenHBA.has(r.wwpn)) {
      seenHBA.add(r.wwpn);
      out.push({
        state: "crit", at: r.hba.at!, title: `HBA ${r.wwpn}`,
        text: `is not logged in to any polled switch${fabrics.length === 1 ? `: storage runs on fabric ${fabrics[0]} only` : ""}.`,
        link: vm.Host ? { to: `/hosts`, label: "Open host" } : undefined,
      });
    }
    if (r.target.state === "crit" && r.target.at?.startsWith("zone:") && !seenHBA.has(`z${r.wwpn}`)) {
      seenHBA.add(`z${r.wwpn}`);
      out.push({ state: "crit", at: r.target.at, title: `HBA ${r.wwpn}`, text: "is logged in but in no active zone: it reaches no array port." });
    }
    if (r.target.state === "crit" && r.target.at?.startsWith("pg:") && !seenHBA.has(`g${r.wwpn}`)) {
      seenHBA.add(`g${r.wwpn}`);
      out.push({ state: "crit", at: r.target.at, title: `HBA ${r.wwpn}`, text: "is zoned only to array ports outside the device's port group (masking view): it has no path to it." });
    }
  }
  const seenPort = new Set<string>();
  for (const r of rows) {
    const c = r.fi;
    if ((c.state === "crit" || c.state === "warn") && c.at && !seenPort.has(c.at)) {
      seenPort.add(c.at);
      out.push({ state: c.state, at: c.at, title: `${c.value} of ${c.label}`, text: c.why || `${c.sub}.`, link: c.to ? { to: c.to, label: "Open FI" } : undefined });
    }
    for (const c of [r.port, r.target]) {
      if ((c.state === "crit" || c.state === "warn") && c.at?.startsWith("port:") && !seenPort.has(c.at)) {
        seenPort.add(c.at);
        out.push({ state: c.state, at: c.at, title: `Switch port ${c.at.slice(5)}`, text: `${c.sub}.`, link: c.to ? { to: c.to, label: "Open switch" } : undefined });
      }
    }
  }
  // Busy PowerMax front-end ports: one problem per array, every port's card
  // carries its number (a busy director makes all of its ports busy).
  const feBusy = new Map<string, { at: string; port: string; busy: number; state: "crit" | "warn" }[]>();
  for (const r of rows) {
    const c = r.target;
    if ((c.state === "crit" || c.state === "warn") && c.at?.startsWith("fe:")) {
      const [arr, pt] = c.at.slice(3).split("/");
      const l = feBusy.get(arr) ?? [];
      if (!l.some((x) => x.at === c.at)) l.push({ at: c.at, port: pt, busy: fe.get(`${arr}/${pt}`)?.Busy ?? 0, state: c.state });
      feBusy.set(arr, l);
    }
  }
  for (const [arr, l] of feBusy) {
    l.sort((a, b) => b.busy - a.busy);
    const lim = fe.get(`${arr}/${l[0].port}`)?.BusyBad ?? 70;
    out.push({
      state: l.some((x) => x.state === "crit") ? "crit" : "warn", at: l[0].at, also: l.slice(1).map((x) => x.at),
      title: l.length > 1 ? `${pmaxName(arr)}: ${l.length} front-end ports busy` : `${pmaxName(arr)} port ${l[0].port}`,
      text: `${l.slice(0, 3).map((x) => `${x.port} ${Math.round(x.busy)}%`).join(", ")}${l.length > 3 ? ` and ${l.length - 3} more` : ""} (limit ${lim}%): I/O queues on the array's ports.`,
      // Who else loads these ports: the noisy neighbours page lists the busiest groups per shared resource.
      link: { to: "/neighbours", label: "Who else" },
    });
  }
  const seenG = new Set<string>();
  for (const d of ds) {
    if (d.seen < d.paths) {
      out.push({ state: "crit", at: `dev:${d.naa}`, title: `${isNamespace(d) ? "Namespace" : "LUN"} ${devName(d)}`, text: `is on ${d.paths - d.seen} of ${d.paths} paths the host does not see.`, link: { to: `/luns/${enc(d.naa)}`, label: `Open ${devNoun(d)}` } });
    }
    if (d.platform === "powerflex" || d.platform === "netapp") {
      const v = diskHealth(d, hops);
      const st = latState(v?.Now, v?.Normal, hops?.SlowMs, hops?.SlowRatio);
      if (v && (st === "crit" || st === "warn")) {
        platSlow = platSlow || st === "crit";
        out.push({
          state: st, at: `dev:${d.naa}`, title: `${d.platform === "netapp" ? `NetApp ${devNoun(d)}` : "PowerFlex volume"} ${(hops?.Volumes ?? []).find((x) => x.NAA === d.naa)?.Name || devName(d)}`,
          text: `writes in ${ms(v.Now)}${vsNormal(v.Normal)}.`, link: { to: `/luns/${enc(d.naa)}`, label: d.platform === "netapp" ? `Open ${devNoun(d)}` : "Open LUN" },
        });
      }
      continue;
    }
    const k = gkey(d.array, d.group);
    if (d.group && !seenG.has(k)) {
      seenG.add(k);
      const g = groups.get(k);
      const st = groupState(g, hops);
      if ((st.state === "crit" || st.state === "warn") && g) {
        const n = ds.filter((x) => gkey(x.array, x.group) === k).length;
        out.push({
          state: st.state, at: `group:${k}`, title: d.group,
          text: `on ${arrayLabel(d.array)} averages ${ms(g.Now)} write${vsNormal(g.Normal)}${n > 1 ? `; ${n} of this VM's disks are in it` : ""}.`,
          link: { to: groupLink(d.array, d.group), label: "Open group" },
        });
      }
    }
  }
  const vmSt = latState(hops?.Write.Now, hops?.Write.Normal, hops?.SlowMs, hops?.SlowRatio);
  if (vmSt === "crit" && !platSlow && !out.some((p) => p.at.startsWith("group:") && p.state === "crit")) {
    out.push({ state: "warn", at: "host", title: "Not the array", text: `the VM sees ${ms(hops?.Write.Now)} but no storage group on its path is off normal. Look at the host queue and the fabric.` });
  }
  out.sort((a, b) => (a.state === b.state ? 0 : a.state === "crit" ? -1 : 1));
  const problems = out.map((p, i) => ({ ...p, n: i + 1 }));
  const clean: string[] = [];
  const bad = (pre: string) => problems.some((p) => p.at.startsWith(pre));
  if (!bad("hba:") && rows.length) clean.push(`${new Set(rows.map((r) => r.wwpn)).size} HBAs logged in`);
  const fiN = new Set(rows.filter((r) => r.fi.to).map((r) => r.fi.to)).size;
  if (!bad("fi:") && fiN) clean.push(`${fiN} fabric interconnect${fiN === 1 ? "" : "s"} normal`);
  if (!bad("port:") && hops?.Ports?.length) clean.push(`${hops.Ports.length} switch ports within normal`);
  if (!bad("zone:") && !bad("pg:") && rows.some((r) => r.target.at?.startsWith("port:"))) clean.push("every HBA zoned");
  if (!bad("group:") && hops?.Groups?.length) clean.push(`${seenG.size} storage group${seenG.size === 1 ? "" : "s"} within normal`);
  if (!bad("dev:") && ds.length) clean.push(ds.length === 1 ? "host sees the LUN" : `host sees all ${ds.length} LUNs`);
  if (!rows.length && ds.some((d) => d.ip)) clean.push(ipWords(ds.filter((d) => d.ip)).clean);
  return { problems, clean };
}

/** What the IP lane says, by what its disks are: PowerFlex SDC, NVMe/TCP (ESXi's controllers), or iSCSI or NVMe/TCP (not told which). */
function ipWords(ds: Disk[]): { lane: string; card: string; head: string; clean: string } {
  if (ds.every((d) => d.platform === "powerflex" && d.nvme !== "tcp")) return { lane: "IP network (PowerFlex)", card: "PowerFlex SDC over the IP network", head: "PowerFlex SDC", clean: "PowerFlex reached over IP" };
  if (ds.every((d) => d.nvme === "tcp")) return { lane: "IP network (NVMe/TCP)", card: "NVMe/TCP over the IP network", head: "NVMe/TCP", clean: "reached over NVMe/TCP, not FC" };
  return { lane: "IP network (iSCSI, NVMe/TCP)", card: "iSCSI or NVMe/TCP over the IP network", head: "iSCSI or NVMe/TCP", clean: "reached over iSCSI or NVMe/TCP, not FC" };
}

/** One card per NVMe/TCP controller of the selected paths: adapter, target ip:port, ANA state. */
function tcpCards(sel: PathRow[]): { key: string; value: string; sub: string; state: State; title: string }[] {
  const by = new Map<string, { key: string; value: string; sub: string; state: State; title: string; bad: number; n: number; nqn: string }>();
  for (const p of sel) {
    if (p.WWPN) continue;
    for (const c of p.NVMe ?? []) {
      if (c.Transport !== "tcp" && c.Transport !== "rdma") continue;
      const k = `${c.Adapter}|${c.Address || c.Controller || c.Number}`;
      let e = by.get(k);
      if (!e) {
        e = { key: k, value: `${c.Adapter || "adapter"} to ${c.Address || "target"}`, sub: "", state: "ok", title: "", bad: 0, n: 0, nqn: c.SubNQN };
        by.set(k, e);
      }
      e.n++;
      if (c.ANA === "inaccessible" || c.ANA === "persistent-loss") e.bad++;
      e.title = `${c.Transport === "rdma" ? "NVMe/RDMA" : "NVMe/TCP"} controller ${c.Controller || c.Number}\nsubsystem ${c.SubNQN}${c.Subsystem ? ` (${c.Subsystem})` : ""}\nno HBA, FI or switch port on this path`;
      const [w] = anaTag(c.ANA);
      if (!e.sub || e.state === "ok") e.sub = `${w} · no FI or switch`;
    }
  }
  return [...by.values()].map((e) => ({ ...e, state: (e.bad === 0 ? "ok" : e.bad < e.n ? "warn" : "crit") as State, sub: e.bad ? `${e.bad} of ${e.n} namespace${e.n === 1 ? "" : "s"} inaccessible` : e.sub }))
    .sort((a, b) => a.value.localeCompare(b.value, undefined, { numeric: true }));
}

type RightNode = { key: string; group: Card; device: Card; pick?: string; ip?: boolean; now?: number | null };

// Pause the moving dashes while the diagram is off screen (scrolled past): Chrome keeps ticking and painting an SVG
// animation nobody can see. A stable ref callback, so React attaches it once; React 19 runs the returned cleanup.
function pauseOffscreen(el: SVGSVGElement | null) {
  if (!el || typeof IntersectionObserver === "undefined") return;
  const io = new IntersectionObserver(([e]) => el.classList.toggle("off", !e.isIntersecting));
  io.observe(el);
  return () => io.disconnect();
}

export function SanPath(props: {
  vm: { VC: string; Name: string; Host: string; Datastore: string } & Pick<VMDetail, "Datastores">;
  paths: PathRow[];
  disks: Disk[];
  selected: string; // naa, or "" for every disk
  hops?: HopHealth;
  mode: PathMode;
  problems: Problem[];
  onSelect: (naa: string) => void;
}) {
  const { vm, paths, disks, selected, hops, mode, problems, onSelect } = props;
  const nav = useNavigate();
  const [open, setOpen] = useState<Record<string, boolean>>({});
  // Below about 1000 px (a 1180 px laptop) the fabric interconnect column folds into the HBA card
  // and the columns close up, so the drawing scales down less and its text stays readable.
  const box = useRef<HTMLDivElement>(null);
  const [boxW, setBoxW] = useState(0);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    setBoxW(el.clientWidth);
    const ro = new ResizeObserver(([e]) => setBoxW(e.contentRect.width));
    ro.observe(el);
    return () => ro.disconnect();
  }, [paths.length === 0]);
  const ports = useMemo(() => new Map((hops?.Ports ?? []).map((p) => [`${p.Switch}/${p.Port}`, p])), [hops]);
  const fe = useMemo(() => new Map((hops?.FEPorts ?? []).map((f) => [`${f.Array}/${f.Port}`, f])), [hops]);
  const groups = useMemo(() => new Map((hops?.Groups ?? []).map((g) => [gkey(g.Array, g.Name), g])), [hops]);
  const vols = useMemo(() => new Map((hops?.Volumes ?? []).map((v) => [v.NAA, v])), [hops]);
  const fis = useMemo(() => new Map((hops?.FIs ?? []).map((h) => [`${h.Domain}/${h.Side}`, h])), [hops]);
  // Each HBA's own latency from Aria (aria hosts.go), shown on its card when known.
  const aria = useQuery({ ...hostAriaQ(vm.VC, vm.Host), enabled: !!vm.Host });
  const compact = boxW > 0 && boxW < 1000;
  const step = compact ? 138 : COL;
  const cx = (i: number) => X0 + (compact && i >= 3 ? i - 1 : i) * step;
  if (paths.length === 0) return <div className="empty">No path: the VM has no host or no LUN in the inventory.</div>;
  const sel = selected ? paths.filter((p) => p.NAA === selected) : paths;
  const selDisks = selected ? disks.filter((d) => d.naa === selected) : disks;
  const badge = new Map<string, Problem>();
  for (const p of problems) for (const a of [p.at, ...(p.also ?? [])]) if (!badge.has(a)) badge.set(a, p);

  const rowsAll = buildRows(sel, ports, mode === "all", fe, true, fis);
  const hbaLat = new Map((aria.data?.HBAs ?? []).filter((h) => h.WWPN).map((h) => [h.WWPN.toLowerCase(), h]));
  for (const c of new Set(rowsAll.map((r) => r.hba))) {
    const h = hbaLat.get(c.at?.slice(4).toLowerCase() ?? "");
    if (!h) continue;
    if (h.HBA) c.value = h.HBA; // vmhba2: the name the ESXi admin knows; the pWWN is in the table below
    const mbs = h.ReadMBps != null || h.WriteMBps != null ? (h.ReadMBps ?? 0) + (h.WriteMBps ?? 0) : null;
    const lat = h.ReadMs != null || h.WriteMs != null ? Math.max(h.ReadMs ?? 0, h.WriteMs ?? 0) : null;
    // A healthy HBA shows its load ("120 MB/s · 0.6 ms"); a problem keeps its own words.
    if (c.state === "ok" && (mbs != null || lat != null)) c.sub = [mbs != null ? `${mbText(mbs)}` : "", lat != null ? ms(lat) : ""].filter(Boolean).join(" · ");
    else if (lat != null) c.sub = `${c.sub ?? ""} · ${ms(lat)}`;
    c.title = `${c.title ?? ""}\nHBA ${h.HBA}${mbs != null ? `: ${mbText(mbs)} (read ${mbText(h.ReadMBps ?? 0)}, write ${mbText(h.WriteMBps ?? 0)})` : ""}${lat != null ? `; latency (Aria) read ${ms(h.ReadMs)}, write ${ms(h.WriteMs)}` : ""}${h.QueueMs != null ? `, queue ${ms(h.QueueMs)}` : ""}`;
  }
  const hbaRows: HBALine[] = [];
  {
    const seenW = new Set<string>();
    for (const p of sel) {
      if (!p.WWPN || seenW.has(p.WWPN.toLowerCase())) continue;
      seenW.add(p.WWPN.toLowerCase());
      const a = hbaLat.get(p.WWPN.toLowerCase());
      const fh = p.UCSDomain ? fis.get(`${p.UCSDomain}/${p.FISide}`) : undefined;
      const fl = p.UCSDomain ? fiLane(p, fh) : null;
      const ph = p.Switch ? ports.get(`${p.Switch}/${p.SwitchPort}`) : undefined;
      const pst = p.Switch ? portState(ports, p.Switch, p.SwitchPort) : null;
      const ts = new Set(sel.filter((x) => x.WWPN === p.WWPN).flatMap((x) => (x.Targets ?? []).map((t) => t.WWPN)));
      hbaRows.push({
        hba: a?.HBA ?? "", wwpn: colonW(p.WWPN), fabric: p.Switch ? p.Fabric || "" : p.FISide || "",
        mbs: a && (a.ReadMBps != null || a.WriteMBps != null) ? (a.ReadMBps ?? 0) + (a.WriteMBps ?? 0) : null,
        lat: a && (a.ReadMs != null || a.WriteMs != null) ? Math.max(a.ReadMs ?? 0, a.WriteMs ?? 0) : null,
        fi: p.UCSDomain ? `${p.UCSDomain} FI-${p.FISide}${p.FIPortChannel ? `, PC ${p.FIPortChannel}` : (p.FIUplinks ?? []).length ? `, ${(p.FIUplinks ?? []).join(", ")}` : ""}` : p.FI || "",
        fiBusy: fh ? fh.Util ?? fh.MDSUtil ?? null : null, fiState: fl?.state ?? "none",
        port: p.Switch ? `${p.Switch} ${p.SwitchPort}` : "", members: p.SwitchPCMembers ?? [],
        portBusy: ph?.Util ?? null, portState: pst?.state ?? "none", portSub: pst?.sub ?? "", targets: ts.size,
      });
    }
    hbaRows.sort((x, y) => x.fabric.localeCompare(y.fabric) || x.hba.localeCompare(y.hba, undefined, { numeric: true }) || x.wwpn.localeCompare(y.wwpn));
  }
  const ipDisks = selDisks.filter((d) => d.ip);
  const rows = mode === "problems" ? rowsAll.filter((r) => r.state === "crit" || r.state === "warn") : rowsAll;
  const fabrics = [...new Set(rowsAll.map((r) => r.fabric))].sort((a, b) => (a === "" ? 1 : b === "" ? -1 : a.localeCompare(b)));
  const lanes = fabrics.map((f) => {
    const all = rows.filter((r) => r.fabric === f);
    const fold = !open[f] && all.length > 3;
    const shown: Row[] = fold ? all.slice(0, 2) : [...all];
    if (fold) {
      const rest = all.slice(2);
      const st = worst(...rest.map((r) => r.state));
      const blank: Card = { label: "", value: "", sub: "", state: "none" };
      shown.push({
        key: `${f}-more`, fabric: f, wwpn: "", state: st, collapsed: rest.length, fi: blank, port: blank, target: blank,
        hba: { label: "", value: `${moreText(rest)} on fabric ${f || "unknown"}`, sub: foldSub(rest, st), state: st },
      });
    }
    const lr = rowsAll.filter((r) => r.fabric === f);
    return { f, rows: shown, total: all.filter((r) => !r.off).length, hbas: new Set(lr.map((r) => r.wwpn)).size, up: new Set(lr.filter((r) => r.hba.state !== "crit").map((r) => r.wwpn)).size };
  });
  // PowerFlex: the ESXi SDC talks to the SDSs over IP, so there is no HBA,
  // FI or switch port to draw; one lane says so.
  // NVMe/TCP: one card per controller (ESXi's adapter to the array's ip:port, with its ANA state).
  if (ipDisks.length) {
    const blank: Card = { label: "", value: "", sub: "", state: "none" };
    const seen = ipDisks.every((d) => d.seen > 0);
    const tcp = tcpCards(sel);
    const ipRows: Row[] = tcp.map((c) => ({ key: `ip-${c.key}`, fabric: "IP", wwpn: "", state: c.state, collapsed: -1, fi: blank, port: blank, target: blank,
      hba: { label: "", value: c.value, sub: c.sub, state: c.state, title: c.title } }));
    if (!tcp.length || ipDisks.some((d) => d.nvme !== "tcp")) {
      ipRows.push({ key: "ip", fabric: "IP", wwpn: "", state: seen ? "ok" : "crit", collapsed: -1, fi: blank, port: blank, target: blank,
        hba: { label: "", value: ipWords(ipDisks.filter((d) => d.nvme !== "tcp").length ? ipDisks.filter((d) => d.nvme !== "tcp") : ipDisks).card, sub: seen ? "no HBA, FI or switch port on this path" : "the host does not see the volume", state: seen ? "ok" : "crit" } });
    }
    lanes.push({ f: "IP", total: ipRows.length, hbas: 0, up: 0, rows: ipRows });
  }
  // A device whose path type is not known gets no lanes, one line says so.
  const noPath = selDisks.filter((d) => d.noPath);
  if (noPath.length) {
    const blank: Card = { label: "", value: "", sub: "", state: "none" };
    lanes.push({ f: "?", total: 1, hbas: 0, up: 0, rows: [{ key: "nopath", fabric: "?", wwpn: "", state: "none", collapsed: -1, fi: blank, port: blank, target: blank,
      hba: { label: "", value: "path type not known", sub: noPath[0].noPath ?? "", state: "none" } }] });
  }

  // Right side: one storage box per row (PowerMax storage group, NetApp SVM,
  // PowerFlex pool), devices folded per box.
  const byGroup = new Map<string, Disk[]>();
  for (const d of selDisks) {
    const k = boxKey(d, vols);
    byGroup.set(k, [...(byGroup.get(k) ?? []), d]);
  }
  const boxHealth = (k: string): { state: State; sub: string; now: number | null } => {
    const ds = byGroup.get(k)!;
    if (k.startsWith("pf:") || k.startsWith("na:")) {
      // The box is as slow as its slowest disk.
      const hs = ds.map((d) => vols.get(d.naa)).filter((v): v is VolumeHealth => !!v && v.Now != null);
      if (!hs.length) return { state: hops ? "unknown" : "none", sub: hops ? (k.startsWith("na:") ? "no Harvest data" : "no stats") : "", now: null };
      const w = hs.sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0];
      return { ...groupState(w as unknown as GroupHealth, hops), now: w.Now };
    }
    if (k === "?") return { state: "unknown", sub: "array not known", now: null };
    const g = groups.get(k);
    return { ...groupState(g, hops), now: g?.Now ?? null };
  };
  const gk = [...byGroup.keys()].sort((a, b) => RANK.indexOf(boxHealth(a).state) - RANK.indexOf(boxHealth(b).state) || byGroup.get(b)!.length - byGroup.get(a)!.length || a.localeCompare(b));
  const MAXR = 4;
  const right: RightNode[] = [];
  for (const k of gk.slice(0, gk.length > MAXR ? MAXR - 1 : MAXR)) {
    const ds = byGroup.get(k)!;
    const gs = boxHealth(k);
    const hidden = ds.filter((d) => d.seen < d.paths);
    const one = ds.length === 1 ? ds[0] : undefined;
    const devState: State = hidden.length ? "crit" : gs.state === "crit" || gs.state === "warn" ? gs.state : "ok";
    const kind = (d: Disk) => (d.via === "rdm" ? "RDM" : "Datastore");
    let group: Card;
    if (k.startsWith("pf:")) {
      const [sys, pool] = k.slice(3).split("/");
      group = { label: `${sys} pool`, value: pool || "pool", sub: gs.sub, state: gs.state === "none" ? "ok" : gs.state, title: `PowerFlex system ${sys}, pool ${pool}`, to: pool ? dellPoolHref("powerflex", sys, pool) : undefined };
    } else if (k.startsWith("na:")) {
      const [cl, svm, vol] = k.slice(3).split("/");
      group = { label: cl !== "?" ? `NetApp ${cl}` : "NetApp", value: vol || "ONTAP", sub: cl !== "?" && gs.sub ? gs.sub : cl !== "?" ? `SVM ${svm}` : gs.sub, state: gs.state === "none" ? "ok" : gs.state,
        title: cl !== "?" ? `ONTAP cluster ${cl}, SVM ${svm}, volume ${vol}` : "ONTAP LUN; Harvest has no labels for it", to: cl !== "?" && vol ? objLink("netapp-volume", { cluster: cl, svm, volume: vol }) : undefined };
    } else if (k === "?") {
      group = { label: "Storage", value: "not known", sub: "no array data", state: "unknown" };
    } else {
      const [array, g] = k.split("/");
      const srp = ds.find((d) => d.srp)?.srp;
      group = { at: `group:${k}`, label: pmaxName(array), title: `PowerMax ${array}${g ? `, storage group ${g}` : ""}${srp ? `, pool ${srp}` : ""}`, value: g || "no storage group", sub: g ? gs.sub : "LUN in no group", state: g ? gs.state : "crit", to: g ? objLink("pmax-sg", { array, sg: g }) : undefined };
    }
    // PowerMax: "device 014D6" says it is the array's device ID, not the end of the NAA (the card's title has the NAA).
    const devLabel = (d: Disk) => (d.platform === "netapp" ? `NetApp ${devNoun(d)}` : d.platform === "powerflex" ? "PowerFlex volume" : d.platform === "powermax" ? `PowerMax ${kind(d) === "RDM" ? "RDM" : devNoun(d)}${d.device ? ", device ID" : ""}` : `${kind(d)} ${devNoun(d)}`);
    const devValue = (d: Disk) => (d.platform === "netapp" ? d.na?.LUN || vols.get(d.naa)?.Name || devName(d) : devName(d));
    right.push({
      key: k, ip: k.startsWith("pf:") || ds.every((d) => d.ip), now: gs.now,
      pick: one ? undefined : ds[0].naa,
      group,
      device: one
        ? { at: `dev:${one.naa}`, label: devLabel(one), value: devValue(one), title: d0Title(one), sub: one.seen < one.paths ? "host does not see it" : one.via === "rdm" ? "raw device map" : dsName(vm, one.naa, vm.Datastore), state: devState, to: `/luns/${enc(one.naa)}` }
        : { at: hidden[0] ? `dev:${hidden[0].naa}` : undefined, label: `${ds.length} ${ds.every(isNamespace) ? "namespaces" : "LUNs"}`, value: boxDevices(ds), sub: hidden.length ? `${hidden.length} not seen by host` : "select to list", state: devState },
    });
  }
  if (gk.length > MAXR) {
    const rest = gk.slice(MAXR - 1);
    const n = rest.reduce((s, k) => s + byGroup.get(k)!.length, 0);
    const st = worst(...rest.map((k) => boxHealth(k).state));
    right.push({ key: "more", group: { label: "More storage", value: `+${rest.length} more`, sub: st === "ok" ? "all within normal" : "see the Disks tab", state: st }, device: { label: "LUNs", value: `${n} more`, sub: "in the Disks tab", state: st } });
  }

  // Geometry: lane A above the VM row, lane B below it, others after.
  const top = 34;
  const gap = 56;
  const laneH = lanes.map((l) => 30 + l.rows.reduce((a, r) => a + rowSlot(r), 0));
  const laneY: number[] = [];
  let y = top;
  lanes.forEach((_, i) => {
    laneY.push(y);
    y += laneH[i] + (i === 0 && lanes.length > 1 ? gap : 16);
  });
  const lanesEnd = lanes.length ? laneY[lanes.length - 1] + laneH[lanes.length - 1] : top + 100;
  const midY = lanes.length > 1 ? laneY[0] + laneH[0] + gap / 2 : lanes.length ? laneY[0] + laneH[0] / 2 + 5 : top + 60;
  const rightTop = Math.max(top + 6, midY - ((right.length - 1) * RSTEP) / 2 - H / 2);
  const bottom = Math.max(lanesEnd, rightTop + (right.length - 1) * RSTEP + H);
  const height = bottom + 76;
  const rowCY = (li: number, ri: number) => {
    const rs = lanes[li].rows;
    let off = 0;
    for (let k = 0; k < ri; k++) off += rowSlot(rs[k]);
    return laneY[li] + (li === 0 ? 26 : 6) + off + rowCardH(rs[ri]) / 2;
  };
  const rightCY = (i: number) => rightTop + i * RSTEP + H / 2;
  /** Elbow from (x0,y0) right to xv, down or up to y1, right to x1. */
  const route = (x0: number, y0: number, xv: number, y1: number, x1: number) => {
    if (Math.abs(y1 - y0) < 1) return `M${x0},${y0} L${x1},${y1}`;
    const s = Math.sign(y1 - y0), r = Math.min(8, Math.abs(y1 - y0) / 2);
    return `M${x0},${y0} L${xv - r},${y0} Q${xv},${y0} ${xv},${y0 + s * r} L${xv},${y1 - s * r} Q${xv},${y1} ${xv + r},${y1} L${x1},${y1}`;
  };

  const lines: JSX.Element[] = [];
  const nodes: JSX.Element[] = [];
  const card = (c: Card, x: number, cy: number, key: string, onPick?: () => void) => {
    const s = STATE[c.state];
    const yy = cy - H / 2;
    const p = c.at ? badge.get(c.at) : undefined;
    const ps = p ? STATE[p.state] : s;
    const body = (
      <>
        <title>{`${c.label}: ${c.value}${c.sub ? `, ${c.sub}` : ""}${c.title ? ` (${c.title})` : ""}`}</title>
        <rect className="card" x={x} y={yy} width={W} height={H} rx={10} fill={s.fill} stroke={s.stroke} strokeWidth={s.sw} strokeDasharray={c.state === "unknown" ? "4 3" : undefined} />
        <text x={x + 10} y={yy + 19} fontSize={p ? fit(c.label, 12, 11.5, 15, 10) : 11.5} fill="#6a6175">{clip(c.label, p ? 16 : 18)}</text>
        {p ? (
          <>
            <circle cx={x + W - 15} cy={yy + 15} r={9.5} fill={ps.stroke} />
            <text x={x + W - 15} y={yy + 19.5} textAnchor="middle" fontSize={12} fontWeight={700} fill="#fff">{p.n}</text>
          </>
        ) : null}
        <text x={x + 10} y={yy + 40} fontSize={monoFit(clip(c.value, 17))} fontWeight={700} fill="#1e1b2e" fontFamily="ui-monospace, Menlo, Consolas, monospace">{clip(c.value, 17)}</text>
        <text x={x + 10} y={yy + 58} fontSize={fit(c.sub, 16, 12.5, 19, 11)} fill={c.state === "ok" || c.state === "none" ? "#463c55" : s.text} fontWeight={c.state === "crit" || c.state === "warn" ? 600 : 400}>{clip(c.sub, 19)}</text>
      </>
    );
    if (onPick) {
      nodes.push(<g key={key} className="cd pick" role="button" tabIndex={0} aria-label={`${c.label} in ${c.value}: show them`} onClick={onPick} onKeyDown={(e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), onPick())}>{body}</g>);
    } else if (c.to) {
      nodes.push(<a key={key} href={c.to} className="cd" onClick={(e) => { e.preventDefault(); nav(c.to!); }}>{body}</a>);
    } else {
      nodes.push(<g key={key} className="cd">{body}</g>);
    }
  };

  /** The array ports of one HBA, stacked: switch port on top, array port and its state below; a line from the MDS port to each. */
  /** Many ports for one HBA: one card, a summary on top, a cell per port (name, busy, direct mark). */
  const fanGrid = (r: Row, cy: number, stroke: string) => {
    const fan = r.fan!;
    const h = rowCardH(r), top = cy - h / 2, x = cx(5);
    const st = worst(...fan.map((c) => c.state));
    const s = STATE[st];
    const shown = fan.length > MAXCELL ? fan.slice(0, MAXCELL - 1) : fan;
    const rest = fan.slice(shown.length);
    const na = fan.some((c) => /LIF/.test(c.title ?? ""));
    // Short names per kind (LIFs apart from other array ports), so a shared prefix is cut within each.
    const isLIF = (c: Card) => /LIF/.test(c.title ?? "");
    const lifShort = shortNames(shown.filter(isLIF).map((c) => c.value)), otherShort = shortNames(shown.filter((c) => !isLIF(c)).map((c) => c.value));
    let li = 0, oi = 0;
    const names = shown.map((c) => (isLIF(c) ? lifShort[li++] : otherShort[oi++]));
    const nLIF = fan.filter(isLIF).length;
    const sws = new Set(fan.map((c) => c.label.split(" ")[0]));
    const other = fan.filter((c) => c.label && c.label.split(" ")[0] !== r.port.label).length;
    const known = fan.filter((c) => c.direct !== undefined);
    const direct = known.filter((c) => c.direct).length;
    const nonOpt = fan.filter((c) => c.alua === "non-optimized").length, unkAlua = fan.filter((c) => c.alua === "not known").length;
    const bad = fan.filter((c) => c.state === "crit" || c.state === "warn");
    lines.push(<path key={`gin-${r.key}`} className="ln" pathLength={1} d={`M${cx(4) + W},${cy} L${x},${cy}`} stroke={stroke} strokeWidth={3} fill="none" />);
    lines.push(<path key={`gout-${r.key}`} className="ln" pathLength={1} d={`M${x + W},${cy} L${ex},${cy}`} stroke={stroke} strokeWidth={3} fill="none" />);
    const kinds = nLIF && nLIF < fan.length ? `${nLIF} LIFs, ${fan.length - nLIF} ports` : `${fan.length} ${na ? "LIFs" : "ports"}`;
    const head = `${kinds}${sws.size === 1 ? ` on ${[...sws][0]}` : other && !(nLIF && nLIF < fan.length) ? `, ${other} on other MDS` : ""}`;
    const nr = r.notReporting ?? 0;
    const line2 = bad.length ? `${bad.length} ${bad.length === 1 ? "needs" : "need"} a look` : fan.some((c) => c.alua) ? `${direct ? `● ${direct} optimized` : ""}${nonOpt ? `${direct ? " · " : "○ "}${nonOpt} non-opt` : ""}${unkAlua ? `${direct || nonOpt ? " · " : ""}${unkAlua} not known` : ""}` : known.length ? `● direct ${direct}${nr ? "" : ` of ${known.length}`}` : "all fine";
    const line3 = nr ? `+${nr} zoned, not reporting` : "";
    const p = fan.map((c) => (c.at ? badge.get(c.at) : undefined)).find(Boolean);
    const cw = (W - 14 - 4) / 2;
    nodes.push(
      <g key={`grid-${r.key}`} className="cd">
        <title>{(r.nodes ? `LUN reported by ${r.nodes.join(", ")} (Selective LUN Map); only their LIFs are paths.\n` : "") + fan.map((c) => `${c.value} (${c.label}) ${c.sub}${c.alua ? `, ${c.alua}` : c.direct === true ? ", direct path (LUN's node)" : c.direct === false ? ", other node" : ""}`).join("\n")}</title>
        <rect className="card" x={x} y={top} width={W} height={h} rx={10} fill="#fff" stroke={s.stroke} strokeWidth={s.sw} />
        <text x={x + 8} y={top + 15} fontSize={10.5} fill="#6a6175">{clip(head, p ? 19 : 22)}</text>
        {p ? (
          <>
            <circle cx={x + W - 12} cy={top + 11} r={8} fill={STATE[p.state].stroke} />
            <text x={x + W - 12} y={top + 14.5} textAnchor="middle" fontSize={10} fontWeight={700} fill="#fff">{p.n}</text>
          </>
        ) : null}
        <text x={x + 8} y={top + 31} fontSize={11} fontWeight={600} fill={bad.length ? s.text : "#463c55"}>{clip(line2, 21)}</text>
        {line3 ? <text x={x + 8} y={top + h - 7} fontSize={9.5} fill="#6a6175">{clip(line3, 25)}</text> : null}
      </g>,
    );
    const cells: Card[] = rest.length ? [...shown, { label: "", value: `+${rest.length}`, sub: worst(...rest.map((c) => c.state)) === "ok" ? "fine" : "look", state: worst(...rest.map((c) => c.state)) }] : shown;
    cells.forEach((c, k) => {
      const cxx = x + 7 + (k % 2) * (cw + 4), yy = top + GHEAD + Math.floor(k / 2) * (CELLH + CELLG);
      const cs = STATE[c.state];
      const tint = c.state === "crit" ? "#fdeeea" : c.state === "warn" ? "#fbf3e2" : c.state === "unknown" ? "#fbf7f2" : "#f7f4fb";
      const nm = k < names.length ? names[k] : c.value;
      const pct = /^(\d+)% busy$/.exec(c.sub)?.[1];
      const v = pct ? `${pct}%` : CHIPSHORT[c.sub] ?? c.sub;
      const body = (
        <>
          <title>{`${c.value}${c.label ? ` on ${c.label}` : ""}: ${c.sub}${c.alua === "optimized" ? ", optimized (LUN's node)" : c.alua === "non-optimized" ? ", non-optimized (other node)" : c.alua === "not known" ? ", ALUA not known" : c.direct === true ? ", direct path (on the LUN's node)" : c.direct === false ? ", on the other node (indirect)" : ""}`}</title>
          <rect x={cxx} y={yy} width={cw} height={CELLH} rx={5} fill={tint} stroke={c.state === "ok" || c.state === "none" ? "#e6ddd2" : cs.stroke} strokeWidth={1} />
          {c.direct ? <circle cx={cxx + 6} cy={yy + 8} r={2.6} fill={stroke} /> : null}
          {c.alua === "non-optimized" ? <circle cx={cxx + 6} cy={yy + 8} r={2.4} fill="none" stroke={stroke} strokeWidth={1.2} /> : null}
          {c.alua === "not known" ? <text x={cxx + 6} y={yy + 11} textAnchor="middle" fontSize={8} fill="#6a6175">?</text> : null}
          <text x={cxx + 11} y={yy + 12} fontSize={10.5} fontWeight={700} fill="#1e1b2e" fontFamily="ui-monospace, Menlo, Consolas, monospace">{clip(nm, 6)}</text>
          <text x={cxx + 11} y={yy + 23} fontSize={9.5} fill={c.state === "ok" || c.state === "none" ? "#463c55" : cs.text} fontWeight={c.state === "crit" || c.state === "warn" ? 700 : 400}>{clip(v, 8)}</text>
        </>
      );
      nodes.push(c.to
        ? <a key={`gc-${r.key}-${k}`} href={c.to} className="cd" onClick={(e) => { e.preventDefault(); nav(c.to!); }}>{body}</a>
        : <g key={`gc-${r.key}-${k}`} className="cd">{body}</g>);
    });
  };
  const fanChips = (r: Row, cy: number, stroke: string) => {
    if (isGrid(r)) return fanGrid(r, cy, stroke);
    const fan = r.fan!, n = fanN(r);
    const shown = fan.length > n ? fan.slice(0, n - 1) : fan;
    const rest = fan.slice(shown.length);
    const top = cy - rowCardH(r) / 2;
    const x = cx(5);
    const rw = worst(...rest.map((c) => c.state));
    const chips: Card[] = rest.length
      ? [...shown, { label: `${rest.length} more port${rest.length > 1 ? "s" : ""}`, value: `+${rest.length}`, sub: rw === "ok" || rw === "none" ? "fine" : `worst ${rest[0].sub}`, state: rw,
          title: rest.map((c) => `${c.value} (${c.label}) ${c.sub}`).join("; "), to: rest[0].to }]
      : shown;
    chips.forEach((c, k) => {
      const yy = top + k * (CHIP + CGAP), ccy = yy + CHIP / 2;
      const s = STATE[c.state];
      lines.push(<path key={`fan-${r.key}-${k}`} className="ln" pathLength={1} d={route(cx(4) + W, cy, cx(4) + W + 10.5, ccy, x)} stroke={stroke} strokeWidth={2} fill="none" />);
      lines.push(<path key={`fan2-${r.key}-${k}`} className="ln" pathLength={1} d={route(x + W, ccy, ex + 10.5, cy, ex + 10.5)} stroke={stroke} strokeOpacity={0.5} strokeWidth={1.5} fill="none" />);
      const p = c.at ? badge.get(c.at) : undefined;
      const vw = Math.min(c.value.length, 10) * 7.3;
      const body = (
        <>
          <title>{`${c.label}: ${c.value}${c.sub ? `, ${c.sub}` : ""}${c.title ? ` (${c.title})` : ""}`}</title>
          <rect className="card" x={x} y={yy} width={W} height={CHIP} rx={7} fill={s.fill} stroke={s.stroke} strokeWidth={s.sw} strokeDasharray={c.state === "unknown" ? "4 3" : undefined} />
          <text x={x + 8} y={yy + 13} fontSize={10} fill="#6a6175">{clip(c.label, p ? 19 : 22)}</text>
          {p ? (
            <>
              <circle cx={x + W - 11} cy={yy + 10} r={7} fill={STATE[p.state].stroke} />
              <text x={x + W - 11} y={yy + 13.5} textAnchor="middle" fontSize={9.5} fontWeight={700} fill="#fff">{p.n}</text>
            </>
          ) : null}
          <text x={x + 8} y={yy + 28} fontSize={12} fontWeight={700} fill="#1e1b2e" fontFamily="ui-monospace, Menlo, Consolas, monospace">{clip(c.value, 10)}</text>
          <text x={x + W - 7} y={yy + 28} textAnchor="end" fontSize={10.5} fill={c.state === "ok" || c.state === "none" ? "#463c55" : s.text} fontWeight={c.state === "crit" || c.state === "warn" ? 600 : 400}>{chipSub(c.sub, Math.max(4, Math.floor((W - 22 - vw) / 5.6)))}</text>
        </>
      );
      nodes.push(c.to
        ? <a key={`fc-${r.key}-${k}`} href={c.to} className="cd" onClick={(e) => { e.preventDefault(); nav(c.to!); }}>{body}</a>
        : <g key={`fc-${r.key}-${k}`} className="cd">{body}</g>);
    });
  };

  const vmSt = latState(hops?.Write.Now, hops?.Write.Normal, hops?.SlowMs, hops?.SlowRatio);
  const selDisk = disks.find((d) => d.naa === selected);
  card({ label: selected ? `VM, ${selDisk?.via === "rdm" ? "RDM" : "datastore"}` : `VM, ${disks.length} disk${disks.length === 1 ? "" : "s"}`, value: vm.Name,
    sub: hops?.Write.Now != null ? `W ${ms(hops.Write.Now)}${hops.ReadNow != null ? `, R ${hops.ReadNow.toFixed(1)}` : ""}` : hops ? "no Aria samples" : "", state: vmSt === "none" ? "ok" : vmSt }, cx(0), midY, "vm");
  const upF = [...new Set(rowsAll.filter((r) => r.hba.state !== "crit" && r.fabric).map((r) => r.fabric))];
  const downH = new Set(rowsAll.filter((r) => r.hba.state === "crit").map((r) => r.wwpn)).size;
  card({ at: "host", label: "ESXi", value: vm.Host ? shortHost(vm.Host) : "unknown", title: vm.Host || undefined, to: vm.Host ? `/hosts/${enc(vm.VC)}/${enc(vm.Host)}` : undefined,
    sub: !rowsAll.length && ipDisks.length ? ipWords(ipDisks).head : upF.length === 1 ? `fabric ${upF[0]} only` : downH ? `${downH} HBA${downH > 1 ? "s" : ""} down` : `${new Set(rowsAll.map((r) => r.wwpn)).size} HBAs up`,
    state: rowsAll.length && (upF.length === 1 || downH) ? "crit" : "ok" }, cx(1), midY, "esx");
  lines.push(<path key="l-vm" className="ln" pathLength={1} d={`M${cx(0) + W},${midY} L${cx(1)},${midY}`} stroke="#1e1b2e" strokeWidth={3} fill="none" />);

  const sx = cx(1) + W, ex = cx(5) + W;
  // Fabrics with NVMe/FC paths (same HBAs and zoning as SCSI; ANA state on the target cards).
  const nvmeFC = new Set(sel.filter((p) => p.WWPN && (p.NVMe ?? []).some((c) => c.Transport === "fc")).map((p) => p.Fabric || ""));
  lanes.forEach((l, li) => {
    const fc = FAB[l.f] ?? FAB[""];
    const y0 = laneY[li];
    if (!(l.f === "IP" && lanes.length === 1)) nodes.push( // an IP-only path: the column head already says SDC over IP
      <text key={`lt-${l.f}`} x={cx(2) - 2} y={li === 0 ? y0 + 17 : y0 + laneH[li] - 8} fontSize={11.5} fontWeight={600} fill={fc.text}>
        {l.f === "IP" ? ipWords(ipDisks).lane : `${l.f ? `Fabric ${l.f}` : "Fabric unknown"}: ${l.up} of ${l.hbas} HBA${l.hbas === 1 ? "" : "s"} up${mode === "all" ? `, ${l.total} paths` : ""}${nvmeFC.has(l.f) ? " · NVMe/FC" : ""}`}
      </text>,
    );
    if (open[l.f] && l.total > 3) {
      nodes.push(
        <text key={`fold-${l.f}`} x={ex + 10} y={li === 0 ? y0 + 17 : y0 + laneH[li] - 8} textAnchor="end" fontSize={12} fontWeight={600} fill={fc.text} className="lk-svg" role="button" tabIndex={0}
          onClick={() => setOpen({ ...open, [l.f]: false })} onKeyDown={(e) => e.key === "Enter" && setOpen({ ...open, [l.f]: false })}>
          Fold this lane
        </text>,
      );
    }
    if (l.rows.length === 0) {
      nodes.push(<text key={`none-${l.f}`} x={cx(2)} y={y0 + 50} fontSize={13} fill="#6a6175">No problems on this fabric.</text>);
    }
    l.rows.forEach((r, ri) => {
      const cy = rowCY(li, ri);
      if (r.collapsed === -1) { // the IP lane: one wide card, lines to the PowerFlex boxes
        const x = cx(2), yy = cy - H / 2;
        const bad = r.state === "crit";
        lines.push(<path key={`ln-${r.key}`} className="ln" pathLength={1} d={route(sx, midY, sx + 10.5, cy, x)} stroke={bad ? "#cf3f1c" : "#2f7d6d"} strokeWidth={3} strokeDasharray="1 7" strokeLinecap="round" fill="none" />);
        right.forEach((n, k) => n.ip && lines.push(<path key={`lr-ip-${k}`} className="ln" pathLength={1} d={route(ex, cy, ex + 10.5, rightCY(k), cx(6))} stroke="#2f7d6d" strokeOpacity={0.6} strokeWidth={2} strokeDasharray="1 6" strokeLinecap="round" fill="none" />));
        lines.push(<path key={`ip-${r.key}`} d={`M${x + 6},${cy} L${ex},${cy}`} stroke="#2f7d6d" strokeOpacity={0.5} strokeWidth={2} strokeDasharray="1 7" strokeLinecap="round" fill="none" />);
        nodes.push(
          <g key={`ipc-${r.key}`} className="cd">
            {r.hba.title ? <title>{r.hba.title}</title> : null}
            <rect className="card" x={x} y={yy} width={ex - x} height={H} rx={10} fill={bad ? "#fdeeea" : r.state === "warn" ? "#fbf3e4" : "#f1f8f6"} stroke={bad ? "#cf3f1c" : r.state === "warn" ? "#8a5a00" : "#9cc9be"} strokeWidth={1.2} />
            <text x={x + 14} y={yy + 30} fontSize={13.5} fontWeight={700} fill="#1e1b2e">{r.hba.value}</text>
            <text x={x + 14} y={yy + 50} fontSize={12.5} fill={bad ? "#cf3f1c" : r.state === "warn" ? "#8a5a00" : "#463c55"}>{r.hba.sub}</text>
          </g>,
        );
        return;
      }
      if (r.collapsed) {
        lines.push(<path key={`ln-${r.key}`} d={route(sx, midY, sx + 10.5, cy, cx(2))} stroke={fc.stroke} strokeWidth={2} strokeDasharray="3 5" fill="none" />);
        const x = cx(2), yy = cy - H / 2;
        const expand = () => setOpen({ ...open, [l.f]: true });
        nodes.push(
          <g key={`more-${r.key}`} className="cd pick" role="button" tabIndex={0} aria-label={`Show ${r.collapsed} more paths on fabric ${l.f}`}
            onClick={expand} onKeyDown={(e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), expand())}>
            <rect className="card" x={x} y={yy} width={ex - x} height={H} rx={10} fill="#fff" stroke={STATE[r.state].stroke} strokeWidth={1.2} strokeDasharray="5 4" />
            <text x={x + 14} y={yy + 30} fontSize={13.5} fontWeight={700} fill="#1e1b2e">{r.hba.value}</text>
            <text x={x + 14} y={yy + 50} fontSize={12.5} fill={r.state === "ok" ? "#463c55" : STATE[r.state].text}>{`${r.hba.sub}. Select to show them.`}</text>
          </g>,
        );
        return;
      }
      if (r.off) { // zoned, outside the port group: a grey dotted line that stops at the port
        lines.push(<path key={`ln-${r.key}`} d={route(sx, midY, sx + 10.5, cy, ex)} stroke="#b9afc4" strokeWidth={2} strokeDasharray="2 6" fill="none" strokeLinecap="round" />);
        card(compact && r.fi.value !== "unknown" ? hbaWithFI(r) : r.hba, cx(2), cy, `h-${r.key}`);
        if (!compact) card(r.fi, cx(3), cy, `f-${r.key}`);
        card(r.port, cx(4), cy, `p-${r.key}`);
        card(r.target, cx(5), cy, `t-${r.key}`);
        return;
      }
      const broken = r.hba.state === "crit" || r.target.at?.startsWith("zone:") || r.target.at?.startsWith("pg:");
      lines.push(<path key={`ln-${r.key}`} className={broken ? undefined : "ln"} pathLength={1} d={route(sx, midY, sx + 10.5, cy, fanN(r) ? cx(4) + W : ex)} stroke={broken ? "#cf3f1c" : fc.stroke} strokeWidth={3} strokeDasharray={broken ? "6 6" : undefined} fill="none" strokeLinecap="round" />);
      if (!broken) {
        lines.push(<g key={`fl-${r.key}`} clipPath="url(#sp-flclip)"><path className="fl" d={`M${cx(2) - 16},${cy} L${fanN(r) ? cx(4) + W : ex},${cy}`} stroke="#fff" strokeWidth={1.6} fill="none" /></g>);
        right.forEach((n, k) => !n.ip && lines.push(<path key={`lr-${r.key}-${k}`} className="ln" pathLength={1} d={route(ex, cy, ex + 10.5, rightCY(k), cx(6))} stroke={fc.stroke} strokeOpacity={0.5} strokeWidth={2} fill="none" />));
      }
      card(compact && r.fi.value !== "unknown" ? hbaWithFI(r) : r.hba, cx(2), cy, `h-${r.key}`);
      if (!compact) card(r.fi, cx(3), cy, `f-${r.key}`);
      card(r.port, cx(4), cy, `p-${r.key}`);
      if (fanN(r)) fanChips(r, cy, fc.stroke);
      else card(r.target, cx(5), cy, `t-${r.key}`);
    });
  });

  right.forEach((n, i) => {
    const cy = rightCY(i);
    const hot = n.device.state === "crit" || n.group.state === "crit";
    lines.push(<path key={`gd-${n.key}`} className="ln" pathLength={1} d={`M${cx(6) + W},${cy} L${cx(7)},${cy}`} stroke={hot ? "#cf3f1c" : "#1e1b2e"} strokeWidth={hot ? 5 : 3} fill="none" strokeLinecap="round" />);
    if (hot) lines.push(<path key={`gh-${n.key}`} className="hot" d={`M${cx(6) + W - 16},${cy} L${cx(7)},${cy}`} stroke="#fff" strokeWidth={2} fill="none" strokeLinecap="round" />);
    card(n.group, cx(6), cy, `g-${n.key}`);
    card(n.device, cx(7), cy, `d-${n.key}`, n.pick ? () => onSelect(n.pick!) : undefined);
  });

  // Where the time goes: the array's share is its storage group's latency;
  // the rest (guest, host queue, fabric) is the VM's latency minus that.
  const vmNow = hops?.Write.Now ?? null;
  const gNows = right.map((n) => n.now).filter((v): v is number => v != null);
  const arrNow = gNows.length ? Math.max(...gNows) : null;
  if (vmNow != null && arrNow != null) {
    const by = height - 50;
    const rest = Math.max(0, vmNow - arrNow);
    const arrHot = arrNow >= rest && arrNow >= 2;
    const restHot = rest > arrNow && rest >= 2;
    const brk = (x1: number, x2: number, label: string, hot: boolean, k: string) => (
      <g key={k} className="cd">
        <path d={`M${x1},${by} L${x1},${by + 8} L${x2},${by + 8} L${x2},${by}`} fill="none" stroke={hot ? "#cf3f1c" : "#463c55"} strokeWidth={hot ? 3 : 1.5} />
        <text x={(x1 + x2) / 2} y={by + 28} textAnchor="middle" fontSize={13} fontWeight={hot ? 700 : 600} fill={hot ? "#cf3f1c" : "#463c55"}>{label}</text>
      </g>
    );
    nodes.push(<text key="where" x={X0} y={by - 12} fontSize={12} fontWeight={600} fill="#6a6175">{`Where the ${ms(vmNow)} goes`}</text>);
    nodes.push(brk(cx(0), ex, `${rowsAll.length ? "Guest, host queue and fabric" : "Guest, host and IP network"} ${ms(rest)}`, restHot, "b1"));
    nodes.push(brk(cx(6), cx(7) + W, `Array ${ms(arrNow)}`, arrHot, "b2"));
  }

  // Column heads follow what is drawn: no FC heads over a PowerFlex-only (SDC over IP) path,
  // and the storage columns named for the platform.
  const plats = new Set(selDisks.map((d) => d.platform));
  const only = plats.size === 1 ? [...plats][0] : "";
  const groupHead = only === "netapp" ? "NetApp volume" : only === "powerflex" ? "PowerFlex pool" : only === "powermax" || !only && !plats.has("netapp") && !plats.has("powerflex") ? "Storage group" : "Group, volume or pool";
  const nsAll = selDisks.length > 0 && selDisks.every(isNamespace);
  const devHead = only === "netapp" ? `NetApp ${nsAll ? "namespace" : "LUN"}` : only === "powerflex" ? "PowerFlex volume" : nsAll ? "Namespace" : "LUN";
  const fcHeads = rowsAll.length ? ([["HBA", 2], ["Fabric interconnect", 3], ["MDS switch port", 4], [only === "netapp" ? "NetApp LIF" : "Array port", 5]] as [string, number][]).filter(([, i]) => !(compact && i === 3)) : [];
  const heads: [string, number][] = [["VM", cx(0) + W / 2], ["ESXi host", cx(1) + W / 2],
    ...(fcHeads.length ? fcHeads.map(([h, i]): [string, number] => [compact && i === 2 ? "HBA and FI" : h, cx(i) + W / 2]) : [["SDC over IP", (cx(2) + ex) / 2] as [string, number]]),
    [groupHead, cx(6) + W / 2], [devHead, cx(7) + W / 2]];
  const what = selDisk ? `${devNoun(selDisk)} ${devName(selDisk)}` : `all ${disks.length} disks`;
  return (
    <div ref={box} style={{ overflowX: "auto" }}>
      {/* Fits a 1180 px laptop without a sideways scroll (the LUN column was cut off); scrolls only below that. */}
      <div style={{ minWidth: 820, padding: "8px 12px 4px" }}>
        <svg ref={pauseOffscreen} className="sp" viewBox={`0 0 ${cx(7) + W + (compact ? 20 : 31)} ${height}`} style={{ width: "100%", height: "auto", display: "block" }} role="group"
          aria-label={`SAN path for ${vm.Name}, ${what}: ${lanes.map((l) => `fabric ${l.f || "unknown"} ${l.up} of ${l.hbas} HBAs up`).join(", ")}${problems.length ? `; ${problems.length} problem${problems.length > 1 ? "s" : ""}` : ""}`}>
          {heads.map(([h, x]) => <text key={h} x={x} y={20} textAnchor="middle" fontSize={12} fontWeight={600} fill="#6a6175">{h}</text>)}
          <defs><clipPath id="sp-flclip" clipPathUnits="userSpaceOnUse"><rect x={cx(2)} y={0} width={ex - cx(2)} height={height} /></clipPath></defs>
          {lines}
          {nodes}
        </svg>
      </div>
      {hbaRows.length ? <HBATable rows={hbaRows} /> : null}
    </div>
  );
}

/** One HBA of the path in the table under the drawing: its full pWWN and the load on every hop. */
export type HBALine = { hba: string; wwpn: string; fabric: string; mbs: number | null; lat: number | null; fi: string; fiBusy: number | null; fiState: State;
  port: string; members: string[]; portBusy: number | null; portState: State; portSub: string; targets: number };

/** pWWN in colon form, lower case ("20:00:00:25:b5:0a:00:1f"), whatever the source wrote. */
export function colonW(w: string): string {
  const h = w.replace(/[^0-9a-fA-F]/g, "").toLowerCase();
  return h.length === 16 ? h.match(/../g)!.join(":") : w.toLowerCase();
}

const toneOf = (st: State) => (st === "crit" ? "bad" : st === "warn" ? "warn" : "");
const busyText = (x: number | null) => (x == null ? "–" : `${Math.round(Math.min(x, 1) * 100)}%`);

function CopyW({ w }: { w: string }) {
  const [done, setDone] = useState(false);
  const copy = () => void copyText(w).then((ok) => { if (ok) { setDone(true); setTimeout(() => setDone(false), 1200); } });
  return <button type="button" className="btn xs" onClick={copy} title={`Copy ${w}`} aria-label={`Copy pWWN ${w}`}>{done ? "copied" : "copy"}</button>;
}

/** Every HBA of the path: name, full pWWN (copyable), and how busy each hop is (HBA MB/s, FI uplinks, MDS port or port-channel). */
function HBATable({ rows }: { rows: HBALine[] }) {
  return (
    <div style={{ padding: "4px 12px 8px" }}>
      <table className="st-tbl sp-hbas" aria-label="HBAs on this path">
        <thead><tr><th>HBA</th><th>pWWN</th><th>Fabric</th><th className="num">HBA load</th><th>Fabric interconnect</th><th className="num">FI uplinks busy</th><th>MDS port</th><th className="num">Port busy</th><th className="num">Array ports</th></tr></thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.wwpn}>
              <td className="mono">{r.hba || "–"}</td>
              <td className="mono"><span style={{ userSelect: "all" }}>{r.wwpn}</span> <CopyW w={r.wwpn} /></td>
              <td>{r.fabric || "–"}</td>
              <td className="num">{r.mbs != null ? mbText(r.mbs) : "–"}{r.lat != null ? ` · ${ms(r.lat)}` : ""}</td>
              <td>{r.fi || "–"}</td>
              <td className={`num ${toneOf(r.fiState)}`}>{busyText(r.fiBusy)}</td>
              <td title={r.members.length ? `members ${r.members.join(", ")}` : undefined}>{r.port || "–"}{r.members.length ? <span className="muted"> ({r.members.length} links: {r.members.join(", ")})</span> : null}</td>
              <td className={`num ${toneOf(r.portState)}`} title={r.portSub}>{busyText(r.portBusy)}{r.portState !== "ok" && r.portSub && !/% busy$/.test(r.portSub) ? ` · ${r.portSub}` : ""}</td>
              <td className="num">{r.targets || "–"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** Font size that fits a card: full size up to a chars, smaller up to b. */
function fit(s: string, a: number, big: number, b: number, small: number): number {
  return s.length <= a ? big : s.length <= b ? small + ((big - small) * (b - s.length)) / (b - a) : small;
}

/** Monospace value line: the largest size (13 px down to 10 px) that keeps the name inside the card's 104 px. */
function monoFit(s: string): number {
  return Math.max(10, Math.min(13, 104 / (0.61 * Math.max(1, s.length))));
}

function clip(s: string, n: number): string {
  return s.length > n ? `${s.slice(0, n - 1)}…` : s;
}

/**
 * Every object on the VM's path as a link, by layer, so each one opens its own page:
 * host, HBAs, fabric interconnects, switch ports, zones, array ports (LIF or FE port),
 * nodes or directors, volumes or storage groups, LUNs, aggregates or pools, arrays.
 * The drawing above has room for one card per hop; this row names all of them.
 */
export function PathObjects({ paths, selected }: { paths: PathRow[]; selected?: string }) {
  const rows = selected ? paths.filter((p) => p.NAA === selected) : paths;
  const layers: [string, Map<string, string>][] = [
    ["Host", new Map()], ["HBAs", new Map()], ["Fabric interconnects", new Map()], ["Switch ports", new Map()], ["Zones", new Map()],
    ["Array ports", new Map()], ["Nodes and directors", new Map()], ["Volumes and groups", new Map()], ["LUNs", new Map()],
    ["Aggregates and pools", new Map()], ["Arrays", new Map()],
  ];
  const add = (i: number, label: string, to: string) => { if (label && to && !layers[i][1].has(label)) layers[i][1].set(label, to); };
  for (const p of rows) {
    if (p.Host) {
      add(0, p.Host.split(".")[0], `/hosts/${enc(p.VC)}/${enc(p.Host)}`);
      if (p.WWPN) add(1, `HBA ${shortW(p.WWPN)}`, `/hosts/${enc(p.VC)}/${enc(p.Host)}?sec=paths`);
    }
    if (p.UCSDomain) add(2, `${p.UCSDomain} FI-${p.FISide}`, fiLink(p.UCSDomain, p.FISide));
    if (p.Switch) add(3, `${p.Switch} ${p.SwitchPort}`, portLink(p.Switch, p.SwitchPort));
    for (const t of p.Targets ?? []) {
      if (t.Zone && p.Fabric) add(4, t.Zone, objLink("mds-zone", { fabric: p.Fabric, fsite: p.FabricSite || undefined, vsan: p.VSAN ? String(p.VSAN) : undefined, name: t.Zone }));
      if (t.Switch) add(3, `${t.Switch} ${t.SwitchPort}`, portLink(t.Switch, t.SwitchPort));
      if (t.FEPort && t.Array) {
        add(5, t.FEPort, pmaxPortHref(t.Array, t.FEPort));
        add(6, t.FEPort.split(":")[0], objLink("pmax-director", { array: t.Array, director: t.FEPort.split(":")[0] }));
      } else if (t.LIF) {
        add(5, t.LIF, naLIFHref(t.WWPN));
        const node = t.Node || t.HomeNode;
        if (node && t.Cluster) add(6, node, objLink("netapp-node", { cluster: t.Cluster, node }));
      }
    }
    const na = p.NetApp;
    if (na?.Cluster) {
      if (na.Volume) add(7, na.Volume, objLink("netapp-volume", { cluster: na.Cluster, svm: na.SVM, volume: na.Volume }));
      if (na.Node) add(6, na.Node, objLink("netapp-node", { cluster: na.Cluster, node: na.Node }));
      if (na.Aggr) add(9, na.Aggr, objLink("netapp-aggr", { cluster: na.Cluster, aggr: na.Aggr }));
      add(10, `NetApp ${na.Cluster}`, arrayLink(na.Cluster, "ontap"));
    } else if (p.PFSystem) {
      if (p.PFVolume) add(7, p.PFVolume, objLink("pflex-volume", { system: p.PFSystem, volume: p.PFVolume }));
      if (p.PFPool) add(9, p.PFPool, dellPoolHref("powerflex", p.PFSystem, p.PFPool));
      add(10, `PowerFlex ${p.PFSystem}`, objLink("pflex-system", { system: p.PFSystem }));
    } else if (p.Array) {
      for (const g of p.StorageGroups ?? []) add(7, g, objLink("pmax-sg", { array: p.Array, sg: g }));
      if (p.SRP && p.Platform === "powermax") add(9, `${p.SRP} on ${arrayLabel(p.Array)}`, dellPoolHref("powermax", p.Array, p.SRP));
      add(10, arrayLabel(p.Array), arrayLink(p.Array, p.Platform === "vast" ? "vast" : "powermax"));
    }
    if (p.NAA) add(8, p.Device || shortNAA(p.NAA), `/luns/${enc(p.NAA)}`);
  }
  const shown = layers.filter(([, m]) => m.size > 0);
  if (!shown.length) return null;
  return (
    <dl className="pobj" aria-label="Everything on this path">
      {shown.map(([name, m]) => (
        <div key={name}>
          <dt>{name}</dt>
          <dd>{[...m.entries()].slice(0, 12).map(([label, to]) => <Link key={label} to={to}>{label}</Link>)}{m.size > 12 ? <span className="muted">+{m.size - 12}</span> : null}</dd>
        </div>
      ))}
    </dl>
  );
}
