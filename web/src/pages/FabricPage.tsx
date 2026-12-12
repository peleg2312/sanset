import { fabricValue, useSite } from "../site";
import { fabricPeers } from "./infraLinks";
import { useCounts } from "../components/openProblems";
import { fabricQ } from "../queries";
import { Fragment, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import "./fabric.css";
import { useVirtualizer } from "@tanstack/react-virtual";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { switchTab } from "../links";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, arrayLabel, enc, fiLink, loginsUnread, loginsUnreadWhy, fmtDateTime, healthPath, num, qs, ratio, refLink, type CongestedPort, type CongestionResp, type HealthScore, type Issue, type OpticPort, type OpticsResp, type PortLogin, type SwitchDetail, type SwitchHealthResp, type SwitchPort, type Switch, type HealthCheck, type FabricMapResp, type ZonesResp } from "../api";
import { SwitchHardware } from "./SwitchInventoryPage";
import { SwitchConfig } from "./SwitchConfig";
import { LogEvents } from "../components/LogEvents";
import { IslTable } from "../components/PortChannels";
import { ArrayLink, ArrayPortLink } from "../components/ArrayLink";
import { ChangeList, usePathChanges } from "../components/ChangeList";
import { eventsQuery, type EventsResp } from "../events";
import { SwitchConnected } from "./SwitchConnected";
import { islLinkTester, islTester, pcIsISL } from "../islkind";
import { ObjectNotes } from "../components/Memory";
import { CauseHelp, PortLoad } from "../components/PortLoad";
import { useUrlState } from "../components/urlState";
import { ListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { SortTh, sortRows } from "../components/SortTh";
import { facetOpts, matchText, type RowFilters } from "../components/listFilter";
import { ErrLine, Failed, Loading, LoadingRows } from "../components/Status";
import { HealthBadge } from "../components/HealthBadge";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { has, usePresent } from "../components/present";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { LiveCheck } from "../components/LiveCheck";
import { PortTraffic } from "../components/PortTraffic";
import { FabricPairTotals, FabricTotals } from "../components/FabricTotals";
import { OpticsTable, dbm } from "./OpticsPage";
import { CongestionTable, causeText, congestionRoles, txWaitText, waitPct } from "./CongestionPage";
import { Initiator, Target, ms, verdictText, type FlowRow } from "./FlowsPage";

function when(iso: string): string {
  const d = new Date(iso);
  return isNaN(d.getTime()) || d.getFullYear() < 2000 ? "unknown" : fmtDateTime(d);
}

function FabricTag({ f }: { f: string }) {
  return <span className={`tag ${f === "B" ? "lane-b" : "lane-a"}`}>Fabric {f || "?"}</span>;
}

type PortCell = { Port: string; State: string };
type ProblemPort = { Switch: string; Fabric: string; Port: string; State: string; WWPN: string; Host: string; Attached: string; CRC: number | null; Util: number | null; TxWaitPct: number | null; Cause: string; Array?: string; ArrayPort?: string };
type FabricSide = { Fabric: string; Site?: string; Switches: string[]; Ports: number; PortsUsed: number; Logins: number; Zones: number; Problems: number };
export type FabricHealth = {
  Sides: FabricSide[] | null; Symmetry: { HostsOneFabric: number; HBAsNotLoggedIn: number; Zones: Record<string, number> };
  Maps: Record<string, PortCell[]>; MapCounts?: Record<string, Record<string, number>>; Problems: ProblemPort[] | null; Hygiene: Record<string, number>; Examples: Issue[] | null; Metrics: boolean; Errors: string[] | null; PortsSeen: number;
  // Problems holds only the worst ports (default 200) of the fabric and kind asked for;
  // ProblemsTotal counts them all, ProblemCounts counts every problem port per state.
  ProblemsTotal?: number; ProblemCounts?: Record<string, number> | null; Truncated?: boolean;
};

const stateLabel: Record<string, string> = { look: "Off normal", log: "In syslog", ok: "Healthy", busy: "Busy link", flap: "Flapping", drain: "Slow drain", errors: "Errors", down: "Link down", nozone: "Not zoned", unused: "Not used" };
const problemTypes: [string, string][] = [["", "Any problem"], ["flap", "Flapping"], ["errors", "Errors (CRC)"], ["drain", "Slow drain"], ["busy", "Busy"], ["down", "Link down"], ["nozone", "Not zoned"]];
const hygieneText: Record<string, string> = {
  zone_member_offline: "Zones with a member that logs in nowhere",
  hba_not_zoned: "Host HBAs logged in but in no zone",
  hba_not_logged_in: "Host HBAs logged in to no polled switch",
  hba_login_unknown: "Host HBAs whose switch is not read yet",
  zone_member_unresolved: "Zone members without a pWWN",
};
// Rows counted by the Zones page's flags (docs/fabric-pages.md), so /fabric and /zones agree.
const zoneFlagOf: Record<string, string> = { zone_member_offline: "member_offline", zone_member_unresolved: "unresolved" };
// "unknown device 20:03:00:a0:98:6e:00:42" reads as "NetApp port …00:42" (NetApp's OUI), full WWPN on hover.
function attachedText(p: ProblemPort): string {
  if (!p.Attached.startsWith("unknown device") || !p.WWPN) return p.Attached;
  const t = p.WWPN.split(":").slice(-2).join(":");
  return p.WWPN.toLowerCase().includes(":00:a0:98:") ? `NetApp port …${t}` : `Unknown device …${t}`;
}
const pct = (v: number | null, d = 0) => (v == null ? "–" : `${(Math.min(v, 1) * 100).toFixed(d)}%`); // a share of line rate: a full link is 100%

// The words a team note on a port problem uses, for the team notes search.
const problemWords: Record<string, string> = { drain: "slow drain txwait", errors: "crc errors", flap: "flap", busy: "busy congestion", down: "link down", nozone: "not zoned" };

const mapStates = ["ok", "busy", "drain", "errors", "flap", "down", "nozone"];

// Waiting for credits on a link over 70% busy is the link being too small, not a slow device: the
// congestion page calls it "Busy link", so the fabric page, its counts and the port maps say the same.
const rankOf: Record<string, number> = { flap: 0, down: 1, errors: 2, drain: 3, busy: 4, nozone: 5 };
function agree(h: FabricHealth): FabricHealth {
  const moved = new Set<string>();
  const probs = (h.Problems ?? []).map((p) => {
    // The API's long busy-link text wraps at laptop width; one short cause for every busy link.
    if (p.State === "busy" && p.Cause.startsWith("Busy link")) return { ...p, Cause: "Busy link: needs more bandwidth" };
    if (p.State !== "drain" || (p.Util ?? 0) < 0.7) return p;
    moved.add(`${p.Switch}|${p.Port}`);
    return { ...p, State: "busy", Cause: "Busy link: needs more bandwidth" };
  });
  if (!moved.size) return { ...h, Problems: probs };
  probs.sort((x, y) => (rankOf[x.State] ?? 5) - (rankOf[y.State] ?? 5));
  const maps: Record<string, PortCell[]> = {};
  const counts: Record<string, Record<string, number>> = {};
  for (const [sw, cs] of Object.entries(h.Maps)) {
    maps[sw] = cs.map((c) => (moved.has(`${sw}|${c.Port}`) ? { ...c, State: "busy" } : c));
    counts[sw] = countStates(maps[sw]);
  }
  return { ...h, Problems: probs, Maps: maps, MapCounts: counts };
}
function countStates(cells: PortCell[]): Record<string, number> {
  const n: Record<string, number> = {};
  for (const c of cells) n[c.State] = (n[c.State] ?? 0) + 1;
  return n;
}
/** A switch's map cells per state: from the API (MapCounts), else counted here (an older API). */
const countsOf = (h: FabricHealth, sw: string) => h.MapCounts?.[sw] ?? countStates(h.Maps[sw] ?? []);
const lookOf = (n: Record<string, number>) => Object.entries(n).reduce((a, [st, k]) => (st === "ok" || st === "unused" ? a : a + k), 0);
const addCounts = (ns: Record<string, number>[]) => {
  const out: Record<string, number> = {};
  for (const n of ns) for (const [st, k] of Object.entries(n)) out[st] = (out[st] ?? 0) + k;
  return out;
};

const healthQ = { queryKey: ["fabrichealth"], queryFn: ({ signal }: { signal: AbortSignal }) => api<FabricHealth>("/api/fabric/health", signal), refetchInterval: 60_000, select: agree };

function PortMap({ name, cells, fabric, pick, sel, title = true }: { name: string; cells: PortCell[]; fabric: string; pick: (port: string) => void; sel?: string; title?: boolean }) {
  const mods = new Map<string, PortCell[]>();
  // "fc1/5" sits in module fc1; port-channels ("port-channel1") share one short "po" row.
  const mod = (p: string) => (p.includes("/") ? p.split("/")[0] : "po");
  const cellNo = (p: string) => (p.includes("/") ? p.split("/")[1] : p.replace(/^\D+/, ""));
  for (const c of cells) {
    const m = mod(c.Port);
    const list = mods.get(m);
    if (list) list.push(c);
    else mods.set(m, [c]);
  }
  return (
    <div className="fz-pm">
      {title && <b className={fabric === "B" ? "lane-b-t" : "lane-a-t"}><Link to={`/fabric/${enc(name)}`}>{name}</Link></b>}
      {[...mods].map(([m, list]) => (
        <div key={m} className="fz-pmrow">
          <span title={m === "po" ? "port-channels" : undefined}>{m}</span>
          {list.map((c) => (
            <button key={c.Port} type="button" className={`pc ${c.State}${sel === c.Port ? " sel" : ""}`} aria-pressed={sel === c.Port}
              title={`${name} ${c.Port}: ${stateLabel[c.State] ?? c.State}`} aria-label={`${c.Port}, ${stateLabel[c.State] ?? c.State}`}
              onClick={() => pick(c.Port)}>{cellNo(c.Port)}</button>
          ))}
        </div>
      ))}
    </div>
  );
}

function MapLegend({ n, log = 0 }: { n: Record<string, number>; log?: number }) {
  return (
    <div className="fz-legend" aria-label="Port colours">
      {mapStates.map((st) => <span key={st}><span className={`pc ${st}`} />{stateLabel[st]}{st !== "ok" && n[st] ? <em>{n[st]}</em> : null}</span>)}
      {log > 0 && <span title="Ports that look fine now but syslog flagged in the last 24 h (port-monitor trip, link failure, credit loss)"><span className="pc log" />{stateLabel.log}<em>{log}</em></span>}
    </div>
  );
}

// FabricList is the fabric page: both fabrics side by side, port maps, problem ports and zoning hygiene.
export function FabricList() {
  const q = useQuery(fabricQ());
  const counts = useCounts();
  const [{ fabric, kind, pair, page, q: text, sw: swF, sort }, set] = useUrlState({ fabric: "", kind: "", pair: 0, page: 0, q: "", sw: "", sort: "" });
  // Unfiltered, this is the switch page's query too. Filtered, the server picks the worst ports of that fabric and kind.
  const hq = useQuery({
    queryKey: fabric || kind ? ["fabrichealth", fabric, kind] : ["fabrichealth"],
    queryFn: ({ signal }) => api<FabricHealth>(`/api/fabric/health${qs({ fabric, kind })}`, signal),
    refetchInterval: 60_000,
    placeholderData: keepPreviousData,
    select: agree,
  });
  // Per-switch optics, congestion and health for the Switches table: one fetch each (the same queries as their pages).
  const oq = useQuery({ queryKey: ["optics"], queryFn: ({ signal }) => api<OpticsResp>("/api/fabric/optics", signal), refetchInterval: 300_000, retry: false });
  const cq = useQuery({ queryKey: ["congestion"], queryFn: ({ signal }) => api<CongestionResp>("/api/fabric/congestion", signal), refetchInterval: 60_000, retry: false });
  const sq = useQuery({ queryKey: ["switch-health"], queryFn: ({ signal }) => api<SwitchHealthResp>("/api/fabric/switch-health", signal), refetchInterval: 300_000, retry: false });
  const mq = useQuery({ queryKey: ["fabric-map"], queryFn: ({ signal }) => api<FabricMapResp>("/api/fabric/map", signal), refetchInterval: 60_000, retry: false });
  // Zone flags from the Zones page (the same rules), so the two pages agree.
  const zq = useQuery({ queryKey: ["zones-summary"], queryFn: ({ signal }) => api<ZonesResp>("/api/fabric/zones?limit=0", signal), staleTime: 60_000, retry: false });
  const perSwitch = useMemo(() => {
    const n = (rows: { Switch: string }[] | undefined) => {
      const m = new Map<string, number>();
      for (const r of rows ?? []) m.set(r.Switch, (m.get(r.Switch) ?? 0) + 1);
      return m;
    };
    return { optics: n(oq.data?.Ports.filter((p) => p.State !== "ok")), cong: n(cq.data?.Ports), health: new Map((sq.data?.Switches ?? []).map((x) => [x.Switch, x])) };
  }, [oq.data, cq.data, sq.data]);
  const [open, setOpen] = useState("");
  const nav = useNavigate();
  const pr = usePresent();
  const { site } = useSite();
  if (q.isPending || hq.isPending) return <Loading what="the fabric" />;
  if (q.isError) return <Failed error={q.error} />;
  if (hq.isError) return <Failed error={hq.error} />;
  const sw = q.data.Switches ?? [];
  const fis = q.data.FIs ?? [];
  const h = hq.data;
  const sides = h.Sides ?? [];
  // The footer counts the ports of the fabric asked for (the all-fabrics total only when none is).
  const portsIn = fabric && sides.some((x) => x.Fabric === fabric) ? sides.filter((x) => x.Fabric === fabric).reduce((t, x) => t + x.Ports, 0) : h.PortsSeen;
  // Each filter's options count under the others (the switch list: only the chosen fabric's, matching the search).
  const probFilters: RowFilters<NonNullable<FabricHealth["Problems"]>[number]> = {
    fabric: fabric && ((p) => p.Fabric === fabric),
    kind: kind && ((p) => p.State === kind),
    sw: swF && ((p) => p.Switch === swF),
    q: text && ((p) => matchText(text, p.Switch, p.Port, p.Attached, p.Host, p.WWPN, p.Cause, p.Array && arrayLabel(p.Array))),
  };
  const probsAll = (h.Problems ?? []).filter((p) => (!fabric || p.Fabric === fabric) && (!kind || p.State === kind));
  const probs = sortRows(probsAll.filter((p) => (!swF || p.Switch === swF) && matchText(text, p.Switch, p.Port, p.Attached, p.Host, p.WWPN, p.Cause, p.Array && arrayLabel(p.Array))), sort, {
    port: (p) => `${p.Switch} ${p.Port}`, to: (p) => p.Attached, crc: (p) => p.CRC ?? NaN, wait: (p) => p.TxWaitPct ?? NaN, busy: (p) => p.Util ?? NaN, cause: (p) => p.Cause,
  });
  const pth = (id: string, label: string, first: "" | "-" = "", cls?: string, title?: string) => <SortTh id={id} first={first} className={cls} title={title} sort={sort} onSort={(v) => set({ sort: v, page: 0 })}>{label}</SortTh>;
  const per = 12;
  const pages = Math.max(1, Math.ceil(probs.length / per));
  const pg = Math.min(page, pages - 1);
  const count = (st: string) => h.ProblemCounts ? (h.ProblemCounts[st] ?? 0) : (h.Problems ?? []).filter((p) => p.State === st).length;
  const parts = [
    count("flap") && `${count("flap")} flapping`,
    count("down") && `${count("down")} down`,
    count("errors") && `${count("errors")} with errors`,
    count("drain") && `${count("drain")} slow drain`,
    count("busy") && `${count("busy")} busy`,
    count("nozone") && `${count("nozone")} not zoned`,
  ].filter(Boolean) as string[];
  const a = sides.find((x) => x.Fabric === "A")?.Switches ?? [];
  const b = sides.find((x) => x.Fabric === "B")?.Switches ?? [];
  const pairs = Array.from({ length: Math.max(a.length, b.length) }, (_, i) => [a[i], b[i]].filter(Boolean) as string[]);
  const pairNow = pairs[pair] ?? [];
  const sym = h.Symmetry;
  const zoneDiff = Math.abs((sym.Zones.A ?? 0) - (sym.Zones.B ?? 0));
  const byDomain = new Map<string, typeof fis>();
  for (const f of [...fis].sort((x, y) => x.Domain.localeCompare(y.Domain, undefined, { numeric: true }))) byDomain.set(f.Domain, [...(byDomain.get(f.Domain) ?? []), f]);
  // Domains with an uplink down first; the rest scroll inside the card, so it ends level with Switches.
  const weak = (list: typeof fis) => list.some((f) => f.UplinksUp < f.Uplinks);
  const domains = [...byDomain].sort(([, x], [, y]) => Number(weak(y)) - Number(weak(x)));
  const weakN = domains.filter(([, l]) => weak(l)).length;
  const short = (s: string) => s.replace(/^.*-(\w+-\d+)$/, "$1");
  const mapLook = Object.keys(h.Maps).reduce((n, x) => n + lookOf(countsOf(h, x)), 0);
  // The Zones column only helps when some switch's zones could not be read.
  const zonesCol = sw.some((s) => !s.ZonesRead) && sw.some((s) => s.ZonesRead);
  const mds = sw.length > 0;
  // Everything the Fabric hub knows is wrong, per fabric, so the headline and the fabric cards never say "normal" while
  // a switch fails its health checks or optics are weak (each part links to its page).
  type Part = { n: number; text: string; one?: string; to: string; crit?: boolean };
  // A site's card counts only its own switches (sws); the header counts everything.
  const fabParts = (f: string, side?: { Site?: string; Switches: string[] }): Part[] => {
    const sws = side && sides.some((y) => y.Fabric === f && y !== side) ? new Set(side.Switches) : null;
    const onSw = (n?: string) => !sws || (n != null && sws.has(n));
    const inF = (x: { Fabric: string; Switch?: string; Name?: string; A?: string; B?: string }) => (!f || x.Fabric === f) && (x.A != null ? onSw(x.A) || onSw(x.B) : onSw(x.Switch ?? x.Name));
    const fq = f ? `?fabric=${f}` : "";
    const hs = (sq.data?.Switches ?? []).filter(inF);
    const hwBad = (mq.data?.Switches ?? []).filter((x) => inF(x) && x.FanBad + x.PowerBad + x.TempHot > 0).length;
    const isl = (mq.data?.Links ?? []).filter((l) => inF(l) && l.Level !== "ok");
    // Every site of the fabric (not the first one's), or the card's own site.
    const portN = side ? (side as { Problems?: number }).Problems ?? 0 : f ? sides.filter((x) => x.Fabric === f).reduce((t, x) => t + x.Problems, 0) : (h.ProblemsTotal ?? (h.Problems ?? []).length);
    return [
      { n: hs.filter((x) => x.State === "fail").length, text: "switches failing health", one: "switch failing health", to: `/switch-health?state=fail${f ? `&fabric=${f}` : ""}`, crit: true },
      { n: hwBad, text: "switches with hardware faults", one: "switch with a hardware fault", to: "/switch-inventory?show=faults", crit: true },
      { n: isl.length, text: "ISLs to look at", one: "ISL to look at", to: "/fabric-map?show=problems", crit: isl.some((l) => l.Level !== "warn") },
      // A port down, flapping, with errors or in slow drain is an outage in the making: the fabric is not healthy.
      { n: portN, text: "problem ports", one: "problem port", to: `/fabric${f ? `?fabric=${f}` : ""}#h-pp`, crit: (h.Problems ?? []).some((p) => inF(p) && ["down", "flap", "errors", "drain"].includes(p.State)) },
      { n: (oq.data?.Ports ?? []).filter((o) => inF(o) && o.State !== "ok").length, text: "optics to look at", one: "optic to look at", to: `/optics${fq}` },
      { n: (cq.data?.Ports ?? []).filter(inF).length, text: "congestion ports", one: "congestion port", to: `/congestion${fq}`, crit: (cq.data?.Ports ?? []).some((p) => inF(p) && p.Cause === "slow-drain") },
      { n: hs.filter((x) => x.State === "warn").length, text: "switch health warnings", one: "switch health warning", to: `/switch-health?state=warn${f ? `&fabric=${f}` : ""}` },
    ].filter((x) => x.n > 0);
  };
  const allParts = mds ? fabParts("") : [];
  // Fabric setup findings: the same count and link as the Fabric menu badge (counts.go fabric_setup).
  const setup = counts.data?.Counts?.fabric_setup;
  // Configured but not read yet is not "not configured".
  const mdsNote = has(pr, ["MDS"]) ? "No MDS switch read yet." : "No MDS switch configured.";
  const ucsNote = has(pr, ["UCS"]) ? "No fabric interconnect read yet." : "No UCS domain configured.";
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Fabrics and zones<small title={parts.length ? `ports: ${parts.join(" · ")}` : "CRC and TxWait over the last hour, load over the last 15 minutes"}>{!mds ? mdsNote.slice(0, -1).replace(/^No/, "no") : `${num(sw.length)} switch${sw.length === 1 ? "" : "es"}${allParts.length || (setup?.Known && setup.N > 0) ? "" : ", ports and optics all normal"}`}</small></h1><Purpose /></div>
        {/* On the title row, so it does not take a row of its own under the chips. */}
        {count("drain") + count("busy") > 0 && <div className="fz-acts"><Link className="btn sm" to="/congestion">See congestion</Link></div>}
        {/* Calm header (Dec 12, Gilad "doesn't look good"): a clean title, then one row of small status chips. */}
        {mds && (allParts.length > 0 || (setup?.Known && setup.N > 0)) && (
          <ul className="fz-sum" aria-label="What to look at">
            {allParts.map((x) => <li key={x.text}><Link to={x.to}><span className={`fz-sdot ${x.crit ? "crit" : "warn"}`} aria-hidden="true" /><b>{num(x.n)}</b> {x.n === 1 ? x.one ?? x.text : x.text}</Link></li>)}
            {setup?.Known && setup.N > 0 && <li><Link to={setup.Link ?? "/checks"} title={[setup.What, ...(setup.Parts ?? []).map((x) => x.Label)].join("\n")}><span className="fz-sdot crit" aria-hidden="true" />{setup.Label}</Link></li>}
          </ul>
        )}
      </div>
      <StaleNote types={["mds"]} />
      {!h.Metrics && <div className="note">No metrics store: port load and errors are unknown. Logins and zones still show.</div>}

      {/* No MDS switch (UCS only): no ports, logins or zones to show, so no zeros that read as healthy. */}
      {mds && <>
      <div className="fz-cards">
        {sides.map((x) => (
          <section key={`${x.Fabric}/${x.Site ?? ""}`} className={`fz-card ${x.Fabric === "B" ? "fb" : "fa"}`} aria-label={`Fabric ${x.Fabric}`}>
            <div>
              <h2 title={x.Switches.length > 1 ? `${short(x.Switches[0])} to ${short(x.Switches[x.Switches.length - 1])}` : undefined}>Fabric {x.Fabric}{x.Site ? ` (${x.Site})` : ""}<small>{x.Switches.length} switch{x.Switches.length === 1 ? "" : "es"}</small></h2>
              {(() => {
                const ps = fabParts(x.Fabric, x);
                const n = ps.reduce((t, p) => t + p.n, 0);
                // One answer per fabric. The parts below mix switches, ISLs and ports (a busy port is also a
                // congestion port), so their sum is no count of anything: say healthy or not, the parts say why.
                const crit = ps.some((p) => p.crit);
                return <button type="button" className={`tag fz-state ${n ? (crit ? "crit" : "warn") : "ok"}`} onClick={() => set({ fabric: x.Fabric, kind: "", page: 0 })} title={n ? `${ps.map((p) => `${p.n} ${p.text}`).join(", ")}. Click to list this fabric's problem ports.` : undefined}>{!n ? "Healthy" : crit ? "Not healthy" : "Needs a look"}</button>;
              })()}
            </div>
            {fabParts(x.Fabric, x).length > 0 && <ul className="fz-plist">{fabParts(x.Fabric, x).map((pt) => <li key={pt.text}><Link to={pt.to}><span className={`fz-sdot ${pt.crit ? "crit" : "warn"}`} aria-hidden="true" /><b>{num(pt.n)}</b> {pt.n === 1 ? pt.one ?? pt.text : pt.text}</Link></li>)}</ul>}
            <div className="fz-swrow"><small title="Each switch, with how many of its ports to look at">Switches</small><SwitchChips names={x.Switches} look={(n) => lookOf(countsOf(h, n))} tone={(n) => swTone(countsOf(h, n), perSwitch.health.get(n)?.State)} /></div>
            <div className="fz-facts fz-facts-line">
              <span><small>Ports used</small> <b>{num(x.PortsUsed)} / {num(x.Ports)}</b></span>
              <span><small>Logins</small> <b>{num(x.Logins)}</b></span>
              <span><small>Zones</small> <b><Link to={`/zones?fabric=${enc(x.Site && !x.Site.includes(" ") ? `${x.Site}/${x.Fabric}` : x.Fabric)}`} title={`Every active zone in fabric ${x.Fabric}${x.Site ? ` at ${x.Site}` : ""}`}>{num(x.Zones)}</Link></b></span>
            </div>
          </section>
        ))}
        <section className="fz-card" aria-labelledby="h-sym">
          <div><h2 id="h-sym">A/B symmetry</h2></div>
          <ul className="fz-symrows">
            <li title="ESXi hosts with HBAs logged in on one fabric only"><span>One-fabric hosts</span><b>{sym.HostsOneFabric ? <Link className="crit" to="/checks?open=host_one_fabric">{num(sym.HostsOneFabric)}</Link> : "0"}</b></li>
            <li title="Host HBAs logged in to no polled switch"><span>HBAs offline</span><b>{sym.HBAsNotLoggedIn ? <Link className="crit" to="/checks?open=hba_not_logged_in">{num(sym.HBAsNotLoggedIn)}</Link> : "0"}</b></li>
            <li title={`Active zones per fabric; they differ by ${num(zoneDiff)}`}><span>Zones A/B</span><b className={zoneDiff ? "warn" : undefined}>{num(sym.Zones.A ?? 0)} / {num(sym.Zones.B ?? 0)}</b></li>
          </ul>
        </section>
      </div>

      <FabricPairTotals site={site} />

      <section className="pn" aria-labelledby="h-pp">
        <div className="ph">
          <h2 id="h-pp">Problem ports</h2>
          <ListFilters f={{ q: text, array: "", vc: "", sw: swF, fabric, kind }} clear={["sw", "fabric", "kind"]} set={(kv) => set({ ...kv, page: 0 })} placeholder="Port, host or WWPN">
            <Chips label="Fabric" value={fabric} onChange={(v) => set({ fabric: v, page: 0 })} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
            <Select size="sm" label="Problem type" prefix="Type" value={kind} onChange={(v) => set({ kind: v, page: 0 })} options={problemTypes.map(([k, l]) => ({ value: k, label: k ? l : "Any", count: k ? count(k) : undefined }))} />
            <Select size="sm" label="Switch" prefix="Switch" value={swF} onChange={(v) => set({ sw: v, page: 0 })} options={facetOpts(h.Problems ?? [], probFilters, "sw", (p) => p.Switch, { all: "All", selected: swF })} />
          </ListFilters>
        </div>
        <div className="scroll">
          <table>
            <thead><tr>{pth("port", "Switch port")}{pth("to", "Connected to")}{pth("crc", "CRC, 1 h", "-", "n", "CRC errors in the last hour (the Optics tab counts the last 24 h)")}{pth("wait", "Waiting, 15 min", "-", "n", "TxWait: share of the last 15 minutes the port had frames to send and no credits")}{pth("busy", "Busy, 15 min", "-", "n", "Link use, share of line rate, last 15 minutes")}{pth("cause", "Likely cause")}</tr></thead>
            <tbody className="fadein" key={`${fabric}|${kind}|${pg}|${text}|${swF}|${sort}`}>
              {probs.slice(pg * per, pg * per + per).map((p) => (
                <tr key={p.Switch + p.Port} className={p.State === "down" || p.State === "errors" ? "hot" : undefined}>
                  <td className="mono" style={{ whiteSpace: "nowrap" }}><Link to={`/fabric/${enc(p.Switch)}?port=${enc(p.Port)}`}>{p.Switch} {p.Port}</Link> <span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></td>
                  <td>{p.Host ? <Link to={refLink("host", p.Host)}>{p.Attached}</Link>
                    : p.Array ? <span title={p.WWPN}><ArrayLink name={p.Array} /> <ArrayPortLink array={p.Array} port={p.ArrayPort} />{p.Attached.endsWith("(last seen)") && <span className="note"> (last seen)</span>}</span>
                    : <span className={!p.Attached ? "muted" : undefined} title={p.WWPN || undefined}>{attachedText(p) || "nothing logged in"}</span>}</td>
                  <td className={`n ${(p.CRC ?? 0) > 100 ? "crit" : (p.CRC ?? 0) > 0 ? "warn" : ""}`}>{p.CRC == null ? "–" : num(Math.round(p.CRC))}</td>
                  <td className={`n ${(p.TxWaitPct ?? 0) >= 1 ? "warn" : ""}`}>{txWaitText(p.TxWaitPct)}</td>
                  <td className={`n ${(p.Util ?? 0) >= 0.9 ? "crit" : (p.Util ?? 0) >= 0.7 ? "warn" : ""}`}>{pct(p.Util)}</td>
                  <td>{p.Cause}</td>
                </tr>
              ))}
              {!probs.length && <tr><td colSpan={6} className="note">{fabric || kind || text || swF ? "No port matches these filters." : "No problem ports."}</td></tr>}
            </tbody>
          </table>
        </div>
        <div className="fz-pager">
          <span>{h.Truncated ? `Worst ${num(probs.length)} of ${num(h.ProblemsTotal ?? probs.length)} problem ports, ${num(portsIn)} ports in all` : `${num(probs.length)} of ${num(portsIn)} ports`}</span>
          {pages > 1 && (
            <span>
              <button type="button" className="btn xs" disabled={pg === 0} onClick={() => set({ page: pg - 1 })}>Previous</button>
              {pg + 1} / {pages}
              <button type="button" className="btn xs" disabled={pg >= pages - 1} onClick={() => set({ page: pg + 1 })}>Next</button>
            </span>
          )}
        </div>
      </section>

      {pairs.length > 0 && (
        <details className="fz-fold fz-mapfold">
          <summary><span className="fz-chev" />Port maps{mapLook > 0 && <span className="note">{num(mapLook)} to look at</span>}</summary>
          <div className="fz-bar">
            <Select size="sm" label="Switch pair" value={String(pair)} onChange={(v) => set({ pair: Number(v) })}
              options={pairs.map((p, i) => {
                const n = p.reduce((s, x) => s + lookOf(countsOf(h, x)), 0);
                return { value: String(i), label: p.join(" + "), hint: n ? `${n} to look at` : undefined };
              })} />
            <MapLegend n={addCounts(pairNow.map((x) => countsOf(h, x)))} />
          </div>
          <div className="pb fz-pmaps fadein" key={pair}>
            {pairNow.map((x) => <PortMap key={x} name={x} cells={h.Maps[x] ?? []} fabric={x === a[pair] ? "A" : "B"} pick={(p) => nav(`/fabric/${enc(x)}?port=${enc(p)}`)} />)}
          </div>
        </details>
      )}

      <section className="pn" aria-labelledby="h-hyg">
        <div className="ph"><h2 id="h-hyg">Zoning problems</h2><Link className="note" to="/checks">All setup checks</Link></div>
        <ul className="fz-rows">
          {Object.keys(hygieneText).map((k) => {
            const zf = zoneFlagOf[k];
            const zn = zf && zq.data ? zq.data.Summary.Flags[zf] ?? 0 : undefined;
            const n = zn ?? h.Hygiene[k] ?? 0;
            return (
            <li key={k}>
              <span>{hygieneText[k]}</span>
              <b className={n > 0 ? "warn" : undefined}>{num(n)}</b>
              {zn !== undefined ? (zn > 0 ? <Link className="more" to={`/zones?flag=${zf}`}>List</Link> : <span />)
                : n > 0
                ? <button type="button" className="more" aria-expanded={open === k} onClick={() => setOpen(open === k ? "" : k)}>List<span className="fz-chev" /></button>
                : <span />}
              {open === k && (
                <div className="fz-ex fadein">
                  {(h.Examples ?? []).filter((x) => x.Kind === k).map((x) => <span key={x.Object}><b>{x.Object}</b> {x.Detail}</span>)}
                </div>
              )}
            </li>
            );
          })}
        </ul>
      </section>

      </>}
      <div className="cols">
        <section className="pn">
          <div className="ph">
            <h2>Switches<span className="count">{num(sw.length)}</span></h2>
            {sw.length > 0 && <span className="fz-acts"><span className="note">Impact:</span><Link className="btn xs" to={`/impact?kind=fabric&value=${enc(fabricValue("A"))}`}>Fabric A</Link><Link className="btn xs" to={`/impact?kind=fabric&value=${enc(fabricValue("B"))}`}>Fabric B</Link></span>}
          </div>
          {sw.length === 0 ? <div className="pb muted">{mdsNote}</div> : (
            <div className="scroll">{/* phones: the table scrolls, not the page */}
            <table className="fz-swt">
              <thead><tr><th>Switch</th><th className="n">Ports up</th><th className="n">ESXi HBAs</th><th className="n" title="Ports flapping, down, with errors, slow drain, busy (congestion culprits) or not zoned">To look at</th>
                <th className="n" title="Optics failing, weak or dropping">Optics</th><th className="n" title="Congestion culprit, spreading and victim ports, last 15 minutes">Congestion</th><th className="c" title="Switch health checks">Health</th>{zonesCol && <th>Zones</th>}<th /></tr></thead>
              <tbody>
                {sw.map((s) => (
                  <tr key={s.Name}>
                    <td className="fz-swname"><Link to={`/fabric/${enc(s.Name)}`} title={s.Name} style={s.Stale ? { display: "inline-block", maxWidth: 170, overflow: "hidden", textOverflow: "ellipsis", verticalAlign: "bottom" } : undefined}>{s.Name}</Link>{s.Stale && <span className="tag warn" title={`not answering: ports, logins and zones as read ${when(s.Collected)}`} style={{ marginLeft: 6 }}>stale</span>}</td>
                    <td className="n">{num(s.PortsUp)} / {num(s.Ports)}</td>
                    <td className="n">{loginsUnread(s) ? <span className="muted" title={loginsUnreadWhy(s)}>{s.FlogiState ? `not read: ${s.FlogiState}` : "not read"}</span> : num(s.HostHBAs)}</td>
                    <td className="n">{(() => {
                      const n = (h.Maps[s.Name] ?? []).filter((c) => c.State !== "ok" && c.State !== "unused").length;
                      return n ? <Link className="warn" to={`/fabric/${enc(s.Name)}?ports=look`}>{num(n)}</Link> : <span className="muted">0</span>;
                    })()}</td>
                    <SwitchCount n={perSwitch.optics.get(s.Name)} ready={!!oq.data} to={`/fabric/${enc(s.Name)}?tab=optics`} />
                    <SwitchCount n={perSwitch.cong.get(s.Name)} ready={!!cq.data} to={`/fabric/${enc(s.Name)}?tab=congestion`} />
                    <td className="c">{(() => {
                      const x = perSwitch.health.get(s.Name);
                      if (!x || x.State === "unknown") return <span className="muted">–</span>;
                      if (x.State === "pass") return <Link className="muted" to={`/fabric/${enc(s.Name)}?tab=health`}>pass</Link>;
                      return <Link className={`tag ${checkTag[x.State][0]}`} to={`/fabric/${enc(s.Name)}?tab=health`}>{checkTag[x.State][1]}</Link>;
                    })()}</td>
                    {zonesCol && <td title={`inventory from ${when(s.Collected)}`}>{s.ZonesRead ? "read" : <span className="muted">not read</span>}</td>}
                    <td className="n fz-act"><Link to={`/impact?kind=switch&value=${enc(s.Name)}`}>Impact</Link></td>
                  </tr>
                ))}
              </tbody>
            </table></div>
          )}
        </section>
        <section className="pn">
          <div className="ph"><h2>Fabric interconnects<span className="count">{num(byDomain.size)} domains, all listed</span></h2>{fis.length > 0 && <span className={weakN ? "warn" : "note"}>{weakN ? `${num(weakN)} with uplinks down` : "all uplinks up"}</span>}</div>
          {fis.length === 0 ? <div className="pb muted">{ucsNote}</div> : (
            <div className="scroll fz-fis" tabIndex={0} aria-label="Fabric interconnects table">
              <table>
                <thead><tr><th>Domain</th><th className="n">vHBAs</th><th>FI-A uplinks</th><th>FI-B uplinks</th></tr></thead>
                <tbody>
                  {domains.map(([dom, list]) => (
                    <tr key={dom}>
                      <td><Link to={`/fabric/fi/${enc(dom)}`} title={`UCS domain ${dom}: both fabric interconnects, their uplinks and servers`}>{dom}</Link></td>
                      <td className="n">{num(list.reduce((s2, f) => s2 + f.VHBAs, 0))}</td>
                      {["A", "B"].map((side) => {
                        const f = list.find((x) => x.Side === side);
                        const pcs = f?.PortChannels ?? [];
                        const extra = [pcs.length ? `PC ${pcs.join(", ")}` : "", f?.SpeedGbps ? `${num(f.SpeedGbps)}G` : ""].filter(Boolean).join(" · ");
                        return <td key={side}>{f ? <><Link className={f.UplinksUp < f.Uplinks ? "warn" : undefined} to={fiLink(f.Domain, f.Side)} title={`Open FI-${f.Side}: uplinks, port-channels, faults, servers`}>{num(f.UplinksUp)} / {num(f.Uplinks)}</Link>{extra && <span className="note" title="SAN port-channels; speed of the uplinks that are up"> {extra}</span>} <Link className="note fz-act" to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}>Impact</Link></> : "–"}</td>;
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      </div>
    </div>
  );
}

/** A switch's dot: red for a port down, with errors or flapping or a failed health check; amber for anything else to look at. */
function swTone(n: Record<string, number>, health?: string): "crit" | "warn" | "" {
  if (n.down || n.errors || n.flap || health === "fail") return "crit";
  return lookOf(n) || health === "warn" ? "warn" : "";
}

/** The switch picker on the fabric page: one chip per switch of a fabric, health dot and "to look at" count; a click opens it. */
function SwitchChips({ names, look, tone }: { names: string[]; look: (n: string) => number; tone: (n: string) => "crit" | "warn" | "" }) {
  // "mds-a01" reads as "a01" in the chip; the full name is its label and tooltip.
  const short = (s: string) => s.replace(/^mds-?[ab]?-?/i, "") || s;
  return (
    <nav className="fz-swchips" aria-label="Switches">
      {names.map((n) => {
        const k = look(n), t = tone(n);
        return (
          <Link key={n} to={`/fabric/${enc(n)}`} className="fz-swchip" title={`${n}: ${k ? `${num(k)} ports to look at` : "all ports normal"}`} aria-label={`${n}${k ? `, ${k} to look at` : ""}`}>
            <span className={`fz-dot ${t || "ok"}`} aria-hidden="true" /><span className="fz-swn">{short(n)}</span>{k > 0 && <em className={t}>{num(k)}</em>}
          </Link>
        );
      })}
    </nav>
  );
}

/** A per-switch count in the fabric's Switches table: a link to that switch's tab when there is something. */
function SwitchCount({ n, ready, to }: { n?: number; ready: boolean; to: string }) {
  return <td className="n">{!ready ? <span className="muted">–</span> : n ? <Link className="warn" to={to}>{num(n)}</Link> : <span className="muted">0</span>}</td>;
}

// PortTable is virtualised: a switch has up to ~500 ports with up to 8 logins each, over 5,000 DOM nodes drawn at once.
function PortTable({ sw, ports, health, logs, unread }: { unread?: boolean; sw: string; ports: SwitchPort[]; health: Map<string, string>; logs: Map<string, string> }) {
  const box = useRef<HTMLDivElement>(null);
  const v = useVirtualizer({ count: ports.length, getScrollElement: () => box.current, estimateSize: () => 36, overscan: 10 });
  const items = v.getVirtualItems();
  const padTop = items[0]?.start ?? 0;
  const padBottom = items.length ? v.getTotalSize() - items[items.length - 1].end : 0;
  return (
    <div ref={box} className="scroll" style={{ maxHeight: 640 }} tabIndex={0} aria-label="Ports table">
      <table className="fixed fz-ports" style={{ minWidth: 900 }}>
        <colgroup><col style={{ width: "8%" }} /><col style={{ width: "17%" }} /><col style={{ width: "9%" }} /><col style={{ width: "6%" }} /><col /><col style={{ width: "8%" }} /></colgroup>
        <thead><tr><th>Port</th><th>State</th><th>Speed</th><th className="n">VSAN</th><th>Logged in</th><th /></tr></thead>
        <tbody>
          {padTop > 0 && <tr style={{ height: padTop }} aria-hidden="true" />}
          {items.map((vi) => {
            const p = ports[vi.index];
            const logins = p.Logins ?? [];
            const st = health.get(p.Port);
            // The switch metric says down now while the hourly inventory still says up: show what is true now.
            const state = st === "down" ? "down" : p.State;
            const up = ["up", "trunking"].includes(state.toLowerCase());
            return (
              <tr key={p.Port} data-index={vi.index} ref={v.measureElement} className={st === "errors" || st === "down" || st === "log" ? "hot" : undefined}>
                <td className="mono">{p.Port}</td>
                <td style={{ whiteSpace: "nowrap" }}>
                  {up ? state : <span className="muted">{state || "unknown"}</span>}
                  {st && st !== "ok" && st !== "unused" && <span className={`tag ${st === "errors" || st === "down" || st === "flap" || st === "log" ? "crit" : "warn"}`} style={{ marginLeft: 6 }} title={logs.get(p.Port)}>{stateLabel[st] ?? st}</span>}
                </td>
                <td style={{ whiteSpace: "nowrap" }}>{p.Speed}</td>
                <td className="n">{p.VSAN || ""}</td>
                <td>
                  {logins.length === 0 ? <span className="muted" title={unread ? "Logins on this switch were not read" : undefined}>{unread ? "not read" : "none"}</span> : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
                      {logins.slice(0, 8).map((l) => (
                        <span key={l.WWPN}>
                          {l.Host || l.Array ? <LoginName l={l} /> : <span className="muted">{l.FI ? `UCS FI ${l.FI} uplink` : l.ViaFI ? `UCS vHBA via ${l.ViaFI}` : "not an ESXi HBA"}</span>}{" "}
                          <span className="mono note">{l.WWPN}</span>
                          {l.Zones === 0 && !l.FI && (l.ZonesUnread
                            ? <span className="tag" style={{ marginLeft: 6 }} title="The active zoneset of this fabric was not read (see Sources), so SANset cannot tell its zones">zones not read</span>
                            : <span className="tag warn" style={{ marginLeft: 6 }}>no zone</span>)}
                        </span>
                      ))}
                      {logins.length > 8 && <span className="muted">and {logins.length - 8} more</span>}
                    </div>
                  )}
                </td>
                {/* Host or array side: impact follows the zones from either end. */}
                <td className="n fz-act">{logins.length > 0 && <Link to={`/impact?kind=port&value=${enc(`${sw}/${p.Port}`)}`}>Impact</Link>}</td>
              </tr>
            );
          })}
          {padBottom > 0 && <tr style={{ height: padBottom }} aria-hidden="true" />}
          {ports.length === 0 && <tr><td colSpan={6} className="note">No port matches.</td></tr>}
        </tbody>
      </table>
    </div>
  );
}

type FlowSwitch = { Name: string; Available: boolean; Flows: number; Note: string };
export type FlowsBrief = { Switches: FlowSwitch[] | null; Off: number; Total: number; Rows: FlowRow[] | null; Window: string };

// The switch page's tabs, in order; ?tab= holds the one open (none: Ports).
// Config (the daily running-config diffs) and the change history are one tab: the history repeated the same diffs.
const switchTabs: [string, string][] = [["ports", "Ports"], ["connected", "Connected"], ["isls", "ISLs"], ["optics", "Optics"], ["congestion", "Congestion"], ["flows", "SAN flows"], ["health", "Health"], ["hardware", "Hardware"], ["log", "Log"], ["changes", "Changes"]];
const checkTag: Record<string, [string, string]> = { fail: ["crit", "Fail"], warn: ["warn", "Warn"], pass: ["ok", "Pass"], unknown: ["info", "Not read"] };
const checkRank: Record<string, number> = { fail: 0, warn: 1, unknown: 2, pass: 3 };
const isUp = (st: string) => ["up", "trunking"].includes(st.toLowerCase());
const bad = (st?: string) => !!st && st !== "ok" && st !== "unused";

/** Tabs keyboard (WAI-ARIA): arrow keys, Home and End pick a tab. */
function tabKeys(keys: string[], cur: string, go: (k: string) => void) {
  return (e: KeyboardEvent) => {
    const i = keys.indexOf(cur), n = keys.length;
    const j = e.key === "ArrowRight" ? (i + 1) % n : e.key === "ArrowLeft" ? (i - 1 + n) % n : e.key === "Home" ? 0 : e.key === "End" ? n - 1 : -1;
    if (j < 0 || j === i) return;
    e.preventDefault();
    go(keys[j]);
    requestAnimationFrame(() => document.getElementById(`sw-tab-${keys[j]}`)?.focus());
  };
}

/** One header KPI; with go it is a button that opens its tab. */
function Kpi({ v, label, tone = "", go, on, title }: { v: ReactNode; label: string; tone?: string; go?: () => void; on?: boolean; title?: string }) {
  const body = <><b>{v}</b><div><span>{label}</span></div></>;
  return go
    ? <button type="button" className={`kpi ${tone}`} aria-pressed={on} onClick={go} title={title}>{body}</button>
    : <div className={`kpi ${tone}`} title={title}>{body}</div>;
}

/** Who is on a port: the ESXi host, the array port, or the bare WWPN. */
function LoginName({ l }: { l: PortLogin }) {
  if (l.Host) return <Link to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`} title={l.WWPN}>{l.Host}</Link>;
  if (l.Array) return <><ArrayLink name={l.Array} title={l.WWPN} />{l.ArrayPort ? <> <ArrayPortLink array={l.Array} port={l.ArrayPort} /></> : null}</>;
  return <span className="mono" title="Not an ESXi HBA or array port SANset knows">{l.WWPN}</span>;
}

// PortCard: one selected port at a glance (map click or ?port=), above the tabs.
function PortCard({ sw, port, p, st, optic, cong, log, close }: { sw: string; port: string; p?: SwitchPort; st?: string; optic?: OpticPort; cong?: CongestedPort | null; log?: string; close: () => void }) {
  const logins = p?.Logins ?? [];
  return (
    <section className={`pn fz-port${st === "errors" || st === "down" || st === "flap" || st === "log" ? " hot" : ""}`} aria-label={`Port ${port}`}>
      <div className="ph">
        <h2 className="mono">{port}</h2>
        {bad(st) && <span className={`tag ${st === "errors" || st === "down" || st === "flap" || st === "log" ? "crit" : "warn"}`}>{stateLabel[st!] ?? st}</span>}
        {log && <span className="note">{log}</span>}
        <span className="fz-acts">
          {logins.length > 0 && <Link className="btn xs" to={`/impact?kind=port&value=${enc(`${sw}/${port}`)}`}>Impact</Link>}
          <button type="button" className="btn xs" onClick={close} aria-label="Close port">Close</button>
        </span>
      </div>
      {!p ? <div className="pb note">{sw} has no port {port}.</div> : (
        <div className="pb fz-facts">
          <div><small>State</small><b>{isUp(p.State) ? p.State : <span className="muted">{p.State || "unknown"}</span>}</b></div>
          <div><small>Speed</small><b>{p.Speed || "–"}</b></div>
          <div><small>VSAN</small><b>{p.VSAN || "–"}</b></div>
          <div><small>Mode</small><b>{p.Mode || "–"}</b></div>
          <div title={optic?.Text || undefined}><small>Optic Rx / Tx</small><b className={optic && optic.State !== "ok" ? (optic.State === "dropping" ? "warn" : "crit") : undefined}>
            {optic ? `${dbm(optic.RxDBm)} / ${dbm(optic.TxDBm)} dBm` : "–"}</b>{optic && optic.RxNormal > 0 && optic.RxDrop >= 0.5 && <span className="note"> −{optic.RxDrop.toFixed(1)} dB vs 7 days</span>}</div>
          <div title={cong?.Text}><small>Congestion, 15 min</small><b className={cong ? (cong.Role === "victim" ? "warn" : "crit") : undefined}>
            {cong === undefined ? "–" : cong ? [causeText[cong.Cause] ?? cong.Cause, cong.Util ? `${(Math.min(cong.Util, 1) * 100).toFixed(0)}% busy` : "", cong.TxWaitPct ? `TxWait ${waitPct(cong.TxWaitPct)}` : "",
              cong.RxWaitPct ? `RxWait ${waitPct(cong.RxWaitPct)}` : "", cong.CreditLoss ? `${num(Math.round(cong.CreditLoss))} credit loss` : ""].filter(Boolean).join(" · ") : "none"}</b></div>
          <div className="fz-who"><small>Logged in</small><b>{logins.length === 0 ? <span className="muted">nobody</span> : logins.slice(0, 6).map((l, i) => <span key={l.WWPN}>{i > 0 && ", "}<LoginName l={l} /></span>)}{logins.length > 6 && <span className="muted"> and {logins.length - 6} more</span>}</b></div>
        </div>
      )}
      {p && (cong || st === "errors" || st === "flap" || st === "down") && <div className="pb"><CauseHelp cause={cong ? (cong.CreditLoss ? "credit-loss" : cong.Cause) : st!} /></div>}
      {p && <div className="pb"><PortLoad sw={sw} port={port} /></div>}
      {p && <div className="pb pt-card"><PortTraffic sw={sw} port={port} /></div>}
      <div className="lc-bar"><LiveCheck kind="switch_port" params={{ Switch: sw, Interface: port }} /></div>
    </section>
  );
}

// SwitchFlows: the switch's SAN Analytics flows, slow ones first; the full table is on the SAN flows page.
function SwitchFlows({ name, fsw, ready }: { name: string; fsw?: FlowSwitch; ready: boolean }) {
  const q = useQuery({
    queryKey: ["flowswitch", name, "rows"],
    queryFn: ({ signal }) => api<FlowsBrief>(`/api/flows${qs({ switch: name, show: "all", limit: 25 })}`, signal),
    enabled: !!fsw?.Available,
    staleTime: 60_000,
  });
  if (!ready) return <Loading what="SAN flows" />;
  if (!fsw?.Available) return <div className="pb"><p className="note" style={{ margin: 0 }}>SAN Analytics is off on this switch{fsw?.Note ? `: ${fsw.Note}` : "."}</p></div>;
  if (q.isPending) return <Loading what="SAN flows" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const rows = q.data.Rows ?? [];
  return (
    <>
      <div className="scroll">
        <table className="fz-flows">
          <thead><tr><th>Host</th><th>Array port</th><th className="n" title="Exchange completion time: total time the switch sees">Total (ECT)</th><th className="n" title="Data access latency: time spent in the array">Array (DAL)</th><th>Time lost in</th></tr></thead>
          <tbody>
            {rows.map((f) => {
              const [vt, tone] = verdictText[f.Verdict] ?? [f.Verdict, "info"];
              return (
                <tr key={`${f.Initiator.FCID}|${f.Target.FCID}|${f.Port}`}>
                  <td><Initiator f={f} /></td>
                  <td><Target e={f.Target} /></td>
                  <td className="n"><b>{ms(f.ECTMs)}</b><div className="note">{f.ECTMs != null && f.NormalMs ? `${ratio(f.ECTMs / f.NormalMs)} normal` : `normal ${ms(f.NormalMs)}`}</div></td>
                  <td className="n">{ms(f.DALMs)}<div className="note">{num(Math.round(f.IOPS))} IOPS</div></td>
                  <td><span className={`tag ${tone}`}>{vt}</span></td>
                </tr>
              );
            })}
            {rows.length === 0 && <tr><td colSpan={5} className="note">SAN Analytics reports no flows on this switch yet.</td></tr>}
          </tbody>
        </table>
      </div>
      <div className="fz-pager">
        <span>{q.data.Total ? `${num(rows.length)} of ${num(q.data.Total)} flows, slow first, last ${q.data.Window}` : ""}</span>
        <Link className="btn xs" to={`/flows${qs({ switch: name, show: "all" })}`}>Open in SAN flows</Link>
      </div>
    </>
  );
}

// Syslog kinds that mark a port to look at (a port-monitor trip, a link failure, credit loss, a port down).
const logPortKinds: Record<string, string> = { pmon: "port-monitor trip", "link-failure": "link failure", "credit-loss": "credit loss", "port-down": "port down" };
const logRows = 50;

/** Where a health deduction is on this page: its tab, else its own page. */
function reasonHref(name: string, link: string, rule: string): string {
  const tab = /optic/i.test(rule + link) ? "optics" : /congest|drain/i.test(rule + link) ? "congestion" : /switch-health|core|cpu|mem|boot|cfs|module|credit/i.test(rule + link) ? "health"
    : /isl|channel/i.test(rule) ? "isls" : /port|flap|crc/i.test(rule) ? "ports" : "";
  return tab ? `/fabric/${enc(name)}?tab=${tab}` : link || `/fabric/${enc(name)}?tab=health`;
}

/** Config diffs, then every other change on this switch (config rows left out: the diffs above show them). */
function SwitchChanges({ name, cfg, pick }: { name: string; cfg: string; pick: (day: string) => void }) {
  const q = usePathChanges(`switch:${name}`);
  const rows = (q.data?.Rows ?? []).filter((r) => r.Kind !== "config");
  return <>
    <SwitchConfig name={name} day={cfg} pick={pick} />
    <section className="pn" aria-labelledby="h-chg">
      <div className="ph"><h2 id="h-chg">Other changes<span className="count">{q.data ? num(rows.length) : ""}</span></h2><span className="note">logins, ports, zoning on this switch, last 30 days · <Link to={`/history${qs({ related: `switch:${name}`, since: "30d" })}`}>What changed</Link></span></div>
      {q.isPending ? <LoadingRows what="changes" rows={3} /> : q.isError ? <ErrLine onRetry={() => q.refetch()}>Change history not available.</ErrLine>
        : rows.length === 0 ? <p className="note fz-foot">No other change in 30 days.</p> : <div className="scroll"><ChangeList rows={rows.slice(0, 12)} compact /></div>}
    </section>
  </>;
}

// SwitchPage: everything about one MDS switch. Header (picker, health reasons, KPIs), then tabs: ports
// (map and table), what is connected, ISLs, optics, congestion, SAN flows, health checks, log and changes.
// A selected port gets a card above the tabs.
export function SwitchPage() {
  const { name = "" } = useParams();
  const nav = useNavigate();
  const { hash } = useLocation();
  const q = useQuery({ queryKey: ["switch", name], queryFn: ({ signal }) => api<SwitchDetail>(`/api/fabric/${enc(name)}`, signal) });
  // Same query as the fabric page, so going from there to here costs nothing.
  const hq = useQuery(healthQ);
  const fab = useQuery(fabricQ());
  // ISL far ends (show topology), shared with the Fabric map page.
  const mq = useQuery({ queryKey: ["fabric-map"], queryFn: ({ signal }) => api<FabricMapResp>("/api/fabric/map", signal), staleTime: 60_000, retry: false });
  const fq = useQuery({
    queryKey: ["flowswitch", name],
    queryFn: ({ signal }) => api<FlowsBrief>(`/api/flows${qs({ switch: name, limit: 1 })}`, signal),
    staleTime: 300_000,
    retry: false,
  });
  // One fetch each for the KPIs and the tabs; the API filters its cached answer to this switch.
  const oq = useQuery({ queryKey: ["optics", "switch", name], queryFn: ({ signal }) => api<OpticsResp>(`/api/fabric/optics${qs({ switch: name, all: 1 })}`, signal), refetchInterval: 300_000, retry: false });
  const cq = useQuery({ queryKey: ["congestion", "switch", name], queryFn: ({ signal }) => api<CongestionResp>(`/api/fabric/congestion${qs({ switch: name })}`, signal), refetchInterval: 60_000, retry: false });
  const sq = useQuery({ queryKey: ["switch-health", name], queryFn: ({ signal }) => api<SwitchHealthResp>(`/api/fabric/switch-health${qs({ switch: name })}`, signal), refetchInterval: 300_000, retry: false });
  // All switches' health for the picker's dots (the fabric page's query).
  const allSh = useQuery({ queryKey: ["switch-health"], queryFn: ({ signal }) => api<SwitchHealthResp>("/api/fabric/switch-health", signal), refetchInterval: 300_000, retry: false });
  // The switch's syslog: the Log tab shows it (same query), Health and "ports to look at" use it.
  const logUrl = eventsQuery({ switch: name, limit: String(logRows) });
  const lq = useQuery({ queryKey: ["events", logUrl], queryFn: ({ signal }) => api<EventsResp>(logUrl, signal), refetchInterval: 300_000, retry: false });
  // Same query as the header badge: the top reasons for the score.
  const hs = useQuery({ queryKey: ["healthscore", "switch", name], queryFn: ({ signal }) => api<HealthScore>(healthPath("switch", name), signal), refetchInterval: 120_000, retry: false });
  // Same query as the notes panel: "Add note" shows only when team notes are on.
  const notes = useQuery({ queryKey: ["mem-notes", `switch:${name}`], queryFn: ({ signal }) => api<unknown>(`/api/memory/notes${qs({ object: `switch:${name}` })}`, signal), retry: false, staleTime: 30_000 });
  const [adding, setAdding] = useState(false);
  const [{ ports: which, port, tab, cfg, cq: connQ, grp }, setRaw] = useUrlState({ ports: "", port: "", tab: "ports", cfg: "", cq: "", grp: "" });
  // A day (?cfg=) belongs to the Changes tab: leaving the tab drops it, or switchTab would keep Changes open.
  const set = (kv: Parameters<typeof setRaw>[0]) => setRaw(kv.tab !== undefined && kv.tab !== "changes" && kv.tab !== "config" ? { ...kv, cfg: "" } : kv);
  // An old "#config" link: put the tab in the URL, so the tabs work from here (a hash alone never changes).
  useEffect(() => {
    if (hash === "#config") nav({ search: qs({ tab: "changes", cfg, port }), hash: "" }, { replace: true });
  }, [hash]); // eslint-disable-line react-hooks/exhaustive-deps
  const [allOptics, setAllOptics] = useState(false);
  const cells = hq.data?.Maps[name] ?? [];
  // Ports syslog flags (port-monitor trips, link failures, credit loss) in the last 24 h, with what it logged.
  const logs = useMemo(() => {
    const m = new Map<string, string>();
    for (const r of lq.data?.Ports ?? []) {
      if (!r.Port || (r.Switch && r.Switch !== name)) continue;
      const what = Object.entries(r.Counts).filter(([k, n]) => n > 0 && logPortKinds[k]).map(([k, n]) => `${num(n)} ${logPortKinds[k]}${n > 1 && !k.endsWith("loss") ? "s" : ""}`);
      if (what.length) m.set(r.Port, `Syslog, last ${lq.data!.Since}: ${what.join(", ")}`);
    }
    return m;
  }, [lq.data, name]);
  // The port map's state, and "log" for a port only syslog flags: it counts as a port to look at.
  const health = useMemo(() => {
    const m = new Map(cells.map((c) => [c.Port, c.State]));
    for (const p of logs.keys()) if (!bad(m.get(p))) m.set(p, "log");
    return m;
  }, [cells, logs]);
  // Problems first (the API's order), then the fine ones in port order (fc1/2 before fc1/10).
  const optics = useMemo(() => {
    const ps = oq.data?.Ports ?? [];
    const ok = ps.filter((p) => p.State === "ok").sort((a, b) => a.Port.localeCompare(b.Port, undefined, { numeric: true }));
    return [...ps.filter((p) => p.State !== "ok"), ...ok];
  }, [oq.data]);
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const ports = d.PortList ?? [];
  const cur = switchTab(tab, cfg, hash, switchTabs.map(([k]) => k));
  const go = (k: string) => set({ tab: k });
  // A switch has hundreds of ports and most have no login: list those with logins, the rest on request.
  const used = ports.filter((p) => (p.Logins ?? []).length > 0);
  const all = which === "all" || used.length === 0;
  const look = which === "look";
  const shown = port ? ports.filter((p) => p.Port === port)
    : look ? ports.filter((p) => bad(health.get(p.Port)))
    : all ? ports : used;
  const rank = (p: SwitchPort) => { const st = health.get(p.Port); return st === "down" || st === "errors" || st === "log" ? 0 : bad(st) ? 1 : 2; };
  const sorted = port ? shown : [...shown].sort((x, y) => rank(x) - rank(y));
  const fsw = fq.data?.Switches?.find((s) => s.Name === name);
  const mapN = hq.data ? countsOf(hq.data, name) : {};
  const logOnly = [...logs.keys()].filter((p) => !bad(cells.find((c) => c.Port === p)?.State)).length;
  const toLook = lookOf(mapN) + logOnly;

  const opticN = oq.data ? oq.data.Bad + oq.data.Weak + oq.data.Dropping : 0;
  const cong = cq.data?.Ports ?? [];
  const spreading = cong.filter((p) => p.Role === "spreading");
  const sh = sq.data?.Switches?.[0];
  // The switch's own checks, with what syslog saw: credit loss in the log turns a passing 7-day
  // credit-loss check into a warning, and port-monitor trips get their own row, so Health and Log agree.
  const logCredit = lq.data?.Totals["credit-loss"] ?? 0;
  const logPmon = lq.data?.Totals.pmon ?? 0;
  const portsOf = (kind: string) => (lq.data?.Ports ?? []).filter((r) => r.Port && r.Counts[kind]).map((r) => r.Port);
  const checks: (HealthCheck & { log?: boolean })[] = [...(sh?.Checks ?? []).map((c) => c.name === "creditloss" && c.state === "pass" && logCredit > 0
    ? { ...c, state: "warn" as const, log: true, reason: `Syslog logged ${num(logCredit)} credit-loss event${logCredit === 1 ? "" : "s"} in the last ${lq.data!.Since}${portsOf("credit-loss").length ? ` (${portsOf("credit-loss").join(", ")})` : ""}; the switch's 7-day counter shows none yet.` }
    : c)];
  if (sh?.Checks?.length && logPmon > 0) {
    checks.push({ name: "pmon-log", title: "Port monitor (syslog)", state: "warn", log: true, reason: `${num(logPmon)} port-monitor event${logPmon === 1 ? "" : "s"} in the last ${lq.data!.Since}${portsOf("pmon").length ? ` on ${portsOf("pmon").join(", ")}` : ""}: a port tripped a threshold or was error-disabled.` });
  }
  checks.sort((a, b) => (checkRank[a.state] ?? 9) - (checkRank[b.state] ?? 9));
  const healthN = checks.filter((c) => c.state === "fail" || c.state === "warn").length;
  const failN = checks.filter((c) => c.state === "fail").length;
  const shState = failN ? "fail" : healthN ? "warn" : sh?.State ?? "";
  // ISLs by one rule (islkind.ts): F/TF port-channels to UCS FIs are NPV uplinks, not ISLs; a down ISL is listed, not counted live.
  const isISL = islTester(ports, d.PortChannels ?? []);
  const isISLLink = islLinkTester(ports, d.PortChannels ?? []);
  const islPCList = (d.PortChannels ?? []).filter((pc) => pcIsISL(pc, ports, isISLLink));
  const isls = ports.filter(isISLLink);
  // A switch with no ISL (Gilad's MDS link only to FIs, hosts and arrays) shows no ISLs tab, unless a link opened it.
  const swTabs = isls.length || islPCList.length || cur === "isls" ? switchTabs : switchTabs.filter(([k]) => k !== "isls");
  const islN = isls.filter((p) => !isUp(p.State) || bad(health.get(p.Port))).length + spreading.length;
  const slowFlows = fsw?.Available ? fq.data?.Off ?? 0 : 0;
  // ISL peers from show topology (fabric map); before they are read, the far end is known only when the fabric has one other switch.
  const peers = fabricPeers(fab.data?.Switches ?? [], d);
  const farMap = new Map<string, { sw: string; port: string }>();
  for (const l of mq.data?.Links ?? []) {
    if (l.A === d.Name) farMap.set(l.APort, { sw: l.B, port: l.BPort });
    if (l.B === d.Name) farMap.set(l.BPort, { sw: l.A, port: l.APort });
  }
  const far = farMap.size ? "" : peers.length === 1 ? peers[0].Name : "";
  const connBad = ports.filter((p) => !isISL(p) && (p.Logins ?? []).length > 0 && ["errors", "down", "flap", "log"].includes(health.get(p.Port) ?? "")).length;
  const hwSw = mq.data?.Switches.find((x) => x.Name === d.Name);
  const islBad = (mq.data?.Links ?? []).filter((l) => (l.A === d.Name || l.B === d.Name) && l.Level !== "ok").length;
  const counts: Record<string, number> = { ports: lookOf(mapN), connected: connBad, isls: Math.max(islN, islBad), optics: opticN, congestion: cong.length, flows: slowFlows, health: healthN, hardware: hwSw ? hwSw.FanBad + hwSw.PowerBad + hwSw.TempHot : 0, log: lq.data?.RecentN ?? 0 };
  const portHref = (sw: string, p: string) => `/fabric/${enc(sw)}${qs({ tab: cur === "ports" ? "" : cur, port: p })}`;
  const selPort = port ? ports.find((p) => p.Port === port) : undefined;
  // The picker: every switch, fabric A first, each with its "to look at" count.
  const swList: Switch[] = fab.data?.Switches ?? [];
  const swHealth = new Map((allSh.data?.Switches ?? []).map((x) => [x.Switch, x.State]));
  const reasons = [...(hs.data?.Deductions ?? [])].sort((a, b) => b.Points - a.Points).slice(0, 3);
  return (
    <div className="fz">
      <div className="fz-head sw-head">
        <Link className="fz-back" to="/fabric">‹ Fabrics</Link>
        <h1>{d.Name}</h1><FabricTag f={d.Fabric} /><HealthBadge kind="switch" name={d.Name} />
        <span className="note">inventory {when(d.Collected)}</span>
        <div className="fz-acts">
          {swList.length > 1 && (
            <Select size="sm" label="Open another switch" prefix="Switch" value={d.Name} search
              onChange={(v) => nav(`/fabric/${enc(v)}${qs({ tab: cur === "ports" ? "" : cur })}`)}
              options={[...swList].sort((x, y) => x.Fabric.localeCompare(y.Fabric) || x.Name.localeCompare(y.Name, undefined, { numeric: true })).map((s) => {
                const n = hq.data ? lookOf(countsOf(hq.data, s.Name)) : 0;
                const st = swHealth.get(s.Name);
                return { value: s.Name, label: s.Name, hint: [s.Site ? `${s.Site} · Fabric ${s.Fabric}` : `Fabric ${s.Fabric}`, n ? `${num(n)} to look at` : "", st === "fail" ? "health fail" : st === "warn" ? "health warn" : ""].filter(Boolean).join(" · ") };
              })} />
          )}
          {notes.isSuccess && !adding && <button type="button" className="btn sm" onClick={() => setAdding(true)}>Add note</button>}
          <Link className="btn sm" to={`/impact?kind=switch&value=${enc(d.Name)}`}>Impact if down</Link>
        </div>
        {reasons.length > 0 && (
          <p className="sw-why">
            <span className="note">Health {hs.data!.Score}:</span>
            {reasons.map((r, i) => <span key={r.Rule + i}>{i > 0 && <span className="note"> · </span>}<Link className={r.Severity === "crit" ? "crit" : r.Severity === "warn" ? "warn" : undefined} to={reasonHref(d.Name, r.Link, r.Rule)} title={r.Detail}>{r.Title}</Link></span>)}
          </p>
        )}
      </div>
      <StaleNote types={["mds"]} switches={[d.Name]} />
      <div className="st-kpis sw-kpis">
        <Kpi v={`${num(d.PortsUp)} / ${num(d.Ports)}`} label="ports up" />
        <Kpi v={loginsUnread(d) ? "–" : num(d.Logins)} label={loginsUnread(d) ? (d.FlogiState ? `logins not read: ${d.FlogiState}` : "logins not read") : "logins"} on={cur === "connected"} go={() => go("connected")} title={loginsUnread(d) ? loginsUnreadWhy(d) : "What is connected to this switch"} />
        <Kpi v={loginsUnread(d) ? "–" : num(d.HostHBAs)} label="ESXi HBAs" title={loginsUnread(d) ? loginsUnreadWhy(d) : undefined} on={cur === "connected" && grp === "host"} go={() => set({ tab: "connected", grp: "host" })} />
        <Kpi v={hq.data ? num(lookOf(mapN)) : "–"} label={logOnly ? `ports to look at, +${num(logOnly)} by syslog` : "ports to look at"} tone={toLook ? (mapN.down || mapN.errors || mapN.flap || logOnly ? "crit" : "warn") : ""} on={cur === "ports" && look}
          go={toLook ? () => set({ tab: "ports", ports: look && cur === "ports" ? "" : "look", port: "" }) : undefined}
          title={toLook ? `List only these ports${logOnly ? ` (${num(logOnly)} flagged by syslog)` : ""}` : undefined} />
        <Kpi v={oq.data?.Total ? num(opticN) : "–"} label="optics to look at" tone={oq.data?.Bad ? "crit" : opticN ? "warn" : ""} on={cur === "optics"} go={() => go("optics")}
          title={oq.isError ? "Optic readings not available" : oq.data && !oq.data.Total ? "No optic readings yet (not 0 problems: not measured)" : `${num(oq.data?.Total ?? 0)} optics read`} />
        <Kpi v={cq.data ? num(cong.length) : "–"} label="congestion ports" tone={cq.data?.Culprits ? "crit" : cong.length ? "warn" : ""} on={cur === "congestion"} go={() => go("congestion")} title="Culprit, spreading and victim ports, last 15 minutes" />
        <Kpi v={!sh || !sh.Checks?.length ? "–" : failN ? `${num(failN)} fail` : healthN ? `${num(healthN)} warn` : "pass"} label={failN && healthN > failN ? `health, +${num(healthN - failN)} warn` : "switch health"} tone={shState === "fail" ? "crit" : shState === "warn" ? "warn" : ""}
          on={cur === "health"} go={() => go("health")} title={sh && !sh.Checks?.length ? "Not read yet" : undefined} />
        <Kpi v={!fq.data ? "–" : fsw?.Available ? num(fsw.Flows) : "off"} label={fsw?.Available ? (slowFlows ? `SAN flows seen, ${num(slowFlows)} slow` : "SAN flows seen") : "SAN Analytics"} tone={slowFlows ? "warn" : ""}
          on={cur === "flows"} go={() => go("flows")} title={fsw && !fsw.Available ? fsw.Note : slowFlows ? `${num(slowFlows)} slow` : "Flows seen by SAN Analytics"} />
      </div>

      <ObjectNotes object={`switch:${d.Name}`} label="this switch" adding={adding} setAdding={setAdding} />

      {port && <PortCard sw={d.Name} port={port} p={selPort} st={health.get(port)} optic={optics.find((o) => o.Port === port)}
        cong={cq.data ? cong.find((c) => c.Port === port) ?? null : undefined} log={logs.get(port)} close={() => set({ port: "" })} />}

      <FabricTotals kind="mds-switch" params={{ name: d.Name }} title="Switch traffic" />

      <section className="pn fz-sw" aria-label="About this switch">
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label="About this switch" onKeyDown={tabKeys(swTabs.map(([k]) => k), cur, go)}>
            {swTabs.map(([k, label]) => (
              <button key={k} id={`sw-tab-${k}`} role="tab" type="button" aria-selected={cur === k} aria-controls="sw-panel" tabIndex={cur === k ? 0 : -1} onClick={() => go(k)}>
                {label}{counts[k] ? <small className={k === "log" ? "note" : "warn"}>{num(counts[k])}</small> : null}
              </button>
            ))}
          </div>
        </div>
        <div id="sw-panel" role="tabpanel" aria-labelledby={`sw-tab-${cur}`} className="fadein" key={cur}>
          {cur === "ports" && <>
            {cells.length > 0 && (
              <div className="pb fz-swmap">
                <div className="fz-sub"><h3>Port map</h3><MapLegend n={mapN} log={logOnly} /></div>
                <PortMap name={name} cells={cells.map((c) => (health.get(c.Port) === "log" ? { ...c, State: "log" } : c))} fabric={d.Fabric} title={false} sel={port} pick={(p) => set({ port: p === port ? "" : p })} />
              </div>
            )}
            <div className="fz-sub pad">
              <h3>Ports</h3>
              <span className="note" style={{ display: "inline-flex", gap: 10, alignItems: "center" }}>
                {port || look ? (
                  <>{port ? `Port ${port}` : `${num(shown.length)} ports to look at`} <button type="button" className="btn xs" onClick={() => set({ port: "", ports: "" })}>Show all</button></>
                ) : (
                  <>
                    {loginsUnread(d) ? <span title={loginsUnreadWhy(d)}>{d.FlogiState ? `logins not read on this switch: ${d.FlogiState}` : "logins not read on this switch"}</span> : <>{num(used.length)} of {num(ports.length)} with a login{ports.length > d.Ports ? <span title="The ports-up tile counts physical ports only"> (incl. {num(ports.length - d.Ports)} port-channel{ports.length - d.Ports === 1 ? "" : "s"})</span> : null}</>}
                    {used.length > 0 && used.length < ports.length && (
                      <button type="button" className="btn xs" aria-pressed={all} onClick={() => set({ ports: all ? "" : "all" })}>{all ? "Only with a login" : `All ${num(ports.length)}`}</button>
                    )}
                  </>
                )}
              </span>
            </div>
            <PortTable sw={d.Name} ports={sorted} health={health} logs={logs} unread={loginsUnread(d)} />
            {toLook > 0 && <div className="pb sw-tnotes"><TeamNotes q={notesQuery([d.Name, ...Object.entries(mapN).filter(([st, k]) => k > 0 && problemWords[st]).map(([st]) => problemWords[st])])} /></div>}
          </>}

          {cur === "connected" && <SwitchConnected sw={d.Name} fabric={d.Fabric} ports={ports} pcs={d.PortChannels ?? []} isISL={isISLLink}
            state={(p) => health.get(p)} label={stateLabel} logPorts={logs} far={far} peers={peers.length}
            farOf={farMap.size ? (p) => farMap.get(p) : undefined}
            q={connQ} grp={grp} set={(kv) => set(kv)} portHref={(p) => portHref(d.Name, p)} />}

          {cur === "isls" && <>
            <IslTable sw={d.Name} list={islPCList} known={d.PortChannelsKnown ?? false} isls={isls} state={(p) => health.get(p)} label={stateLabel} far={far} farOf={farMap.size ? (p) => farMap.get(p) : undefined} href={(p) => portHref(d.Name, p)} />
            {isls.length > 0 && farMap.size > 0 && <p className="note fz-foot">Far ends from show topology. <Link to="/fabric-map">Fabric map</Link></p>}
            {isls.length > 0 && !far && !farMap.size && peers.length > 1 && <p className="note fz-foot">SANset reads no ISL peers, so the far switch is one of the {num(peers.length)} other fabric {d.Fabric} switches: {peers.map((x, i) => <Fragment key={x.Name}>{i > 0 && ", "}<Link to={`/fabric/${enc(x.Name)}?tab=isls`}>{x.Name}</Link></Fragment>)}.</p>}
            <div className="fz-sub pad"><h3>Congestion spreading<span className="count">{spreading.length ? num(spreading.length) : ""}</span></h3><span className="note">ISLs carrying congestion back to the senders, last 15 min{far ? <> · far end <Link to={`/fabric/${enc(far)}?tab=congestion`}>{far}</Link></> : ""}</span></div>
            {cq.isError ? <ErrLine onRetry={() => cq.refetch()}>Congestion counters not available.</ErrLine>
              : spreading.length ? <CongestionTable rows={spreading} d={cq.data!} href={portHref} noSwitch />
              : cq.data ? <p className="note fz-foot">None: no ISL of this switch waits for credits.</p> : <LoadingRows what="congestion" rows={2} />}
          </>}

          {cur === "optics" && (
            oq.isPending ? <LoadingRows what="optics" /> : oq.isError ? <ErrLine onRetry={() => oq.refetch()}>Optic readings not available: {(oq.error as Error).message}</ErrLine> : <>
              <div className="fz-sub pad">
                <h3>Optics<span className="count">{num(oq.data.Total)}</span></h3>
                <span className="note">{opticN ? `${[oq.data.Bad && `${num(oq.data.Bad)} failing`, oq.data.Weak && `${num(oq.data.Weak)} weak`, oq.data.Dropping && `${num(oq.data.Dropping)} dropping`].filter(Boolean).join(" · ")}, problems first, read hourly` : oq.data.Total ? "all fine, read hourly" : "Read hourly"}; CRC counts the last 24 h · <Link to="/optics">How to read it</Link></span>
              </div>
              {oq.data.Total === 0 ? <p className="note fz-foot">No optic readings for this switch yet. They arrive within an hour; if they do not, <Link to={`/sources?open=mds#src-${d.Name}`}>its source row</Link> says why (some releases refuse the optics command).</p> : <>
                <OpticsTable rows={allOptics ? optics : optics.slice(0, Math.max(50, opticN))} href={portHref} noSwitch why />
                {optics.length > Math.max(50, opticN) && (
                  <div className="fz-pager">
                    <span>{num(allOptics ? optics.length : Math.max(50, opticN))} of {num(optics.length)}</span>
                    <button type="button" className="btn xs" aria-expanded={allOptics} onClick={() => setAllOptics(!allOptics)}>{allOptics ? "Fewer" : `Show all ${num(optics.length)}`}</button>
                  </div>
                )}
              </>}
            </>
          )}

          {cur === "congestion" && (
            cq.isPending ? <LoadingRows what="congestion" /> : cq.isError ? <ErrLine onRetry={() => cq.refetch()}>Congestion counters not available: {(cq.error as Error).message}</ErrLine>
              : !cong.length ? (cq.data.NoTxWait ?? []).includes(d.Name)
                ? <p className="note fz-foot">Slow drain is not measured on this switch: its NX-OS release reports no TxWait (no JSON for show interface counters detailed). No port runs over {(cq.data.UtilBad * 100).toFixed(0)}% busy, last 15 min. <Link to="/congestion">Whole fabric</Link></p>
                : <p className="note fz-foot">No congestion on this switch: no port waits for credits or runs over {(cq.data.UtilBad * 100).toFixed(0)}% busy, last 15 min. <Link to="/congestion">Whole fabric</Link></p>
              : congestionRoles.map(({ role, title, note }) => {
                const rows = cong.filter((p) => p.Role === role);
                if (!rows.length) return null;
                return (
                  <div key={role}>
                    <div className="fz-sub pad"><h3>{title}<span className="count">{num(rows.length)}</span></h3><span className="note">{note}</span></div>
                    <CongestionTable rows={rows} d={cq.data} href={portHref} noSwitch />
                  </div>
                );
              })
          )}

          {cur === "flows" && <SwitchFlows name={name} fsw={fsw} ready={!fq.isPending} />}

          {cur === "hardware" && <SwitchHardware name={d.Name} />}

          {cur === "health" && (
            sq.isPending ? <LoadingRows what="switch health" /> : sq.isError ? <ErrLine onRetry={() => sq.refetch()}>Switch health not available: {(sq.error as Error).message}</ErrLine>
              : !checks.length ? <p className="note fz-foot">Not read yet. The checks run every few hours. <Link to="/switch-health">All switches</Link></p> : (
                <table className="fixed cg-tbl sh-find sw-checks">
                  <thead><tr><th>Check</th><th>State</th><th>Why</th></tr></thead>
                  <tbody>
                    {checks.map((c) => (
                      <tr key={c.name} className={c.state === "fail" ? "hot" : undefined}>
                        <td>{c.title}</td>
                        <td>{c.state === "pass" ? <span className="muted"><span className="sh-pass" /> Pass</span> : <span className={`tag ${checkTag[c.state]?.[0] ?? "info"}`}>{checkTag[c.state]?.[1] ?? c.state}</span>}</td>
                        <td className="sh-why">{c.reason || <span className="muted">–</span>}{c.log && <> <button type="button" className="linkish" onClick={() => go("log")}>See log</button></>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )
          )}

          {cur === "log" && <LogEvents params={{ switch: d.Name }} rows={logRows} title="This switch's log" what="this switch" />}
          {cur === "changes" && <SwitchChanges name={d.Name} cfg={cfg} pick={(day) => set({ cfg: day })} />}
        </div>
      </section>
    </div>
  );
}
