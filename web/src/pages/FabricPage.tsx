import { fabricValue } from "../site";
import { fabricQ } from "../queries";
import { useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import "./fabric.css";
import { useVirtualizer } from "@tanstack/react-virtual";
import { Link, useNavigate, useParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, arrayLabel, enc, fiLink, fmtDateTime, num, qs, ratio, refLink, type CongestedPort, type CongestionResp, type Issue, type OpticPort, type OpticsResp, type PortLogin, type SwitchDetail, type SwitchHealthResp, type SwitchPort } from "../api";
import { SwitchConfig } from "./SwitchConfig";
import { LogEvents } from "../components/LogEvents";
import { PortChannels } from "../components/PortChannels";
import { ObjectNotes } from "../components/Memory";
import { useUrlState } from "../components/urlState";
import { ListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select, optsFrom } from "../components/Select";
import { SortTh, sortRows } from "../components/SortTh";
import { matchText } from "../components/listFilter";
import { Failed, Loading } from "../components/Status";
import { HealthBadge } from "../components/HealthBadge";
import { PathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { has, usePresent } from "../components/present";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { LiveCheck } from "../components/LiveCheck";
import { OpticsTable, dbm } from "./OpticsPage";
import { CongestionTable, causeText, congestionRoles, waitPct } from "./CongestionPage";
import { Initiator, Target, ms, verdictText, type FlowRow } from "./FlowsPage";

function when(iso: string): string {
  const d = new Date(iso);
  return isNaN(d.getTime()) || d.getFullYear() < 2000 ? "unknown" : fmtDateTime(d);
}

function FabricTag({ f }: { f: string }) {
  return <span className={`tag ${f === "B" ? "lane-b" : "lane-a"}`}>Fabric {f || "?"}</span>;
}

type PortCell = { Port: string; State: string };
type ProblemPort = { Switch: string; Fabric: string; Port: string; State: string; WWPN: string; Host: string; Attached: string; CRC: number | null; Util: number | null; TxWaitPct: number | null; Cause: string };
type FabricSide = { Fabric: string; Switches: string[]; Ports: number; PortsUsed: number; Logins: number; Zones: number; Problems: number };
export type FabricHealth = {
  Sides: FabricSide[] | null; Symmetry: { HostsOneFabric: number; HBAsNotLoggedIn: number; Zones: Record<string, number> };
  Maps: Record<string, PortCell[]>; MapCounts?: Record<string, Record<string, number>>; Problems: ProblemPort[] | null; Hygiene: Record<string, number>; Examples: Issue[] | null; Metrics: boolean; Errors: string[] | null; PortsSeen: number;
  // Problems holds only the worst ports (default 200) of the fabric and kind asked for;
  // ProblemsTotal counts them all, ProblemCounts counts every problem port per state.
  ProblemsTotal?: number; ProblemCounts?: Record<string, number> | null; Truncated?: boolean;
};

const stateLabel: Record<string, string> = { ok: "Healthy", busy: "Busy link", flap: "Flapping", drain: "Slow drain", errors: "Errors", down: "Link down", nozone: "Not zoned", unused: "Not used" };
const problemTypes: [string, string][] = [["", "Any problem"], ["flap", "Flapping"], ["errors", "Errors (CRC)"], ["drain", "Slow drain"], ["busy", "Busy"], ["down", "Link down"], ["nozone", "Not zoned"]];
const hygieneText: Record<string, string> = {
  zone_member_offline: "Zones with a member that logs in nowhere",
  hba_not_zoned: "Host HBAs logged in but in no zone",
  hba_not_logged_in: "Host HBAs logged in to no polled switch",
  zone_member_unresolved: "Zone members without a pWWN",
};
// "unknown device 20:03:00:a0:98:6e:00:42" reads as "NetApp port …00:42" (NetApp's OUI), full WWPN on hover.
function attachedText(p: ProblemPort): string {
  if (!p.Attached.startsWith("unknown device") || !p.WWPN) return p.Attached;
  const t = p.WWPN.split(":").slice(-2).join(":");
  return p.WWPN.toLowerCase().includes(":00:a0:98:") ? `NetApp port …${t}` : `Unknown device …${t}`;
}
const pct = (v: number | null, d = 0) => (v == null ? "–" : `${(v * 100).toFixed(d)}%`);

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

function MapLegend({ n }: { n: Record<string, number> }) {
  return (
    <div className="fz-legend" aria-label="Port colours">
      {mapStates.map((st) => <span key={st}><span className={`pc ${st}`} />{stateLabel[st]}{st !== "ok" && n[st] ? <em>{n[st]}</em> : null}</span>)}
    </div>
  );
}

// FabricList is the fabric page: both fabrics side by side, port maps, problem ports and zoning hygiene.
export function FabricList() {
  const q = useQuery(fabricQ());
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
  if (q.isPending || hq.isPending) return <Loading what="the fabric" />;
  if (q.isError) return <Failed error={q.error} />;
  if (hq.isError) return <Failed error={hq.error} />;
  const sw = q.data.Switches ?? [];
  const fis = q.data.FIs ?? [];
  const h = hq.data;
  const sides = h.Sides ?? [];
  const probsAll = (h.Problems ?? []).filter((p) => (!fabric || p.Fabric === fabric) && (!kind || p.State === kind));
  const probs = sortRows(probsAll.filter((p) => (!swF || p.Switch === swF) && matchText(text, p.Switch, p.Port, p.Attached, p.Host, p.WWPN, p.Cause)), sort, {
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
  // Configured but not read yet is not "not configured".
  const mdsNote = has(pr, ["MDS"]) ? "No MDS switch read yet." : "No MDS switch configured.";
  const ucsNote = has(pr, ["UCS"]) ? "No fabric interconnect read yet." : "No UCS domain configured.";
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Fabrics and zones<small title="CRC and TxWait over the last hour, load over the last 15 minutes">{!mds ? mdsNote.slice(0, -1).replace(/^No/, "no") : parts.length ? `ports: ${parts.join(" · ")}` : "every port normal"}</small></h1><Purpose /></div>
        {count("drain") + count("busy") > 0 && <div className="fz-acts"><Link className="btn sm" to="/congestion">See congestion</Link></div>}
      </div>
      <StaleNote types={["mds"]} />
      {!h.Metrics && <div className="note">No metrics store: port load and errors are unknown. Logins and zones still show.</div>}

      {/* No MDS switch (UCS only): no ports, logins or zones to show, so no zeros that read as healthy. */}
      {mds && <>
      <div className="fz-cards">
        {sides.map((x) => (
          <section key={x.Fabric} className={`fz-card ${x.Fabric === "B" ? "fb" : "fa"}`} aria-label={`Fabric ${x.Fabric}`}>
            <div>
              <h2 title={x.Switches.length > 1 ? `${short(x.Switches[0])} to ${short(x.Switches[x.Switches.length - 1])}` : undefined}>Fabric {x.Fabric}<small>{x.Switches.length} switch{x.Switches.length === 1 ? "" : "es"}</small></h2>
              <button type="button" className={`more ${x.Problems ? "warn" : ""}`} onClick={() => set({ fabric: x.Fabric, kind: "", page: 0 })}>{x.Problems ? `${num(x.Problems)} to look at` : "all normal"}</button>
            </div>
            <div className="fz-facts">
              <div><small>Ports used</small><b>{num(x.PortsUsed)} / {num(x.Ports)}</b></div>
              <div><small>Logins</small><b>{num(x.Logins)}</b></div>
              <div><small>Zones</small><b>{num(x.Zones)}</b></div>
            </div>
          </section>
        ))}
        <section className="fz-card" aria-labelledby="h-sym">
          <div><h2 id="h-sym">A/B symmetry</h2></div>
          <div className="fz-facts">
            <div title="ESXi hosts with HBAs logged in on one fabric only"><small>One-fabric hosts</small><b>{sym.HostsOneFabric ? <Link className="crit" to="/checks?open=host_one_fabric">{num(sym.HostsOneFabric)}</Link> : "0"}</b></div>
            <div title="Host HBAs logged in to no polled switch"><small>HBAs offline</small><b>{sym.HBAsNotLoggedIn ? <Link className="crit" to="/checks?open=hba_not_logged_in">{num(sym.HBAsNotLoggedIn)}</Link> : "0"}</b></div>
            <div title={`Zones in A minus zones in B: ${num(sym.Zones.A ?? 0)} vs ${num(sym.Zones.B ?? 0)}`}><small>Zone gap</small><b>{num(zoneDiff)}</b></div>
          </div>
        </section>
      </div>

      <section className="pn" aria-labelledby="h-pp">
        <div className="ph">
          <h2 id="h-pp">Problem ports</h2>
          <ListFilters f={{ q: text, array: "", vc: "", sw: swF, fabric, kind }} clear={["sw", "fabric", "kind"]} set={(kv) => set({ ...kv, page: 0 })} placeholder="Port, host or WWPN">
            <Chips label="Fabric" value={fabric} onChange={(v) => set({ fabric: v, page: 0 })} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
            <Select size="sm" label="Problem type" prefix="Type" value={kind} onChange={(v) => set({ kind: v, page: 0 })} options={problemTypes.map(([k, l]) => ({ value: k, label: k ? l : "Any", count: k ? count(k) : undefined }))} />
            <Select size="sm" label="Switch" prefix="Switch" value={swF} onChange={(v) => set({ sw: v, page: 0 })} options={optsFrom(probsAll, (p) => p.Switch, undefined, "All")} />
          </ListFilters>
        </div>
        <div className="scroll">
          <table>
            <thead><tr>{pth("port", "Switch port")}{pth("to", "Connected to")}{pth("crc", "CRC errors", "-", "n", "CRC errors, last hour")}{pth("wait", "Waiting", "-", "n", "TxWait: share of time the port had frames to send and no credits")}{pth("busy", "Busy", "-", "n")}{pth("cause", "Likely cause")}</tr></thead>
            <tbody className="fadein" key={`${fabric}|${kind}|${pg}|${text}|${swF}|${sort}`}>
              {probs.slice(pg * per, pg * per + per).map((p) => (
                <tr key={p.Switch + p.Port} className={p.State === "down" || p.State === "errors" ? "hot" : undefined}>
                  <td className="mono" style={{ whiteSpace: "nowrap" }}><Link to={`/fabric/${enc(p.Switch)}?port=${enc(p.Port)}`}>{p.Switch} {p.Port}</Link> <span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></td>
                  <td>{p.Host ? <Link to={refLink("host", p.Host)}>{p.Attached}</Link> : <span className={!p.Attached ? "muted" : undefined} title={p.WWPN || undefined}>{attachedText(p) || "nothing logged in"}</span>}</td>
                  <td className={`n ${(p.CRC ?? 0) > 100 ? "crit" : (p.CRC ?? 0) > 0 ? "warn" : ""}`}>{p.CRC == null ? "–" : num(Math.round(p.CRC))}</td>
                  <td className={`n ${(p.TxWaitPct ?? 0) >= 1 ? "warn" : ""}`}>{p.TxWaitPct == null ? "–" : `${p.TxWaitPct.toFixed(p.TxWaitPct >= 10 ? 0 : 1)}%`}</td>
                  <td className={`n ${(p.Util ?? 0) >= 0.9 ? "crit" : (p.Util ?? 0) >= 0.7 ? "warn" : ""}`}>{pct(p.Util)}</td>
                  <td>{p.Cause}</td>
                </tr>
              ))}
              {!probs.length && <tr><td colSpan={6} className="note">{fabric || kind || text || swF ? "No port matches these filters." : "No problem ports."}</td></tr>}
            </tbody>
          </table>
        </div>
        <div className="fz-pager">
          <span>{h.Truncated ? `Worst ${num(probs.length)} of ${num(h.ProblemsTotal ?? probs.length)} problem ports, ${num(h.PortsSeen)} ports in all` : `${num(probs.length)} of ${num(h.PortsSeen)} ports`}</span>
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
          {Object.keys(hygieneText).map((k) => (
            <li key={k}>
              <span>{hygieneText[k]}</span>
              <b className={(h.Hygiene[k] ?? 0) > 0 ? "warn" : undefined}>{num(h.Hygiene[k] ?? 0)}</b>
              {(h.Hygiene[k] ?? 0) > 0
                ? <button type="button" className="more" aria-expanded={open === k} onClick={() => setOpen(open === k ? "" : k)}>List<span className="fz-chev" /></button>
                : <span />}
              {open === k && (
                <div className="fz-ex fadein">
                  {(h.Examples ?? []).filter((x) => x.Kind === k).map((x) => <span key={x.Object}><b>{x.Object}</b> {x.Detail}</span>)}
                </div>
              )}
            </li>
          ))}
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
            <table className="fz-swt">
              <thead><tr><th>Switch</th><th className="n">Ports up</th><th className="n">ESXi HBAs</th><th className="n" title="Ports flapping, down, with errors, slow drain, busy (congestion culprits) or not zoned">To look at</th>
                <th className="n" title="Optics failing, weak or dropping">Optics</th><th className="n" title="Congestion culprit, spreading and victim ports, last 15 minutes">Congestion</th><th className="c" title="Switch health checks">Health</th>{zonesCol && <th>Zones</th>}<th /></tr></thead>
              <tbody>
                {sw.map((s) => (
                  <tr key={s.Name}>
                    <td style={{ whiteSpace: "nowrap" }}><Link to={`/fabric/${enc(s.Name)}`}>{s.Name}</Link></td>
                    <td className="n">{num(s.PortsUp)} / {num(s.Ports)}</td>
                    <td className="n">{num(s.HostHBAs)}</td>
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
            </table>
          )}
        </section>
        <section className="pn">
          <div className="ph"><h2>Fabric interconnects<span className="count">{num(byDomain.size)} domains</span></h2>{fis.length > 0 && <span className={weakN ? "warn" : "note"}>{weakN ? `${num(weakN)} with uplinks down` : "all uplinks up"}</span>}</div>
          {fis.length === 0 ? <div className="pb muted">{ucsNote}</div> : (
            <div className="scroll fz-fis" tabIndex={0} aria-label="Fabric interconnects table">
              <table>
                <thead><tr><th>Domain</th><th className="n">vHBAs</th><th>FI-A uplinks</th><th>FI-B uplinks</th></tr></thead>
                <tbody>
                  {domains.map(([dom, list]) => (
                    <tr key={dom}>
                      <td>{dom}</td>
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

/** A per-switch count in the fabric's Switches table: a link to that switch's tab when there is something. */
function SwitchCount({ n, ready, to }: { n?: number; ready: boolean; to: string }) {
  return <td className="n">{!ready ? <span className="muted">–</span> : n ? <Link className="warn" to={to}>{num(n)}</Link> : <span className="muted">0</span>}</td>;
}

// PortTable is virtualised: a switch has up to ~500 ports with up to 8 logins each, over 5,000 DOM nodes drawn at once.
function PortTable({ sw, ports, health }: { sw: string; ports: SwitchPort[]; health: Map<string, string> }) {
  const box = useRef<HTMLDivElement>(null);
  const v = useVirtualizer({ count: ports.length, getScrollElement: () => box.current, estimateSize: () => 36, overscan: 10 });
  const items = v.getVirtualItems();
  const padTop = items[0]?.start ?? 0;
  const padBottom = items.length ? v.getTotalSize() - items[items.length - 1].end : 0;
  return (
    <div ref={box} className="scroll" style={{ maxHeight: 640 }} tabIndex={0} aria-label="Ports table">
      <table className="fixed" style={{ minWidth: 900 }}>
        <colgroup><col style={{ width: "8%" }} /><col style={{ width: "17%" }} /><col style={{ width: "7%" }} /><col style={{ width: "6%" }} /><col /><col style={{ width: "8%" }} /></colgroup>
        <thead><tr><th>Port</th><th>State</th><th>Speed</th><th className="n">VSAN</th><th>Logged in</th><th /></tr></thead>
        <tbody>
          {padTop > 0 && <tr style={{ height: padTop }} aria-hidden="true" />}
          {items.map((vi) => {
            const p = ports[vi.index];
            const logins = p.Logins ?? [];
            const st = health.get(p.Port);
            const up = ["up", "trunking"].includes(p.State.toLowerCase());
            return (
              <tr key={p.Port} data-index={vi.index} ref={v.measureElement} className={st === "errors" || st === "down" ? "hot" : undefined}>
                <td className="mono">{p.Port}</td>
                <td style={{ whiteSpace: "nowrap" }}>
                  {up ? p.State : <span className="muted">{p.State || "unknown"}</span>}
                  {st && st !== "ok" && st !== "unused" && <span className={`tag ${st === "errors" || st === "down" || st === "flap" ? "crit" : "warn"}`} style={{ marginLeft: 6 }}>{stateLabel[st] ?? st}</span>}
                </td>
                <td>{p.Speed}</td>
                <td className="n">{p.VSAN || ""}</td>
                <td>
                  {logins.length === 0 ? <span className="muted">none</span> : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
                      {logins.slice(0, 8).map((l) => (
                        <span key={l.WWPN}>
                          {l.Host ? <Link to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`}>{l.Host}</Link> : l.Array ? <LoginName l={l} /> : <span className="muted">not an ESXi HBA</span>}{" "}
                          <span className="mono note">{l.WWPN}</span>
                          {l.Zones === 0 && <span className="tag warn" style={{ marginLeft: 6 }}>no zone</span>}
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
type FlowsBrief = { Switches: FlowSwitch[] | null; Off: number; Total: number; Rows: FlowRow[] | null; Window: string };

// The switch page's tabs, in order; ?tab= holds the one open (none: Ports).
const switchTabs: [string, string][] = [["ports", "Ports"], ["isls", "ISLs"], ["optics", "Optics"], ["congestion", "Congestion"], ["flows", "SAN flows"], ["health", "Health"], ["log", "Log"], ["config", "Config"], ["changes", "Changes"]];
const checkTag: Record<string, [string, string]> = { fail: ["crit", "Fail"], warn: ["warn", "Warn"], pass: ["ok", "Pass"], unknown: ["info", "Not read"] };
const checkRank: Record<string, number> = { fail: 0, warn: 1, unknown: 2, pass: 3 };
const isISL = (p: SwitchPort) => ["E", "TE"].includes(p.Mode.toUpperCase()) || /^(san-)?port-channel/i.test(p.Port);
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
  if (l.Array) return <Link to={`/luns${qs({ array: l.Array })}`} title={l.WWPN}>{arrayLabel(l.Array)}{l.ArrayPort ? ` ${l.ArrayPort}` : ""}</Link>;
  return <span className="mono" title="Not an ESXi HBA or array port SANset knows">{l.WWPN}</span>;
}

// PortCard: one selected port at a glance (map click or ?port=), above the tabs.
function PortCard({ sw, port, p, st, optic, cong, close }: { sw: string; port: string; p?: SwitchPort; st?: string; optic?: OpticPort; cong?: CongestedPort | null; close: () => void }) {
  const logins = p?.Logins ?? [];
  return (
    <section className={`pn fz-port${st === "errors" || st === "down" || st === "flap" ? " hot" : ""}`} aria-label={`Port ${port}`}>
      <div className="ph">
        <h2 className="mono">{port}</h2>
        {bad(st) && <span className={`tag ${st === "errors" || st === "down" || st === "flap" ? "crit" : "warn"}`}>{stateLabel[st!] ?? st}</span>}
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
            {cong === undefined ? "–" : cong ? [causeText[cong.Cause] ?? cong.Cause, cong.Util ? `${(cong.Util * 100).toFixed(0)}% busy` : "", cong.TxWaitPct ? `TxWait ${waitPct(cong.TxWaitPct)}` : "",
              cong.RxWaitPct ? `RxWait ${waitPct(cong.RxWaitPct)}` : "", cong.CreditLoss ? `${num(Math.round(cong.CreditLoss))} credit loss` : ""].filter(Boolean).join(" · ") : "none"}</b></div>
          <div className="fz-who"><small>Logged in</small><b>{logins.length === 0 ? <span className="muted">nobody</span> : logins.slice(0, 6).map((l, i) => <span key={l.WWPN}>{i > 0 && ", "}<LoginName l={l} /></span>)}{logins.length > 6 && <span className="muted"> and {logins.length - 6} more</span>}</b></div>
        </div>
      )}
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

// SwitchPage: everything about one MDS switch. Header KPIs, then tabs: ports (map and table), ISLs,
// optics, congestion, SAN flows, health checks and changes. A selected port gets a card above the tabs.
export function SwitchPage() {
  const { name = "" } = useParams();
  const q = useQuery({ queryKey: ["switch", name], queryFn: ({ signal }) => api<SwitchDetail>(`/api/fabric/${enc(name)}`, signal) });
  // Same query as the fabric page, so going from there to here costs nothing.
  const hq = useQuery(healthQ);
  const fab = useQuery(fabricQ());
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
  const [{ ports: which, port, tab, cfg }, set] = useUrlState({ ports: "", port: "", tab: "ports", cfg: "" });
  const [allOptics, setAllOptics] = useState(false);
  const cells = hq.data?.Maps[name] ?? [];
  const health = useMemo(() => new Map(cells.map((c) => [c.Port, c.State])), [cells]);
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
  const cur = switchTabs.some(([k]) => k === tab) ? tab : "ports";
  const go = (k: string) => set({ tab: k });
  // A switch has hundreds of ports and most have no login: list those with logins, the rest on request.
  const used = ports.filter((p) => (p.Logins ?? []).length > 0);
  const all = which === "all" || used.length === 0;
  const look = which === "look";
  const shown = port ? ports.filter((p) => p.Port === port)
    : look ? ports.filter((p) => bad(health.get(p.Port)))
    : all ? ports : used;
  const rank = (p: SwitchPort) => { const st = health.get(p.Port); return st === "down" || st === "errors" ? 0 : bad(st) ? 1 : 2; };
  const sorted = port ? shown : [...shown].sort((x, y) => rank(x) - rank(y));
  const fsw = fq.data?.Switches?.find((s) => s.Name === name);
  const mapN = hq.data ? countsOf(hq.data, name) : {};
  const toLook = lookOf(mapN);

  const opticN = oq.data ? oq.data.Bad + oq.data.Weak + oq.data.Dropping : 0;
  const cong = cq.data?.Ports ?? [];
  const spreading = cong.filter((p) => p.Role === "spreading");
  const checks = [...(sq.data?.Switches?.[0]?.Checks ?? [])].sort((a, b) => (checkRank[a.state] ?? 9) - (checkRank[b.state] ?? 9));
  const sh = sq.data?.Switches?.[0];
  const healthN = checks.filter((c) => c.state === "fail" || c.state === "warn").length;
  const isls = ports.filter(isISL);
  const islN = isls.filter((p) => !isUp(p.State) || bad(health.get(p.Port))).length + spreading.length;
  const slowFlows = fsw?.Available ? fq.data?.Off ?? 0 : 0;
  // SANset reads no ISL peers (show topology): the far end is known only when the fabric has one other switch.
  const peers = (fab.data?.Switches ?? []).filter((s) => s.Fabric === d.Fabric && s.Name !== d.Name);
  const far = peers.length === 1 ? peers[0].Name : "";
  const counts: Record<string, number> = { ports: toLook, isls: islN, optics: opticN, congestion: cong.length, flows: slowFlows, health: healthN };
  const portHref = (sw: string, p: string) => `/fabric/${enc(sw)}${qs({ tab: cur === "ports" ? "" : cur, port: p })}`;
  const selPort = port ? ports.find((p) => p.Port === port) : undefined;
  const shState = sh?.State ?? "";
  const failN = checks.filter((c) => c.state === "fail").length;
  return (
    <div className="fz">
      <Link className="fz-back" to="/fabric">‹ Fabrics</Link>
      <div className="fz-head">
        <h1>{d.Name}</h1><FabricTag f={d.Fabric} /><HealthBadge kind="switch" name={d.Name} />
        <span className="note">inventory {when(d.Collected)}</span>
        <div className="fz-acts">
          <Link className="btn sm" to={`/impact?kind=switch&value=${enc(d.Name)}`}>Impact if down</Link>
        </div>
        <Purpose text="One MDS switch: its ports, ISLs, optics, congestion, SAN flows, health checks and changes." />
      </div>
      <StaleNote types={["mds"]} switches={[d.Name]} />
      <div className="st-kpis sw-kpis">
        <Kpi v={`${num(d.PortsUp)} / ${num(d.Ports)}`} label="ports up" />
        <Kpi v={num(d.Logins)} label="logins" />
        <Kpi v={num(d.HostHBAs)} label="ESXi HBAs" />
        <Kpi v={hq.data ? num(toLook) : "–"} label="ports to look at" tone={toLook ? "warn" : ""} on={cur === "ports" && look}
          go={toLook ? () => set({ tab: "ports", ports: look && cur === "ports" ? "" : "look", port: "" }) : undefined} title={toLook ? "List only these ports" : undefined} />
        <Kpi v={oq.data ? num(opticN) : "–"} label="optics to look at" tone={oq.data?.Bad ? "crit" : opticN ? "warn" : ""} on={cur === "optics"} go={() => go("optics")}
          title={oq.isError ? "Optic readings not available" : `${num(oq.data?.Total ?? 0)} optics read`} />
        <Kpi v={cq.data ? num(cong.length) : "–"} label="congestion ports" tone={cq.data?.Culprits ? "crit" : cong.length ? "warn" : ""} on={cur === "congestion"} go={() => go("congestion")} title="Culprit, spreading and victim ports, last 15 minutes" />
        <Kpi v={!sh || !checks.length ? "–" : healthN ? `${num(healthN)} ${failN ? "fail" : "warn"}` : "pass"} label="switch health" tone={shState === "fail" ? "crit" : shState === "warn" ? "warn" : ""}
          on={cur === "health"} go={() => go("health")} title={sh && !checks.length ? "Not read yet" : undefined} />
        <Kpi v={!fq.data ? "–" : fsw?.Available ? num(fsw.Flows) : "off"} label={fsw?.Available ? "SAN flows" : "SAN Analytics"} tone={slowFlows ? "warn" : ""}
          on={cur === "flows"} go={() => go("flows")} title={fsw && !fsw.Available ? fsw.Note : slowFlows ? `${num(slowFlows)} slow` : "Flows seen by SAN Analytics"} />
      </div>

      <ObjectNotes object={`switch:${d.Name}`} label="this switch" />

      {port && <PortCard sw={d.Name} port={port} p={selPort} st={health.get(port)} optic={optics.find((o) => o.Port === port)}
        cong={cq.data ? cong.find((c) => c.Port === port) ?? null : undefined} close={() => set({ port: "" })} />}

      <section className="pn fz-sw" aria-label="About this switch">
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label="About this switch" onKeyDown={tabKeys(switchTabs.map(([k]) => k), cur, go)}>
            {switchTabs.map(([k, label]) => (
              <button key={k} id={`sw-tab-${k}`} role="tab" type="button" aria-selected={cur === k} aria-controls="sw-panel" tabIndex={cur === k ? 0 : -1} onClick={() => go(k)}>
                {label}{counts[k] ? <small className="warn">{num(counts[k])}</small> : null}
              </button>
            ))}
          </div>
        </div>
        <div id="sw-panel" role="tabpanel" aria-labelledby={`sw-tab-${cur}`} className="fadein" key={cur}>
          {cur === "ports" && <>
            {toLook > 0 && <div className="pb"><TeamNotes q={notesQuery([d.Name, ...Object.entries(mapN).filter(([st, k]) => k > 0 && problemWords[st]).map(([st]) => problemWords[st])])} /></div>}
            {cells.length > 0 && (
              <div className="pb fz-swmap">
                <div className="fz-sub"><h3>Port map</h3><MapLegend n={mapN} /></div>
                <PortMap name={name} cells={cells} fabric={d.Fabric} title={false} sel={port} pick={(p) => set({ port: p === port ? "" : p })} />
              </div>
            )}
            <div className="fz-sub pad">
              <h3>Ports</h3>
              <span className="note" style={{ display: "inline-flex", gap: 10, alignItems: "center" }}>
                {port || look ? (
                  <>{port ? `Port ${port}` : `${num(shown.length)} ports to look at`} <button type="button" className="btn xs" onClick={() => set({ port: "", ports: "" })}>Show all</button></>
                ) : (
                  <>
                    {num(used.length)} of {num(ports.length)} with a login
                    {used.length > 0 && used.length < ports.length && (
                      <button type="button" className="btn xs" aria-pressed={all} onClick={() => set({ ports: all ? "" : "all" })}>{all ? "Only with a login" : `All ${num(ports.length)}`}</button>
                    )}
                  </>
                )}
              </span>
            </div>
            <PortTable sw={d.Name} ports={sorted} health={health} />
          </>}

          {cur === "isls" && <>
            {(d.PortChannels?.length || !d.PortChannelsKnown) && ports.some((p) => p.Port.toLowerCase().includes("port-channel")) && <>
              <div className="fz-sub pad"><h3>Port-channels</h3><span className="note">member ports of each ISL; a member carrying more than its share is marked</span></div>
              <div className="pb">
                <PortChannels sw={d.Name} list={d.PortChannels ?? []} known={d.PortChannelsKnown ?? false} sel={port} pick={(p) => set({ port: p === port ? "" : p, ports: "" })} />
              </div>
            </>}
            <div className="scroll">
              <table>
                <thead><tr><th>Port</th><th>State</th><th>Mode</th><th>Speed</th><th className="n">VSAN</th>{far && <th>Far switch</th>}<th /></tr></thead>
                <tbody>
                  {isls.map((p) => {
                    const st = health.get(p.Port);
                    return (
                      <tr key={p.Port} className={!isUp(p.State) || st === "errors" || st === "down" ? "hot" : undefined}>
                        <td className="mono"><Link to={portHref(d.Name, p.Port)}>{p.Port}</Link></td>
                        <td>{isUp(p.State) ? p.State : <span className="crit">{p.State || "unknown"}</span>}{bad(st) && <span className={`tag ${st === "busy" || st === "drain" ? "warn" : "crit"}`} style={{ marginLeft: 6 }}>{stateLabel[st!] ?? st}</span>}</td>
                        <td>{p.Mode || "–"}</td>
                        <td>{p.Speed || "–"}</td>
                        <td className="n">{p.VSAN || ""}</td>
                        {far && <td><Link to={`/fabric/${enc(far)}?tab=isls`}>{far}</Link></td>}
                        <td className="n fz-act"><Link to={`/impact?kind=port&value=${enc(`${d.Name}/${p.Port}`)}`}>Impact</Link></td>
                      </tr>
                    );
                  })}
                  {isls.length === 0 && <tr><td colSpan={far ? 7 : 6} className="note">No port in E or TE mode: this switch has no ISL.</td></tr>}
                </tbody>
              </table>
            </div>
            {isls.length > 0 && !far && peers.length > 1 && <p className="note fz-foot">SANset reads no ISL peers, so the far switch is one of the {num(peers.length)} other fabric {d.Fabric} switches.</p>}
            <div className="fz-sub pad"><h3>Congestion spreading<span className="count">{spreading.length ? num(spreading.length) : ""}</span></h3><span className="note">ISLs carrying congestion back to the senders, last 15 min</span></div>
            {cq.isError ? <p className="note fz-foot">Congestion counters not available.</p>
              : spreading.length ? <CongestionTable rows={spreading} d={cq.data!} href={portHref} noSwitch />
              : <p className="note fz-foot">{cq.data ? "None: no ISL of this switch waits for credits." : "Loading…"}</p>}
          </>}

          {cur === "optics" && (
            oq.isPending ? <Loading what="optics" /> : oq.isError ? <div className="pb note">Optic readings not available: {(oq.error as Error).message}</div> : <>
              <div className="fz-sub pad">
                <h3>Optics<span className="count">{num(oq.data.Total)}</span></h3>
                <span className="note">{opticN ? `${[oq.data.Bad && `${num(oq.data.Bad)} failing`, oq.data.Weak && `${num(oq.data.Weak)} weak`, oq.data.Dropping && `${num(oq.data.Dropping)} dropping`].filter(Boolean).join(" · ")}, problems first` : oq.data.Total ? "all fine" : ""}, read hourly · <Link to="/optics">How to read it</Link></span>
              </div>
              {oq.data.Total === 0 ? <p className="note fz-foot">No optic readings for this switch yet. They arrive within an hour.</p> : <>
                <OpticsTable rows={allOptics ? optics : optics.slice(0, Math.max(50, opticN))} href={portHref} noSwitch />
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
            cq.isPending ? <Loading what="congestion" /> : cq.isError ? <div className="pb note">Congestion counters not available: {(cq.error as Error).message}</div>
              : !cong.length ? <p className="note fz-foot">No congestion on this switch: no port waits for credits or runs over {(cq.data.UtilBad * 100).toFixed(0)}% busy, last 15 min. <Link to="/congestion">Whole fabric</Link></p>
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

          {cur === "health" && (
            sq.isPending ? <Loading what="switch health" /> : sq.isError ? <div className="pb note">Switch health not available: {(sq.error as Error).message}</div>
              : !checks.length ? <p className="note fz-foot">Not read yet. The checks run every few hours. <Link to="/switch-health">All switches</Link></p> : (
                <table className="fixed cg-tbl sh-find sw-checks">
                  <thead><tr><th>Check</th><th>State</th><th>Why</th></tr></thead>
                  <tbody>
                    {checks.map((c) => (
                      <tr key={c.name} className={c.state === "fail" ? "hot" : undefined}>
                        <td>{c.title}</td>
                        <td>{c.state === "pass" ? <span className="muted"><span className="sh-pass" /> Pass</span> : <span className={`tag ${checkTag[c.state]?.[0] ?? "info"}`}>{checkTag[c.state]?.[1] ?? c.state}</span>}</td>
                        <td className="sh-why">{c.reason || <span className="muted">–</span>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )
          )}

          {cur === "log" && <LogEvents params={{ switch: d.Name }} title="This switch's log" what="this switch" />}
          {cur === "config" && <SwitchConfig name={d.Name} day={cfg} pick={(day) => set({ cfg: day })} />}
          {cur === "changes" && <PathChanges related={`switch:${d.Name}`} what="this switch" />}
        </div>
      </section>
    </div>
  );
}
