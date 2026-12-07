import { useRef, useState } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type FabricOverview, type Issue, type SwitchDetail, type SwitchPort } from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";

function when(iso: string): string {
  const d = new Date(iso);
  return isNaN(d.getTime()) || d.getFullYear() < 2000 ? "unknown" : d.toLocaleString();
}

function FabricTag({ f }: { f: string }) {
  return <span className={`tag ${f === "B" ? "lane-b" : "lane-a"}`}>fabric {f || "?"}</span>;
}

type PortCell = { Port: string; State: string };
type ProblemPort = { Switch: string; Fabric: string; Port: string; State: string; WWPN: string; Host: string; Attached: string; CRC: number | null; Util: number | null; TxWaitPct: number | null; Cause: string };
type FabricSide = { Fabric: string; Switches: string[]; Ports: number; PortsUsed: number; Logins: number; Zones: number; Problems: number };
type FabricHealth = {
  Sides: FabricSide[] | null; Symmetry: { HostsOneFabric: number; HBAsNotLoggedIn: number; Zones: Record<string, number> };
  Maps: Record<string, PortCell[]>; Problems: ProblemPort[] | null; Hygiene: Record<string, number>; Examples: Issue[] | null; Metrics: boolean; Errors: string[] | null; PortsSeen: number;
};

const stateLabel: Record<string, string> = { ok: "Healthy", busy: "Over 70% busy", drain: "Slow drain", errors: "Errors", down: "Link down", nozone: "Not zoned", unused: "Not used" };
const problemTypes: [string, string][] = [["", "Any problem"], ["errors", "Errors (CRC)"], ["drain", "Slow drain"], ["busy", "Busy"], ["down", "Link down"], ["nozone", "Not zoned"]];
const hygieneText: Record<string, string> = {
  zone_member_offline: "Zones with a member that logs in nowhere",
  hba_not_zoned: "Host HBAs logged in but in no zone",
  hba_not_logged_in: "Host HBAs logged in to no polled switch",
  zone_member_unresolved: "Zone members without a pWWN",
};
const pct = (v: number | null, d = 0) => (v == null ? "–" : `${(v * 100).toFixed(d)}%`);

function PortMap({ name, cells, fabric }: { name: string; cells: PortCell[]; fabric: string }) {
  const mods = new Map<string, PortCell[]>();
  for (const c of cells) {
    const m = c.Port.split("/")[0];
    mods.set(m, [...(mods.get(m) ?? []), c]);
  }
  return (
    <div className="pmap">
      <b className={fabric === "B" ? "lane-b-t" : "lane-a-t"}><Link to={`/fabric/${enc(name)}`}>{name}</Link></b>
      {[...mods].map(([m, list]) => (
        <div key={m} className="pmrow">
          <span className="pmlab">{m}</span>
          <div className="pmcells">
            {list.map((c) => <span key={c.Port} className={`pc ${c.State}`} title={`${name} ${c.Port}: ${stateLabel[c.State] ?? c.State}`}>{c.Port.split("/")[1]}</span>)}
          </div>
        </div>
      ))}
    </div>
  );
}

// FabricList is the fabric page: both fabrics side by side, port maps, problem ports and zoning hygiene.
export function FabricList() {
  const q = useQuery({ queryKey: ["fabric"], queryFn: ({ signal }) => api<FabricOverview>("/api/fabric", signal) });
  const hq = useQuery({ queryKey: ["fabrichealth"], queryFn: ({ signal }) => api<FabricHealth>("/api/fabric/health", signal), refetchInterval: 60_000 });
  const [{ fabric, kind, pair, page }, set] = useUrlState({ fabric: "", kind: "", pair: 0, page: 0 });
  const [open, setOpen] = useState("");
  if (q.isPending || hq.isPending) return <Loading what="the fabric" />;
  if (q.isError) return <Failed error={q.error} />;
  if (hq.isError) return <Failed error={hq.error} />;
  const sw = q.data.Switches ?? [];
  const fis = q.data.FIs ?? [];
  const h = hq.data;
  const sides = h.Sides ?? [];
  const probs = (h.Problems ?? []).filter((p) => (!fabric || p.Fabric === fabric) && (!kind || p.State === kind));
  const per = 12;
  const pages = Math.max(1, Math.ceil(probs.length / per));
  const pg = Math.min(page, pages - 1);
  const count = (st: string) => (h.Problems ?? []).filter((p) => p.State === st).length;
  const parts = [
    count("down") && `${count("down")} link${count("down") > 1 ? "s" : ""} down`,
    count("errors") && `${count("errors")} port${count("errors") > 1 ? "s" : ""} with errors`,
    count("drain") && `${count("drain")} slow-drain port${count("drain") > 1 ? "s" : ""}`,
  ].filter(Boolean) as string[];
  const a = sides.find((x) => x.Fabric === "A")?.Switches ?? [];
  const b = sides.find((x) => x.Fabric === "B")?.Switches ?? [];
  const pairs = Array.from({ length: Math.max(a.length, b.length) }, (_, i) => [a[i], b[i]].filter(Boolean) as string[]);
  const sym = h.Symmetry;
  const zoneDiff = Math.abs((sym.Zones.A ?? 0) - (sym.Zones.B ?? 0));
  const byDomain = new Map<string, typeof fis>();
  for (const f of fis) byDomain.set(f.Domain, [...(byDomain.get(f.Domain) ?? []), f]);
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>Fabrics and zones</b></nav>
      <div className="pagehead"><h1>Fabrics {sides.map((x) => x.Fabric).join(" and ")}{parts.length ? `: ${parts.join(", ")}` : ": no port off normal"}</h1></div>
      {!h.Metrics && <div className="pn pb note">The metrics store is not configured, so port load and errors are unknown. Logins and zones still show.</div>}

      <section className="pn filters" aria-label="Filters">
        <label className="fl">Fabric
          <select className="sel" value={fabric} onChange={(e) => set({ fabric: e.target.value, page: 0 })}>
            <option value="">A and B</option><option value="A">A</option><option value="B">B</option>
          </select>
        </label>
        <label className="fl">Problem type
          <select className="sel" value={kind} onChange={(e) => set({ kind: e.target.value, page: 0 })}>
            {problemTypes.map(([k, l]) => <option key={k} value={k}>{l}</option>)}
          </select>
        </label>
        <span className="note" style={{ alignSelf: "end", paddingBottom: 12 }}>Load and errors over the last hour, from the switches every 5 minutes.</span>
      </section>

      <div className="fabcards">
        {sides.map((x) => (
          <section key={x.Fabric} className={`pn fab ${x.Fabric === "B" ? "fb" : "fa"}`} aria-label={`Fabric ${x.Fabric}`}>
            <div className="ph"><h2>Fabric {x.Fabric}</h2><b className={x.Problems ? "warn" : undefined}>{x.Problems ? `${num(x.Problems)} ports to look at` : "all normal"}</b></div>
            <ul className="rows">
              <li><span>Switches</span><b>{x.Switches.length} ({x.Switches[0]} to {x.Switches[x.Switches.length - 1]?.replace(/^.*-(\w+-\d+)$/, "$1")})</b></li>
              <li><span>Ports used</span><b>{num(x.PortsUsed)} of {num(x.Ports)}</b></li>
              <li><span>Fabric logins</span><b>{num(x.Logins)}</b></li>
              <li><span>Active zones</span><b>{num(x.Zones)}</b></li>
            </ul>
          </section>
        ))}
        <section className="pn" aria-labelledby="h-sym">
          <div className="ph"><h2 id="h-sym">Fabric A/B symmetry</h2></div>
          <ul className="rows">
            <li><span>Hosts logged in on one fabric only</span><b className={sym.HostsOneFabric ? "crit" : undefined}>{num(sym.HostsOneFabric)}</b></li>
            <li><span>Host HBAs logged in nowhere</span><b className={sym.HBAsNotLoggedIn ? "crit" : undefined}>{num(sym.HBAsNotLoggedIn)}</b></li>
            <li><span>Host HBAs in no zone</span><b className={h.Hygiene.hba_not_zoned ? "warn" : undefined}>{num(h.Hygiene.hba_not_zoned ?? 0)}</b></li>
            <li><span>Zone count difference</span><b>{num(zoneDiff)}</b></li>
          </ul>
        </section>
      </div>

      {pairs.length > 0 && (
        <section className="pn" aria-labelledby="h-map">
          <div className="ph">
            <h2 id="h-map">Switch port maps, fabric A and B</h2>
            <label className="fl" style={{ flexDirection: "row", alignItems: "center", gap: 8 }}>Pair
              <select className="sel" style={{ height: 36 }} value={pair} onChange={(e) => set({ pair: Number(e.target.value) })}>
                {pairs.map((p, i) => {
                  const n = p.reduce((s, x) => s + (h.Maps[x] ?? []).filter((c) => c.State !== "ok" && c.State !== "unused").length, 0);
                  return <option key={i} value={i}>{p.join(" and ")}{n ? ` (${n} to look at)` : ""}</option>;
                })}
              </select>
            </label>
          </div>
          <div className="pb">
            {(pairs[pair] ?? []).map((x) => <PortMap key={x} name={x} cells={h.Maps[x] ?? []} fabric={x === a[pair] ? "A" : "B"} />)}
            <div className="pmlegend">
              {["ok", "busy", "drain", "errors", "down", "nozone"].map((st) => <span key={st}><span className={`pc ${st}`} />{stateLabel[st]}</span>)}
            </div>
          </div>
        </section>
      )}

      <section className="pn" aria-labelledby="h-pp">
        <div className="ph"><h2 id="h-pp">Problem ports and attached devices</h2><span className="note">pWWNs resolved to hosts from the topology</span></div>
        <div className="scroll">
          <table>
            <thead><tr><th>Switch port</th><th>Connected to</th><th>Fabric</th><th className="n">CRC errors, 1 h</th><th className="n">TxWait, 1 h</th><th className="n">Utilisation</th><th>Likely cause</th></tr></thead>
            <tbody>
              {probs.slice(pg * per, pg * per + per).map((p) => (
                <tr key={p.Switch + p.Port} className={p.State === "down" || p.State === "errors" ? "hot" : undefined}>
                  <td className="mono"><Link to={`/fabric/${enc(p.Switch)}`}>{p.Switch}</Link> {p.Port}</td>
                  <td>{p.Host ? <Link to={`/hosts/${enc(p.Host.split("/")[0])}/${enc(p.Host.split("/")[1])}`}>{p.Attached}</Link> : <span className={p.WWPN ? "mono" : "muted"}>{p.Attached || "nothing logged in"}</span>}</td>
                  <td>{p.Fabric}</td>
                  <td className={`n ${(p.CRC ?? 0) > 100 ? "crit" : (p.CRC ?? 0) > 0 ? "warn" : ""}`}>{p.CRC == null ? "–" : num(Math.round(p.CRC))}</td>
                  <td className={`n ${(p.TxWaitPct ?? 0) >= 1 ? "warn" : ""}`}>{p.TxWaitPct == null ? "–" : `${p.TxWaitPct.toFixed(1)}%`}</td>
                  <td className={`n ${(p.Util ?? 0) >= 0.9 ? "crit" : (p.Util ?? 0) >= 0.7 ? "warn" : ""}`}>{pct(p.Util)}</td>
                  <td>{p.Cause}</td>
                </tr>
              ))}
              {!probs.length && <tr><td colSpan={7} className="note">No port matches.</td></tr>}
            </tbody>
          </table>
        </div>
        <div className="pb note" style={{ display: "flex", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}>
          <span>Showing {num(Math.min(per, probs.length - pg * per))} of {num(probs.length)} problem ports out of {num(h.PortsSeen)}.</span>
          {pages > 1 && <span><button type="button" className="linkish" disabled={pg === 0} onClick={() => set({ page: pg - 1 })}>Previous</button> · Page {pg + 1} of {pages} · <button type="button" className="linkish" disabled={pg >= pages - 1} onClick={() => set({ page: pg + 1 })}>Next</button></span>}
        </div>
      </section>

      <section className="pn" aria-labelledby="h-hyg">
        <div className="ph"><h2 id="h-hyg">Zoning hygiene</h2><span className="note">Both fabrics, from the active zonesets</span></div>
        <ul className="rows">
          {Object.keys(hygieneText).map((k) => (
            <li key={k} style={{ gridTemplateColumns: "minmax(0,1fr) auto auto" }}>
              <span>
                {hygieneText[k]}
                {open === k && (
                  <span className="note" style={{ display: "block", marginTop: 6 }}>
                    {(h.Examples ?? []).filter((x) => x.Kind === k).map((x) => <span key={x.Object} style={{ display: "block" }}><b>{x.Object}</b> {x.Detail}</span>)}
                  </span>
                )}
              </span>
              <b>{num(h.Hygiene[k] ?? 0)}</b>
              {(h.Hygiene[k] ?? 0) > 0 ? <button type="button" className="linkish" onClick={() => setOpen(open === k ? "" : k)}>{open === k ? "Hide" : "View list"}</button> : <span />}
            </li>
          ))}
        </ul>
      </section>

      <div className="cols">
        <section className="pn">
          <div className="ph"><h2>Switches</h2><span className="note">{num(sw.length)} polled</span></div>
          {sw.length === 0 ? <div className="pb muted">No MDS switch is configured yet (sources of type mds).</div> : (
            <table>
              <thead><tr><th>Switch</th><th className="n">Ports up</th><th className="n">ESXi HBAs</th><th>Zones</th><th /></tr></thead>
              <tbody>
                {sw.map((s) => (
                  <tr key={s.Name}>
                    <td style={{ whiteSpace: "nowrap" }}><Link to={`/fabric/${enc(s.Name)}`}>{s.Name}</Link></td>
                    <td className="n">{num(s.PortsUp)} / {num(s.Ports)}</td>
                    <td className="n">{num(s.HostHBAs)}</td>
                    <td title={`inventory from ${when(s.Collected)}`}>{s.ZonesRead ? "read" : <span className="muted">not read</span>}</td>
                    <td style={{ whiteSpace: "nowrap" }}><Link to={`/impact?kind=switch&value=${enc(s.Name)}`}>If it goes down</Link></td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
        <section className="pn">
          <div className="ph"><h2>Fabric interconnects</h2><span className="note">{num(byDomain.size)} UCS domains</span></div>
          {fis.length === 0 ? <div className="pb muted">No UCS domain is configured yet (sources of type ucs).</div> : (
            <div className="scroll" style={{ maxHeight: 560 }}>
              <table>
                <thead><tr><th>Domain</th><th className="n">vHBAs</th><th>FI-A uplinks</th><th>FI-B uplinks</th></tr></thead>
                <tbody>
                  {[...byDomain].map(([dom, list]) => (
                    <tr key={dom}>
                      <td>{dom}</td>
                      <td className="n">{num(list.reduce((s2, f) => s2 + f.VHBAs, 0))}</td>
                      {["A", "B"].map((side) => {
                        const f = list.find((x) => x.Side === side);
                        return <td key={side}>{f ? <><span className={f.UplinksUp < f.Uplinks ? "warn" : undefined}>{num(f.UplinksUp)} / {num(f.Uplinks)}</span> <Link to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}>if it reboots</Link></> : "–"}</td>;
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      </div>
      {sw.length > 0 && (
        <p className="note">
          Whole fabric: <Link to="/impact?kind=fabric&value=A">fabric A down</Link>, <Link to="/impact?kind=fabric&value=B">fabric B down</Link>.
        </p>
      )}
    </>
  );
}

// PortTable is virtualised: a switch has up to ~500 ports with up to 8 logins each, over 5,000 DOM nodes drawn at once.
function PortTable({ sw, ports }: { sw: string; ports: SwitchPort[] }) {
  const box = useRef<HTMLDivElement>(null);
  const v = useVirtualizer({ count: ports.length, getScrollElement: () => box.current, estimateSize: () => 58, overscan: 10 });
  const items = v.getVirtualItems();
  const padTop = items[0]?.start ?? 0;
  const padBottom = items.length ? v.getTotalSize() - items[items.length - 1].end : 0;
  return (
    <div ref={box} className="scroll" style={{ maxHeight: 720 }} tabIndex={0} aria-label="Ports table">
      <table className="fixed" style={{ minWidth: 900 }}>
        <colgroup><col style={{ width: "11%" }} /><col style={{ width: "11%" }} /><col style={{ width: "8%" }} /><col style={{ width: "7%" }} /><col /><col style={{ width: "8%" }} /></colgroup>
        <thead><tr><th>Port</th><th>State</th><th>Speed</th><th className="n">VSAN</th><th>Logged in</th><th /></tr></thead>
        <tbody>
          {padTop > 0 && <tr style={{ height: padTop }} aria-hidden="true" />}
          {items.map((vi) => {
            const p = ports[vi.index];
            const logins = p.Logins ?? [];
            return (
              <tr key={p.Port} data-index={vi.index} ref={v.measureElement}>
                <td className="mono">{p.Port}</td>
                <td>{["up", "trunking"].includes(p.State.toLowerCase()) ? p.State : <span className="muted">{p.State || "unknown"}</span>}</td>
                <td>{p.Speed}</td>
                <td className="n">{p.VSAN || ""}</td>
                <td>
                  {logins.length === 0 ? <span className="muted">none</span> : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
                      {logins.slice(0, 8).map((l) => (
                        <span key={l.WWPN}>
                          <span className="mono">{l.WWPN}</span>{" "}
                          {l.Host ? <Link to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`}>{l.Host}</Link> : <span className="muted">not an ESXi HBA</span>}
                          {l.Zones === 0 && <span className="tag warn" style={{ marginLeft: 6 }}>no zone</span>}
                        </span>
                      ))}
                      {logins.length > 8 && <span className="muted">and {logins.length - 8} more</span>}
                    </div>
                  )}
                </td>
                <td>{logins.length > 0 && <Link to={`/impact?kind=port&value=${enc(`${sw}/${p.Port}`)}`}>Impact</Link>}</td>
              </tr>
            );
          })}
          {padBottom > 0 && <tr style={{ height: padBottom }} aria-hidden="true" />}
        </tbody>
      </table>
    </div>
  );
}

// SwitchPage lists a switch's ports and who is logged in on each.
export function SwitchPage() {
  const { name = "" } = useParams();
  const q = useQuery({ queryKey: ["switch", name], queryFn: ({ signal }) => api<SwitchDetail>(`/api/fabric/${enc(name)}`, signal) });
  const [{ ports: which }, set] = useUrlState({ ports: "" });
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const ports = d.PortList ?? [];
  // A switch has hundreds of ports and most have no login: list those with logins, the rest on request.
  const used = ports.filter((p) => (p.Logins ?? []).length > 0);
  const all = which === "all" || used.length === 0;
  const shown = all ? ports : used;
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><Link to="/fabric">Fabrics and zones</Link> / <span>{d.Name}</span></nav>
      <section className="pn pb" style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div style={{ display: "flex", gap: 12, alignItems: "center" }}><h1>{d.Name}</h1><FabricTag f={d.Fabric} /></div>
        <div className="facts">
          <div><small>Ports up</small><b>{num(d.PortsUp)} / {num(d.Ports)}</b></div>
          <div><small>Logins</small><b>{num(d.Logins)}</b></div>
          <div><small>ESXi HBAs</small><b>{num(d.HostHBAs)}</b></div>
          <div><small>Inventory from</small><b>{when(d.Collected)}</b></div>
        </div>
        <div><Link className="btn" to={`/impact?kind=switch&value=${enc(d.Name)}`}>What breaks if this switch goes down</Link></div>
      </section>
      <section className="pn">
        <div className="ph">
          <h2>Ports</h2>
          <span className="note">
            {num(used.length)} of {num(ports.length)} with a login
            {used.length > 0 && used.length < ports.length && (
              <>{" · "}<button type="button" className="linkish" aria-pressed={all} onClick={() => set({ ports: all ? "" : "all" })}>{all ? "Hide ports with no login" : `Show all ${num(ports.length)} ports`}</button></>
            )}
          </span>
        </div>
        <PortTable sw={d.Name} ports={shown} />
      </section>
    </>
  );
}
