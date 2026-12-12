import "./fabric.css";
import "./fi.css";
import { Fragment, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { enc, fiLink, num, portLink, type FI, type FIDetail, type FIFault, type FIPortNumbers, type FIServerPort, type FIUplink, type FIVHBA } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Answer } from "../components/Answer";
import { fabricQ, fiQ } from "../queries";
import { fmtDateTime } from "../format";
import { fiVerdict, isUp, numTone, pct, pinText } from "../fistate";
import { Term } from "../components/Term";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { SortTh, sortRows } from "../components/SortTh";
import { matchText } from "../components/listFilter";
import { Purpose } from "../components/Purpose";
import { Crumbs } from "../components/Crumbs";
import { FIDrainLine } from "../components/FIDrainLine";
import { FILoadSection } from "../components/FILoad";
import { FabricTotals } from "../components/FabricTotals";
import { ApiError } from "../errors";

// One UCS fabric interconnect (docs/ucs.md): its FC uplinks to the MDS, its SAN
// port-channels, open faults and the server vHBAs it carries. UCS gives states,
// speeds and pinning; load and errors come from UCS counters where the source
// keeps them, and always from the MDS port each uplink lands on.

const gb = (bps: number | null | undefined) => (bps == null ? "?" : `${((bps * 8) / 1e9).toFixed(1)} Gbps`);
const speed = (n: number) => (n > 0 ? `${num(n)} Gbps` : "–");
const sevRank: Record<string, number> = { critical: 0, major: 1, minor: 2, warning: 3, info: 4 };
const sevTag = (s: string) => (s === "critical" ? "crit" : s === "major" ? "warn" : "info");

function State({ s }: { s: string }) {
  return <span className={`tag ${isUp(s) ? "ok" : s ? "crit" : "info"}`}>{isUp(s) ? "up" : s || "?"}</span>;
}

function Mds({ sw, port }: { sw: string; port: string }) {
  return sw ? <Link to={portLink(sw, port)} title={`Open ${sw} at port ${port}`}>{sw} {port}</Link> : <span className="muted" title="Its pWWN is in no polled switch's login table">no login</span>;
}

/** Load cell: % of the link's speed, Rx and Tx on hover. */
function Load({ n, side }: { n?: FIPortNumbers; side: "ucs" | "mds" }) {
  const v = side === "ucs" ? n?.Util : n?.MDSUtil;
  const cls = v == null ? "muted" : v >= 0.9 ? "crit" : v >= 0.7 ? "warn" : undefined;
  const title = side === "ucs" && n?.RxBps != null ? `In ${gb(n.RxBps)}, out ${gb(n.TxBps)} (15-minute average)` : "15-minute average";
  return <td className="n"><span className={cls} title={title}>{pct(v)}</span></td>;
}

function Count({ v, warnAt = 0, critAt = Infinity, unit = "" }: { v: number | null | undefined; warnAt?: number; critAt?: number; unit?: string }) {
  if (v == null) return <td className="n"><span className="muted">–</span></td>;
  const r = Math.round(v);
  return <td className="n"><span className={v > critAt ? "crit" : v > warnAt ? "warn" : "muted"}>{num(r)}{unit}</span></td>;
}

function TxWait({ v }: { v: number | null | undefined }) {
  if (v == null) return <td className="n"><span className="muted">–</span></td>;
  return <td className="n"><span className={v >= 10 ? "crit" : v >= 1 ? "warn" : "muted"}>{v < 0.1 ? "0" : v.toFixed(1)}%</span></td>;
}

function Pinned({ n }: { n: number }) {
  if (n === -2) return <td className="n"><span className="muted" title="Pinned to its port-channel: counted on the port-channel row">in PC</span></td>;
  return <td className="n">{n < 0 ? <span className="muted" title="UCS does not report pinning">?</span> : num(n)}</td>;
}

/** Server ports in one line: how many up, over how many chassis, errors in the last hour (domain page). */
function serverPortsLine(sp: FIServerPort[]): { text: string; tone: "" | "warn" | "crit" } | null {
  if (sp.length === 0) return null;
  const up = sp.filter((p) => p.Up).length;
  const chassis = new Set(sp.map((p) => p.Chassis)).size;
  const errs = sp.reduce((a, p) => a + (p.Errors ?? 0), 0);
  const known = sp.some((p) => p.Errors != null);
  const text = `${num(up)} of ${num(sp.length)} server ports up (${num(chassis)} chassis)${known ? `, ${num(Math.round(errs))} errors 1h` : ""}`;
  return { text, tone: up < sp.length || errs >= 10 ? (up === 0 ? "crit" : "warn") : errs >= 1 ? "warn" : "" };
}

/**
 * The FI's server ports (docs/ucs.md, "Server ports, IOMs and VIC"): each the cable from the FI to one IOM fabric
 * port of a chassis. Load and errors where the source keeps counters (UCS Manager), else states only.
 */
function ServerPorts({ d }: { d: FIDetail }) {
  const sp = d.ServerPorts ?? [];
  const [more, setMore] = useState(40);
  if (sp.length === 0) return null;
  const stats = !!d.ServerStats;
  const down = sp.filter((p) => !p.Up).length;
  // Worst first: down, then errors, then load.
  const rows = [...sp].sort((a, b) => Number(a.Up) - Number(b.Up) || (b.Errors ?? 0) - (a.Errors ?? 0) || (b.Util ?? 0) - (a.Util ?? 0));
  return (
    <section className="pn fadein" aria-labelledby="fi-sp-h" id="fi-sp" data-testid="fi-server-ports">
      <div className="ph"><h2 id="fi-sp-h">Server ports<span className="count">{down ? `${num(sp.length - down)} of ${num(sp.length)} up` : `${num(sp.length)} up`}</span></h2><span className="note">each a cable from the FI to a chassis I/O module (IOM): the blades' side of the path, which the MDS never sees</span></div>
      <div className="scroll">
        <table className="fi-tbl">
          <thead><tr><th>FI port</th><th>Chassis</th><th>IOM port</th><th>State</th><th className="n">Speed</th>
            {stats && <><th className="n" title="Busier direction (FI to IOM, IOM to FI) against the link speed, 15 minutes">Load</th><th className="n" title="CRC, transmit errors and discards at both ends, last hour">Errors 1h</th></>}</tr></thead>
          <tbody>
            {rows.slice(0, more).map((p) => (
              <tr key={`${p.Port}/${p.Chassis}/${p.IOMPort}`} className={!p.Up || (p.Errors ?? 0) >= 10 ? "hot" : undefined}>
                <td><b className="mono">{p.Port || "?"}</b></td>
                <td>{p.Chassis}</td>
                <td className="mono">IOM {p.IOM} / {p.IOMPort}</td>
                <td><State s={p.Up ? "up" : "down"} /></td>
                <td className="n">{speed(p.Speed)}</td>
                {stats && <><td className="n"><span className={(p.Util ?? 0) >= 0.9 ? "crit" : (p.Util ?? 0) >= 0.7 ? "warn" : undefined}>{pct(p.Util)}</span></td><Count v={p.Errors} critAt={9} /></>}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {rows.length > more && <div className="pb"><button type="button" className="more" onClick={() => setMore(more + 200)}>Show {num(Math.min(200, rows.length - more))} more ({num(rows.length - more)} left)</button></div>}
      {!stats && <p className="note pb">The UCS source keeps no port counters (UCS Central 2.0 and later): states only. A UCS Manager source for this domain gives load and errors.</p>}
    </section>
  );
}

export function FIPage() {
  const { domain = "", side = "" } = useParams();
  const q = useQuery(fiQ(domain, side));
  const [f, set] = useListFilters("host", { pin: "" });
  const [more, setMore] = useState(50);
  if (q.isPending) return <Loading what={`FI-${side} of ${domain}`} />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const ups = d.Uplinks ?? [];
  const pcs = d.PortChannels ?? [];
  const nums = d.Numbers ?? {};
  const faults = [...(d.Faults ?? [])].sort((a, b) => (sevRank[a.Severity] ?? 9) - (sevRank[b.Severity] ?? 9));
  const vhbas = d.VHBAs ?? [];
  const blind = (d.Uplinks ?? []).length > 0 && (d.Uplinks ?? []).every((u) => !u.Switch);
  const stats = d.StatsAvailable;
  const v = fiVerdict(d);
  const impact = `/impact?kind=fi&value=${enc(`${d.Domain}/${d.Side}`)}`;
  const faultsOn = (port: string) => faults.filter((x) => x.Port === port);

  // One port-channel and no lone uplink: every vHBA leaves through it, whatever UCS reports.
  const onlyPC = pcs.length === 1 && ups.every((u) => u.PortChannel === pcs[0].ID) ? pcs[0].ID : "";
  const pins = [...new Set(vhbas.map((x) => x.Pinned).filter(Boolean))].sort();
  const vShown = sortRows(vhbas.filter((x) => (!f.pin || x.Pinned === f.pin) && matchText(f.q, x.Host, x.VC, x.VHBA, x.Profile, x.Server, x.WWPN, x.Switch, x.SwitchPort)), f.sort, {
    host: (x) => x.Host || `~${x.Server}`, vhba: (x) => x.VHBA, pin: (x) => x.Pinned, mds: (x) => `${x.Switch} ${x.SwitchPort}`,
  });
  const th = (id: string, label: string, title?: string) => <SortTh id={id} title={title} sort={f.sort} onSort={(s) => set({ sort: s })}>{label}</SortTh>;

  const numHead = (
    <>
      {stats && <><th className="n" title="Busier direction against the port speed, UCS counters, 15 minutes">UCS load</th><th className="n" title="CRC, discards and link failures in UCS, last hour">Errors 1h</th></>}
      <th className="n" title="Load on the MDS port this link lands on, 15 minutes"><Term k="mds">MDS</Term> load</th>
      <th className="n" title="CRC errors on the MDS port, last hour"><Term k="crc">CRC</Term> 1h</th>
      <th className="n" title="Time the MDS waited for credits from this FI, % of the last 15 minutes. High means the FI side drains slowly."><Term k="txwait">TxWait</Term></th>
      <th className="n" title="Credit-loss recoveries on the MDS port, last 24 hours"><Term k="creditloss">Credit loss</Term></th>
      <th className="n" title="Server vHBAs UCS pinned to it"><Term k="vhba">vHBAs</Term></th>
    </>
  );
  const numCells = (n: FIPortNumbers | undefined, pinned: number) => (
    <>
      {stats && <><Load n={n} side="ucs" /><Count v={n?.Errors} /></>}
      <Load n={n} side="mds" />
      <Count v={n?.MDSCRC} critAt={100} />
      <TxWait v={n?.MDSTxWait} />
      <Count v={n?.MDSCredit} />
      <Pinned n={pinned} />
    </>
  );

  return (
    <div className="fz fi">
      <Crumbs steps={[{ label: "Fabric", to: "/fabric" }, { label: "Fabric interconnects", to: "/fabric/fi" }, ...(d.Site ? [{ label: `site ${d.Site}` }] : []), { label: d.Domain, to: `/fabric/fi/${enc(d.Domain)}`, title: `UCS domain ${d.Domain}: both its FIs, their uplinks and servers` }, { label: `FI-${d.Side}` }]} />
      <div className="fz-head">
        <div>
          <h1>FI-{d.Side} of {d.Domain}<small>{[d.Site && `site ${d.Site}`, `fabric ${d.Side}`].filter(Boolean).join(" · ")}</small></h1>
          <p className="purpose">One <Term k="fi">fabric interconnect</Term>: its uplinks to the MDS switches, port-channels, faults and the servers it carries.</p>
        </div>
        <div className="fz-acts">
          {d.Peer && <Link className="btn sm" to={fiLink(d.Domain, d.Peer)} title="The other fabric interconnect of this UCS domain">FI-{d.Peer}</Link>}
          <Link className="btn sm" to={impact}>What breaks if this FI reboots</Link>
        </div>
      </div>
      {/* Only the switches this FI's uplinks land on: a stale switch elsewhere says nothing about this FI. */}
      <StaleNote types={["ucs", "mds"]} switches={[...new Set(ups.map((u) => u.Switch).filter(Boolean))]} />
      {d.Stale && <div className="stale-note" role="status" data-testid="fi-stale"><b>Stale since {d.StaleSince ? fmtDateTime(d.StaleSince) : "an earlier read"}</b>: {d.StaleReason || "UCS Central cannot see this domain"}. Uplinks, vHBAs and pinning below are the last good read from UCS Central.</div>}
      <Answer tone={v.tone} headline={v.headline} checks={v.checks} />
      <FabricTotals kind="fi" params={{ domain: d.Domain, side: d.Side }} title="FI traffic" />
      {d.StatsAvailable === false && <p className="note fi-src">UCS Central gives no port counters; load, errors and slow drain below are from the MDS port each uplink lands on.</p>}

      {pcs.length > 0 && (
        <section className="pn fadein" aria-labelledby="fi-pc">
          <div className="ph"><h2 id="fi-pc"><Term k="portchannel">SAN port-channels</Term><span className="count">{num(pcs.length)}</span></h2><span className="note">several uplinks bundled into one link to the MDS</span></div>
          <div className="scroll">
            <table className="fi-tbl">
              <thead><tr><th>Port-channel</th><th>State</th><th className="n">Links up</th><th className="n">Speed</th><th>Lands on MDS</th>{numHead}</tr></thead>
              <tbody>
                {pcs.map((p) => {
                  const n = nums[`pc-${p.ID}`];
                  const t = numTone(n);
                  const short = p.Members > 0 && p.MembersUp < p.Members;
                  return (
                    <tr key={p.ID} className={p.Members > 0 && p.MembersUp === 0 ? "hot" : undefined}>
                      <td><b>PC {p.ID}</b>{p.Name && p.Name !== p.ID && <span className="sub">{p.Name}</span>}{t.why.length > 0 && <span className={`sub ${t.tone}`}>{t.why[0]}</span>}</td>
                      <td><State s={p.State} /></td>
                      <td className="n"><span className={short ? (p.MembersUp ? "warn" : "crit") : undefined}>{p.Members ? `${p.MembersUp} of ${p.Members}` : "–"}</span></td>
                      <td className="n">{speed(p.Speed)}</td>
                      <td>{p.Switch && !p.SwitchPort && p.SwitchPorts
                        ? <Link to={`/fabric/${enc(p.Switch)}?tab=ports`} title="Its members land on these MDS ports, listed under FC uplinks">{p.Switch}, {num(p.SwitchPorts)} ports</Link>
                        : <Mds sw={p.Switch} port={p.SwitchPort} />}</td>
                      {numCells(n, p.Pinned)}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          {pcs.filter((p) => p.Switch && p.SwitchPort).map((p) => <FIDrainLine key={`d${p.ID}`} sw={p.Switch} port={p.SwitchPort} />)}
        </section>
      )}

      {d.Load && <FILoadSection load={d.Load} />}

      <section className="pn fadein" aria-labelledby="fi-up-h" id="fi-up">
        <div className="ph"><h2 id="fi-up-h"><Term k="uplink">FC uplinks</Term><span className="count">{num(ups.filter((u) => isUp(u.State)).length)} of {num(ups.length)} up</span></h2><span className="note">each one cable from the FI to an MDS port</span></div>
        {ups.length === 0 ? <div className="pb muted">UCS reports no FC uplinks for this FI.</div> : (
          <div className="scroll">
            <table className="fi-tbl">
              <thead><tr><th>Port</th><th>Port-channel</th><th>State</th><th className="n" title="Running speed; the port's top speed on hover">Speed</th><th title="Optic (SFP) model UCS reports"><Term k="sfp">SFP</Term></th><th>MDS port</th>{numHead}</tr></thead>
              <tbody>
                {ups.map((u: FIUplink) => {
                  const n = nums[u.Port];
                  const t = numTone(n);
                  const fs = faultsOn(u.Port);
                  return (
                    <tr key={u.Port} className={!isUp(u.State) ? "hot" : undefined}>
                      <td><b className="mono">{u.Port}</b>{fs.length > 0 && <span className={`sub ${fs.some((x) => x.Severity === "critical") ? "crit" : fs.some((x) => x.Severity === "major") ? "warn" : ""}`} title={fs.map((x) => `${x.Code} ${x.Severity}: ${x.Descr}`).join("\n")}>{fs.length} fault{fs.length > 1 ? "s" : ""}</span>}{t.why.length > 0 && <span className={`sub ${t.tone}`}>{t.why[0]}</span>}</td>
                      <td>{u.PortChannel ? `PC ${u.PortChannel}` : <span className="muted">none</span>}</td>
                      <td><State s={u.State} /></td>
                      <td className="n" title={u.MaxSpeed ? `top speed ${u.MaxSpeed} Gbps` : undefined}><span className={u.MaxSpeed && u.Speed && u.Speed < u.MaxSpeed ? "warn" : undefined}>{speed(u.Speed)}</span></td>
                      <td>{u.Xcvr ? <span title={u.Xcvr}>{u.Xcvr.replace(/^Cisco /i, "")}</span> : <span className="muted">–</span>}</td>
                      <td>{(() => {
                        // An F port-channel: the members log in nowhere, the channel does.
                        const pc = !u.Switch && u.PortChannel ? pcs.find((x) => x.ID === u.PortChannel && x.Switch && x.SwitchPort) : undefined;
                        return pc ? <span className="muted" title="A member of an F port-channel: the FI logs in on the MDS port-channel, not on each member">in <Link to={portLink(pc.Switch, pc.SwitchPort)}>{pc.Switch} {pc.SwitchPort}</Link></span> : <Mds sw={u.Switch} port={u.SwitchPort} />;
                      })()}</td>
                      {numCells(n, u.PortChannel && u.Pinned <= 0 ? -2 : u.Pinned)}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <ServerPorts d={d} />

      {faults.length > 0 && (
        <section className="pn fadein" aria-labelledby="fi-faults-h" id="fi-faults">
          <div className="ph"><h2 id="fi-faults-h">Open UCS faults<span className="count">{num(faults.length)}</span></h2></div>
          <table className="fi-tbl">
            <thead><tr><th>Severity</th><th>Port</th><th>Code</th><th>What UCS says</th></tr></thead>
            <tbody>
              {faults.map((x: FIFault, i) => (
                <tr key={`${x.Port}/${x.Code}/${i}`} className={x.Severity === "critical" ? "hot" : undefined}>
                  <td><span className={`tag ${sevTag(x.Severity)}`}>{x.Severity || "?"}</span></td>
                  <td className="mono">{x.Port || "–"}</td>
                  <td className="mono">{x.Code}</td>
                  <td className="fi-wrap">{x.Descr}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      <section className="pn fadein" aria-labelledby="fi-vhba">
        <div className="ph"><h2 id="fi-vhba">Servers on this FI<span className="count">{num(vhbas.length)} vHBAs</span></h2><span className="note">{d.PinningKnown ? <>uplink <Term k="pinning">pinned</Term> by UCS</> : "uplink matched by fabric login"}{vhbas.some((x) => x.LoginOnly) && ` · ${num(vhbas.filter((x) => x.LoginOnly).length)} found by login only (UCS gave no WWPN)`}</span></div>
        {vhbas.length === 0 ? <div className="pb muted">UCS reports no server vHBAs on this FI. If servers run on this domain, its service profiles may not be associated, or UCS Central has not finished its inventory of the domain; <Link to="/sources?open=ucs">Sources</Link> shows the last read.</div> : <>
          <div className="pb fi-filter">
            <ListFilters f={f} set={(kv) => { set(kv); setMore(50); }} className="solo" clear={["pin"]} placeholder="Host, profile or WWPN" count={vShown.length !== vhbas.length ? `${num(vShown.length)} of ${num(vhbas.length)}` : undefined}>
              {pins.length > 1 && pins.length <= 12 && <Chips label="Pinned to" value={f.pin} onChange={(x) => set({ pin: x })} options={pins.map((p) => ({ value: p, label: p.startsWith("pc-") ? `PC ${p.slice(3)}` : p, count: vhbas.filter((x) => x.Pinned === p).length }))} />}
            </ListFilters>
          </div>
          <div className="scroll">
            <table className="fi-tbl">
              <thead><tr>{th("host", "ESXi host")}{th("vhba", "vHBA")}<th>Profile</th><th><Term k="wwpn">WWPN</Term></th>{th("pin", d.PinningKnown ? "Pinned to" : "Leaves by", "The uplink or port-channel this vHBA's traffic leaves the FI through")}{th("mds", "MDS login port")}</tr></thead>
              <tbody>
                {vShown.slice(0, more).map((x: FIVHBA) => (
                  <tr key={x.WWPN} className={!x.Switch ? "hot" : undefined}>
                    <td>{x.Host ? <Link to={`/hosts/${enc(x.VC)}/${enc(x.Host)}`}>{x.Host}</Link> : <span className="muted" title="Not an HBA of any ESXi host in the vCenter exports">{x.Server || "not ESXi"}</span>}</td>
                    <td>{x.VHBA || (x.LoginOnly ? <span className="muted" title="UCS gave no readable WWPN for this vHBA; it is here because it logged in on this FI's uplink">login only</span> : "–")}</td>
                    <td>{x.Profile || <span className="muted">–</span>}</td>
                    <td className="mono">{x.WWPN}</td>
                    <td>{x.Pinned ? pinText(x.Pinned) : onlyPC ? <span title="The FI's only port-channel: every vHBA leaves through it">{pinText(`pc-${onlyPC}`)}</span> : <span className="muted">–</span>}</td>
                    <td>{x.Switch ? <Mds sw={x.Switch} port={x.SwitchPort} /> : (blind ? <span className="muted" title="None of this FI's uplinks is seen on a polled switch, so its servers' logins cannot be seen either (an NPV-mode or unread switch?)">not seen</span> : <b className="crit" title="This vHBA is in no polled switch's login table">not logged in</b>)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {vShown.length > more && <div className="pb"><button type="button" className="more" onClick={() => setMore(more + 200)}>{vShown.length - more <= 200 ? `Show the other ${num(vShown.length - more)}` : `Show 200 more (${num(vShown.length - more)} left)`}</button></div>}
        </>}
      </section>

      {(d.Notes ?? []).length > 0 && <div className="fi-notes">{(d.Notes ?? []).map((n) => <p key={n} className="note muted">{n}</p>)}</div>}
    </div>
  );
}

/**
 * Fabric hub tab "Fabric interconnects" (/fabric/fi): every UCS fabric interconnect, grouped by UCS domain
 * (and site), each FI name opening its page. FI pages were reachable only from the "8 / 8" uplink count.
 */
export function FIListPage() {
  const q = useQuery(fabricQ());
  const [sp] = useSearchParams();
  const [text, setText] = useState(sp.get("q") ?? "");
  if (q.isPending) return <Loading what="the fabric interconnects" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const fis = (q.data.FIs ?? []).filter((f) => matchText(text, f.Domain, `${f.Domain}/${f.Side}`, f.Site ?? ""));
  const byDomain = new Map<string, FI[]>();
  for (const f of [...fis].sort((x, y) => (x.Site ?? "").localeCompare(y.Site ?? "") || x.Domain.localeCompare(y.Domain, undefined, { numeric: true }) || x.Side.localeCompare(y.Side))) {
    byDomain.set(f.Domain, [...(byDomain.get(f.Domain) ?? []), f]);
  }
  const weak = fis.filter((f) => f.UplinksUp < f.Uplinks).length;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Fabric interconnects<small>{num(byDomain.size)} UCS domains, {num(fis.length)} FIs{weak ? <>, <span className="warn">{num(weak)} with uplinks down</span></> : ""}</small></h1><Purpose /></div>
      </div>
      <section className="pn">
        <div className="ph"><h2>By UCS domain</h2><input className="inp" type="search" value={text} onChange={(e) => setText(e.target.value)} placeholder="Domain or site" aria-label="Filter fabric interconnects" /></div>
        {byDomain.size === 0 ? <div className="pb muted">{q.data.FIs?.length ? "No fabric interconnect matches." : "No UCS domain is read (UCS Central not configured or not read yet)."}</div> : (
          <div className="scroll" tabIndex={0} aria-label="Fabric interconnects table">
            <table>
              <thead><tr><th>Domain</th><th>Site</th><th>Fabric interconnect</th><th className="n">Uplinks up</th><th>SAN port-channels</th><th className="n">vHBAs</th><th className="n">ESXi HBAs</th><th /></tr></thead>
              <tbody>
                {[...byDomain].flatMap(([dom, list]) => list.map((f, i) => (
                  <tr key={`${dom}/${f.Side}`} className={f.UplinksUp < f.Uplinks ? "warn" : undefined}>
                    <td>{i === 0 ? <Link to={`/fabric/fi/${enc(dom)}`} title={`UCS domain ${dom}: both FIs, their uplinks and servers`}><b>{dom}</b></Link> : null}</td>
                    <td className="note">{i === 0 ? f.Site ?? "" : null}</td>
                    <td><Link to={fiLink(f.Domain, f.Side)}>{f.Domain} FI-{f.Side}</Link></td>
                    <td className={`n${f.UplinksUp < f.Uplinks ? " warn" : ""}`}>{num(f.UplinksUp)} / {num(f.Uplinks)}{f.SpeedGbps ? <span className="note"> {num(f.SpeedGbps)}G</span> : null}</td>
                    <td className="note">{f.PortChannels?.length ? f.PortChannels.join(", ") : "–"}</td>
                    <td className="n">{num(f.VHBAs)}</td>
                    <td className="n">{num(f.ESXiHBAs)}</td>
                    <td className="n"><Link className="note" to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}>Impact</Link></td>
                  </tr>
                )))}
              </tbody>
            </table>
          </div>
        )}
      </section>
    </div>
  );
}

/** The servers of a domain: one row per host (or service profile), its vHBA on each FI. */
type DomainHost = { key: string; VC: string; Host: string; Server: string; A?: FIVHBA; B?: FIVHBA };

/**
 * One UCS domain (/fabric/fi/<domain>, UX audit F138): both its fabric interconnects side by side with their uplinks,
 * then every server with its vHBA on FI-A and on FI-B, so a server with one fabric only stands out. The FI page's
 * breadcrumb and the FI list's domain name open it.
 */
export function FIDomainPage() {
  const { domain = "" } = useParams();
  const a = useQuery(fiQ(domain, "A"));
  const b = useQuery(fiQ(domain, "B"));
  const [f, set] = useListFilters("host", { only: "" });
  const [more, setMore] = useState(100);
  const missing = (x: typeof a) => x.isError && x.error instanceof ApiError && x.error.status === 404;
  if (a.isPending || b.isPending) return <Loading what={`UCS domain ${domain}`} />;
  if ((a.isError && !missing(a)) || (b.isError && !missing(b))) {
    const bad = a.isError && !missing(a) ? a : b;
    return <Failed error={bad.error} onRetry={() => { a.refetch(); b.refetch(); }} />;
  }
  const sides = ([["A", a.data], ["B", b.data]] as const).filter((x): x is readonly ["A" | "B", FIDetail] => !!x[1]);
  if (sides.length === 0) return <Failed error={new Error(`UCS domain ${domain} is not in the map: no fabric interconnect reads it.`)} />;
  const site = sides[0][1].Site;
  const hosts = new Map<string, DomainHost>();
  for (const [side, d] of sides) {
    for (const v of d.VHBAs ?? []) {
      const key = v.Host ? `${v.VC}/${v.Host}` : v.Server || v.Profile || v.WWPN;
      const h = hosts.get(key) ?? { key, VC: v.VC, Host: v.Host, Server: v.Server || v.Profile };
      if (!h[side]) h[side] = v;
      hosts.set(key, h);
    }
  }
  const both = sides.length === 2;
  const one = [...hosts.values()].filter((h) => both && (!h.A || !h.B));
  // A vHBA UCS has but no MDS logs in: the server runs on one path (bad day: every FI-B vHBA of a domain).
  const isOff = (h: { A?: FIVHBA; B?: FIVHBA }) => sides.some(([side]) => { const v = (h as Record<string, FIVHBA | undefined>)[side]; return !!v && !v.Switch; });
  const off = [...hosts.values()].filter(isOff);
  const rows = sortRows([...hosts.values()].filter((h) => (!f.q || matchText(f.q, h.Host, h.VC, h.Server, h.A?.WWPN, h.B?.WWPN)) && (f.only !== "one" || !both || !h.A || !h.B) && (f.only !== "off" || isOff(h))), f.sort, {
    host: (h) => h.Host || `~${h.Server}`,
  });
  const vhba = (v: FIVHBA | undefined, side: string) => !v ? <td className="crit" title={`No vHBA of this server on FI-${side}: it has one fabric only`}>none</td> : (
    <td>
      <span className="mono" title={v.WWPN}>{v.VHBA || v.WWPN}</span>
      {v.Pinned && <span className="sub">{pinText(v.Pinned)}</span>}
      <span className="sub">{v.Switch ? <Mds sw={v.Switch} port={v.SwitchPort} /> : <b className="crit">not logged in</b>}</span>
    </td>
  );
  return (
    <div className="fz fi">
      <Crumbs steps={[{ label: "Fabric", to: "/fabric" }, { label: "Fabric interconnects", to: "/fabric/fi" }, ...(site ? [{ label: `site ${site}` }] : []), { label: domain }]} />
      <div className="fz-head">
        <div>
          <h1>UCS domain {domain}<small>{[site && `site ${site}`, `${sides.length} fabric interconnect${sides.length === 1 ? "" : "s"}`, `${num(hosts.size)} servers`].filter(Boolean).join(" · ")}</small></h1>
          <p className="purpose">Both <Term k="fi">fabric interconnects</Term> of the domain, their uplinks to the MDS switches, and every server with its path through each.</p>
        </div>
        <div className="fz-acts">
          {sides.map(([side]) => <Link key={side} className="btn sm" to={`/impact?kind=fi&value=${enc(`${domain}/${side}`)}`}>If FI-{side} reboots</Link>)}
        </div>
      </div>
      <StaleNote types={["ucs", "mds"]} switches={[...new Set(sides.flatMap(([, d]) => (d.Uplinks ?? []).map((u) => u.Switch)).filter(Boolean))]} />
      {!both && <p className="note">UCS reports only FI-{sides[0][0]} of this domain.</p>}
      <div className="fi-dom">
        {sides.map(([side, d]) => {
          const v = fiVerdict(d);
          const ups = d.Uplinks ?? [];
          const nums = d.Numbers ?? {};
          return (
            <section key={side} className="pn fadein" aria-labelledby={`fi-dom-${side}`}>
              <div className="ph">
                <h2 id={`fi-dom-${side}`}><Link to={fiLink(domain, side)}>FI-{side}</Link><span className="count">fabric {side}</span></h2>
                <span className={v.tone === "crit" ? "crit" : v.tone === "warn" ? "warn" : "note"}>{v.headline}</span>
              </div>
              <div className="pb note">{num(ups.filter((u) => isUp(u.State)).length)} of {num(ups.length)} uplinks up{(d.PortChannels ?? []).length ? ` · ${(d.PortChannels ?? []).map((p) => `PC ${p.ID} ${p.MembersUp}/${p.Members}`).join(", ")}` : ""} · {num((d.VHBAs ?? []).length)} vHBAs
                {(() => { const l = serverPortsLine(d.ServerPorts ?? []); return l && <> · <Link to={`${fiLink(domain, side)}#fi-sp`} className={l.tone || undefined} title="The FI's server ports: cables to the chassis I/O modules">{l.text}</Link></>; })()}</div>
              {ups.length === 0 ? <div className="pb muted">UCS reports no FC uplinks for this FI.</div> : (
                <div className="scroll">
                  <table className="fi-tbl">
                    <thead><tr><th>Uplink</th><th title="SAN port-channel">PC</th><th>State</th><th className="n">Speed</th><th>MDS port</th><th className="n" title="Load on the MDS port this link lands on, 15 minutes">Load</th></tr></thead>
                    <tbody>
                      {ups.map((u) => {
                        const pc = !u.Switch && u.PortChannel ? (d.PortChannels ?? []).find((x) => x.ID === u.PortChannel && x.Switch && x.SwitchPort) : undefined;
                        const n = nums[u.Port] ?? (u.PortChannel ? nums[`pc-${u.PortChannel}`] : undefined);
                        return (
                          <tr key={u.Port} className={!isUp(u.State) ? "hot" : undefined}>
                            <td><b className="mono">{u.Port}</b></td>
                            <td>{u.PortChannel ? u.PortChannel : <span className="muted">none</span>}</td>
                            <td><State s={u.State} /></td>
                            <td className="n">{speed(u.Speed)}</td>
                            <td>{pc ? <span className="muted">in <Link to={portLink(pc.Switch, pc.SwitchPort)}>{pc.Switch} {pc.SwitchPort}</Link></span> : <Mds sw={u.Switch} port={u.SwitchPort} />}</td>
                            <Load n={n} side="mds" />
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          );
        })}
      </div>
      <section className="pn fadein" aria-labelledby="fi-dom-hosts">
        <div className="ph">
          <h2 id="fi-dom-hosts">Servers<span className="count">{num(hosts.size)}</span></h2>
          {both && <span className={one.length || off.length ? "warn" : "note"}>{[one.length && `${num(one.length)} with a vHBA on one FI only`, off.length && `${num(off.length)} with a vHBA not logged in`].filter(Boolean).join(" · ") || "every server has a vHBA on both FIs"}</span>}
        </div>
        <div className="pb fi-filter">
          <ListFilters f={f} set={(kv) => { set(kv); setMore(100); }} className="solo" clear={["only"]} placeholder="Host, profile or WWPN" count={rows.length !== hosts.size ? `${num(rows.length)} of ${num(hosts.size)}` : undefined}>
            {(both && one.length > 0) || off.length > 0 ? <Chips label="Show" value={f.only} onChange={(x) => set({ only: x })} options={[{ value: "", label: "All", count: hosts.size }, ...(both && one.length ? [{ value: "one", label: "One FI only", count: one.length }] : []), ...(off.length ? [{ value: "off", label: "Not logged in", count: off.length }] : [])]} /> : null}
          </ListFilters>
        </div>
        <div className="scroll">
          <table className="fi-tbl">
            <thead><tr><SortTh id="host" sort={f.sort} onSort={(s) => set({ sort: s })}>ESXi host or server</SortTh>{sides.map(([side]) => <th key={side}>On FI-{side} (vHBA, pinned to, MDS login)</th>)}</tr></thead>
            <tbody>
              {rows.slice(0, more).map((h) => (
                <tr key={h.key} className={both && (!h.A || !h.B) ? "hot" : undefined}>
                  <td>{h.Host ? <Link to={`/hosts/${enc(h.VC)}/${enc(h.Host)}`}>{h.Host}</Link> : <span className="muted" title="Not an HBA of any ESXi host in the vCenter exports">{h.Server || "not ESXi"}</span>}{h.Host && h.Server && <span className="sub">{h.Server}</span>}</td>
                  {sides.map(([side]) => <Fragment key={side}>{vhba(h[side], side)}</Fragment>)}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {rows.length > more && <div className="pb"><button type="button" className="more" onClick={() => setMore(more + 300)}>Show {num(Math.min(300, rows.length - more))} more ({num(rows.length - more)} left)</button></div>}
      </section>
    </div>
  );
}
