import { fabricQ } from "../queries";
import { useMemo, useRef, useState } from "react";
import "./fabric.css";
import { useVirtualizer } from "@tanstack/react-virtual";
import { Link, useNavigate, useParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { SwitchConfig } from "./SwitchConfig";
import { api, enc, fmtDateTime, num, qs, refLink, type Issue, type SwitchDetail, type SwitchPort } from "../api";
import { useUrlState } from "../components/urlState";
import { ListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select, optsFrom } from "../components/Select";
import { SortTh, sortRows } from "../components/SortTh";
import { matchText } from "../components/listFilter";
import { Failed, Loading } from "../components/Status";
import { HealthBadge } from "../components/HealthBadge";
import { LogEvents } from "../components/LogEvents";
import { PathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { has, usePresent } from "../components/present";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { LiveCheck } from "../components/LiveCheck";
import { PortChannels } from "../components/PortChannels";
import { ObjectNotes } from "../components/Memory";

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
            {sw.length > 0 && <span className="fz-acts"><span className="note">Impact:</span><Link className="btn xs" to="/impact?kind=fabric&value=A">Fabric A</Link><Link className="btn xs" to="/impact?kind=fabric&value=B">Fabric B</Link></span>}
          </div>
          {sw.length === 0 ? <div className="pb muted">{mdsNote}</div> : (
            <table>
              <thead><tr><th>Switch</th><th className="n">Ports up</th><th className="n">ESXi HBAs</th><th className="n" title="Ports flapping, down, with errors, slow drain, busy (congestion culprits) or not zoned">To look at</th>{zonesCol && <th>Zones</th>}<th /></tr></thead>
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
                        return <td key={side}>{f ? <><span className={f.UplinksUp < f.Uplinks ? "warn" : undefined}>{num(f.UplinksUp)} / {num(f.Uplinks)}</span> <Link className="note fz-act" to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}>Impact</Link></> : "–"}</td>;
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
                          {l.Host ? <Link to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`}>{l.Host}</Link> : <span className="muted">not an ESXi HBA</span>}{" "}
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

// SwitchPage: the switch's port map and its ports with who is logged in on each.
export function SwitchPage() {
  const { name = "" } = useParams();
  const q = useQuery({ queryKey: ["switch", name], queryFn: ({ signal }) => api<SwitchDetail>(`/api/fabric/${enc(name)}`, signal) });
  // Same query as the fabric page, so going from there to here costs nothing.
  const hq = useQuery(healthQ);
  const fq = useQuery({
    queryKey: ["flowswitch", name],
    queryFn: ({ signal }) => api<{ Switches: FlowSwitch[] | null }>(`/api/flows${qs({ switch: name, limit: 1 })}`, signal),
    staleTime: 300_000,
  });
  const [{ ports: which, port, cfg }, set] = useUrlState({ ports: "", port: "", cfg: "" });
  const cells = hq.data?.Maps[name] ?? [];
  const health = useMemo(() => new Map(cells.map((c) => [c.Port, c.State])), [cells]);
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const ports = d.PortList ?? [];
  // A switch has hundreds of ports and most have no login: list those with logins, the rest on request.
  const used = ports.filter((p) => (p.Logins ?? []).length > 0);
  const all = which === "all" || used.length === 0;
  const look = which === "look";
  const shown = port ? ports.filter((p) => p.Port === port)
    : look ? ports.filter((p) => { const st = health.get(p.Port); return st && st !== "ok" && st !== "unused"; })
    : all ? ports : used;
  const rank = (p: SwitchPort) => { const st = health.get(p.Port); return st === "down" || st === "errors" ? 0 : st && st !== "ok" && st !== "unused" ? 1 : 2; };
  const sorted = port ? shown : [...shown].sort((x, y) => rank(x) - rank(y));
  const fsw = fq.data?.Switches?.find((s) => s.Name === name);
  const mapN = hq.data ? countsOf(hq.data, name) : {};
  const toLook = lookOf(mapN);
  return (
    <div className="fz">
      <Link className="fz-back" to="/fabric">‹ Fabrics</Link>
      <div className="fz-head">
        <h1>{d.Name}</h1><FabricTag f={d.Fabric} /><HealthBadge kind="switch" name={d.Name} />
        <span className="note">inventory {when(d.Collected)}</span>
        <div className="fz-acts">
          {fsw?.Available && <Link className="btn sm" to={`/flows?switch=${enc(name)}`}>Flows</Link>}
          <Link className="btn sm" to={`/impact?kind=switch&value=${enc(d.Name)}`}>Impact if down</Link>
        </div>
        <Purpose text="One MDS switch: its ports, who is logged in on each, its port-channels and their members, and which ports need a look." />
      </div>
      <StaleNote types={["mds"]} switches={[d.Name]} />
      <div className="st-kpis sw-kpis">
        <div className="kpi"><b>{num(d.PortsUp)} / {num(d.Ports)}</b><div><span>ports up</span></div></div>
        <div className="kpi"><b>{num(d.Logins)}</b><div><span>logins</span></div></div>
        <div className="kpi"><b>{num(d.HostHBAs)}</b><div><span>ESXi HBAs</span></div></div>
        {toLook > 0 ? (
          <button type="button" className="kpi warn" aria-pressed={look} onClick={() => set({ ports: look ? "" : "look", port: "" })} title={look ? "Show ports with a login" : "List only these ports"}><b>{num(toLook)}</b><div><span>ports to look at</span></div></button>
        ) : <div className="kpi"><b>{hq.data ? "0" : "–"}</b><div><span>ports to look at</span></div></div>}
        <div className="kpi" title={fsw && !fsw.Available ? fsw.Note : "Flows seen by SAN Analytics"}>
          <b>{!fq.data ? "–" : fsw?.Available ? num(fsw.Flows) : "off"}</b>
          <div><span>{fsw?.Available ? "SAN flows" : "SAN Analytics"}</span></div>
        </div>
      </div>

      <ObjectNotes object={`switch:${d.Name}`} label="this switch" />
      {toLook > 0 && <TeamNotes q={notesQuery([d.Name, ...Object.entries(mapN).filter(([st, k]) => k > 0 && problemWords[st]).map(([st]) => problemWords[st])])} />}

      {cells.length > 0 && (
        <section className="pn" aria-labelledby="h-smap">
          <div className="ph"><h2 id="h-smap">Port map</h2><MapLegend n={mapN} /></div>
          <div className="pb">
            <PortMap name={name} cells={cells} fabric={d.Fabric} title={false} sel={port} pick={(p) => set({ port: p === port ? "" : p })} />
          </div>
        </section>
      )}

      {(d.PortChannels?.length || !d.PortChannelsKnown) && ports.some((p) => p.Port.toLowerCase().includes("port-channel")) && (
        <section className="pn" aria-labelledby="h-pcs">
          <div className="ph"><h2 id="h-pcs">Port-channels</h2><span className="note">member ports of each ISL; a member carrying more than its share is marked</span></div>
          <div className="pb">
            <PortChannels sw={d.Name} list={d.PortChannels ?? []} known={d.PortChannelsKnown ?? false} sel={port} pick={(p) => set({ port: p === port ? "" : p, ports: "" })} />
          </div>
        </section>
      )}

      <section className="pn">
        <div className="ph">
          <h2>Ports</h2>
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
        {port && <div className="lc-bar"><LiveCheck kind="switch_port" params={{ Switch: d.Name, Interface: port }} what={`${d.Name} ${port}`} /></div>}
        <PortTable sw={d.Name} ports={sorted} health={health} />
      </section>
      <LogEvents params={{ switch: d.Name }} title="This switch's log" what="this switch" />
      <SwitchConfig name={d.Name} day={cfg} pick={(day) => set({ cfg: day })} />
      <PathChanges related={`switch:${d.Name}`} what="this switch" />
    </div>
  );
}
