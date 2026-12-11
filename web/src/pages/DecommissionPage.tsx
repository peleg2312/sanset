import "./storage.css";
import { useEffect, useState, type ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  api, arrayHref, arrayLabel, bytes, enc, fmtTime, ioWords, num, objLink, qs, refLink,
  type DecomDevice, type DecomResp,
} from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { FilterInput } from "../components/FilterInput";
import { ExportCSV } from "../components/ExportCSV";

const verdictWord: Record<string, string> = { empty: "Empty", not_yet: "Not yet", cannot_tell: "Cannot tell" };
const verdictTone: Record<string, string> = { empty: "ok", not_yet: "warn", cannot_tell: "crit" };
const TABS = ["devices", "vms", "pvs", "hosts", "masking", "zones", "ports", "replication"] as const;
const kindWord: Record<string, string> = {
  vm: "VM", pv: "OpenShift PV", hosts: "ESXi hosts", mask: "Masking", zone: "Zone", paths: "Live paths",
  replication: "Replication", snapshots: "Snapshots", devices: "Devices",
};

/** The page of one device of the array, by platform. */
function devHref(p: string, array: string, d: DecomDevice): string | undefined {
  if (d.NAA) return refLink("lun", d.NAA);
  if (p === "powerflex") return objLink("pflex-volume", { system: array, volume: d.Ref });
  if (p === "ontap") {
    const [svm, volume] = d.Ref.split("/");
    return objLink("netapp-volume", { cluster: array, svm, volume });
  }
  if (p === "vast") return objLink("vast-volume", { cluster: array, volume: d.Ref });
  return undefined;
}

/** A group (storage group, svm/volume, pool) of a device, linked to its object page. */
function groupLink(p: string, array: string, g: string): ReactNode {
  if (p === "powermax") return <Link to={objLink("pmax-sg", { array, sg: g })}>{g}</Link>;
  if (p === "ontap") {
    const [svm, volume] = g.split("/");
    return <Link to={objLink("netapp-volume", { cluster: array, svm, volume })}>{g}</Link>;
  }
  if (p === "powerflex") return <Link to={objLink("pflex-pool", { system: array, pool: g })}>{g}</Link>;
  return g;
}

/**
 * Can this array be decommissioned? Everything still on it, grouped by owner with the next step, and the data
 * SANset could not read. docs/decommission.md.
 */
export function DecommissionPage() {
  const { name = "" } = useParams();
  const [{ platform, tab, f }, set] = useUrlState({ platform: "", tab: "devices", f: "" });
  const q = useQuery({
    queryKey: ["decommission", name, platform],
    queryFn: ({ signal }) => api<DecomResp>(`/api/arrays/${enc(name)}/decommission${qs({ platform })}`, signal),
    refetchInterval: 300_000,
  });
  if (q.isPending) return <Loading what={`the decommission check of ${arrayLabel(name)}`} />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const c = d.Counts;
  const cur = (TABS as readonly string[]).includes(tab) ? tab : "devices";
  return (
    <div className="ar decom">
      <Link className="ar-back" to={arrayHref(d.Name, undefined, d.Platform)}>‹ {arrayLabel(d.Name)}</Link>
      <div className="ar-head">
        <h1>Decommission check<small>{arrayLabel(d.Name)}{d.Site ? ` · ${d.Site}` : ""}</small></h1>
        <div className="ar-acts">
          <Link className="btn sm" to="/migrations">Migrations</Link>
        </div>
        <Purpose text="Everything that still uses this array, who owns it and the next step. Empty only when nothing is presented, zoned or replicated and every device had no I/O for the whole window." />
      </div>
      <div className={`callout decom-verdict ${verdictTone[d.Verdict] ?? ""}`} role="status">
        <b>{verdictWord[d.Verdict] ?? d.Verdict}</b> <span>{d.Headline}</span>
      </div>
      {d.Missing.length > 0 && (
        <section className="pn decom-missing">
          <div className="ph"><h2>Not read<span className="count">{num(d.Missing.length)}</span></h2></div>
          <ul className="decom-list">{d.Missing.map((m) => <li key={m}>SANset could not read {m}.</li>)}</ul>
        </section>
      )}
      <div className="st-kpis ar-kpis">
        <Kpi head="VMs" n={c.vms} sub={c.pvs ? `${num(c.pvs)} OpenShift PVs` : "no OpenShift PV"} go={() => set({ tab: "vms" })} />
        <Kpi head="ESXi hosts" n={c.hosts} sub="see its devices" go={() => set({ tab: "hosts" })} />
        <Kpi head="Masking" n={c.masks} sub={d.Platform === "powerflex" ? "SDC mappings" : d.Platform === "ontap" ? "igroup maps" : "masking views"} go={() => set({ tab: "masking" })} />
        <Kpi head="Zones" n={c.zones} sub={d.Ports.length ? `${num(d.Ports.length)} FC ports` : "no FC port"} go={() => set({ tab: "zones" })} />
        <Kpi head="Replication" n={c.replication ?? 0} sub="SRDF or SnapMirror pairs" go={() => set({ tab: "replication" })} />
        <Kpi head="Snapshots" n={c.snapshots ?? 0} sub="snapshot sets that hold its data" go={() => set({ tab: "replication" })} />
        <Kpi head="Devices" n={c.devices} tone={c.io_busy ? "warn" : ""}
          sub={`${num(c.io_busy ?? 0)} busy · ${num(c.io_quiet ?? 0)} quiet · ${num(c.io_idle ?? 0)} idle ${d.IdleDays}d`} go={() => set({ tab: "devices" })} />
      </div>
      {d.Owners.length > 0 && (
        <section className="pn">
          <div className="ph"><h2>Not yet, by owner<span className="count">{num(c.not_yet ?? 0)}</span></h2></div>
          {d.Owners.map((o) => (
            <details key={o.Owner} className="decom-owner" open={d.Owners.length === 1}>
              <summary><b>{o.Owner}</b> <span className="muted">{o.By === "name" ? "owner rule · " : o.By === "use" ? "uses it · " : o.By === "team" && !/\bteam$/i.test(o.Owner) ? "team · " : ""}{num(o.Count)} to do</span></summary>
              <div className="scroll">
                <table className="st-tbl st-1l fixed">
                  <colgroup><col style={{ width: "11%" }} /><col style={{ width: "24%" }} /><col style={{ width: "25%" }} /><col /></colgroup>
                  <thead><tr><th>What</th><th>Object</th><th>Detail</th><th>Next step</th></tr></thead>
                  <tbody>
                    {o.Items.slice(0, 50).map((it, i) => (
                      <tr key={i}>
                        <td>{kindWord[it.Kind] ?? it.Kind}</td>
                        <td title={it.Object}>{it.Kind === "vm" ? <Link to={refLink("vm", it.Object)}>{it.Object}</Link> : it.Kind === "paths" ? <Link to={refLink("host", it.Object)}>{it.Object}</Link> : it.Object}</td>
                        <td className="note" title={it.Detail}>{it.Detail}</td>
                        <td className="note decom-next" title={it.Next}>{it.Next}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
              {o.Count > 50 && <div className="st-foot"><span>{num(o.Count)} to do; first 50 shown here. Every device is in the Devices tab below, with filters and Export CSV.</span></div>}
            </details>
          ))}
        </section>
      )}
      <section className="pn ar-tabs">
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label="What is on it">
            {TABS.map((k) => (
              <button key={k} role="tab" type="button" aria-selected={cur === k} onClick={() => set({ tab: k })}>{tabLabel(k, d)}</button>
            ))}
          </div>
          <div className="tools"><FilterInput className="inp sm" type="search" placeholder="Filter" aria-label="Filter the list" value={f} onCommit={(v) => set({ f: v })} /></div>
        </div>
        <div role="tabpanel" className="fadein" key={cur}>{cur === "devices" ? <DevicePages d={d} f={f.trim().toLowerCase()} platform={platform} /> : <Tab d={d} tab={cur} f={f.trim().toLowerCase()} />}</div>
      </section>
      <p className="note">Checked: {d.Checked.join("; ") || "nothing"}. As of {fmtTime(d.At)}. SANset changes nothing.</p>
    </div>
  );
}

function tabLabel(k: string, d: DecomResp): string {
  const n: Record<string, number> = {
    devices: d.Counts.devices ?? 0, vms: d.Counts.vms ?? 0, pvs: d.Counts.pvs ?? 0, hosts: d.Counts.hosts ?? 0, masking: d.Masks.length,
    zones: d.Counts.zones ?? 0, ports: d.Ports.length, replication: d.Repl.length + d.Snapshots.length,
  };
  const w: Record<string, string> = { devices: "Devices", vms: "VMs", pvs: "PVs", hosts: "Hosts", masking: "Masking", zones: "Zones", ports: "Ports and logins", replication: "Replication" };
  return `${w[k]} ${num(n[k])}`;
}

function Kpi({ head, n, sub, tone = "", go }: { head: string; n: number | undefined; sub: string; tone?: string; go: () => void }) {
  return (
    <button type="button" className={`kpi ${n ? tone || "warn" : ""}`} onClick={go}>
      <small className="ar-kh">{head}</small><b>{num(n ?? 0)}</b><span>{sub}</span>
    </button>
  );
}

type DevPage = { Rows: DecomResp["Devices"]; Total: number; All: number; Offset: number };
const IO_FILTERS: [string, string][] = [["", "All"], ["busy", "Busy"], ["quiet", "Quiet"], ["idle", "Idle"], ["other", "No data or short"]];

/** Every device of the array, 100 a page from the server (api/decom_devices.go), filtered by I/O and text, with Export CSV of all that match. */
function DevicePages({ d, f, platform }: { d: DecomResp; f: string; platform: string }) {
  const [io, setIO] = useState("");
  const [off, setOff] = useState(0);
  useEffect(() => setOff(0), [io, f]);
  const path = `/api/arrays/${enc(d.Name)}/decommission/devices${qs({ platform, io, q: f })}`;
  const q = useQuery({
    queryKey: ["decom-devices", d.Name, platform, io, f, off],
    queryFn: ({ signal }) => api<DevPage>(`${path}${path.includes("?") ? "&" : "?"}offset=${off}&limit=100`, signal),
    placeholderData: (prev) => prev,
  });
  const c = d.Counts;
  const count: Record<string, number | undefined> = { "": c.devices, busy: c.io_busy, quiet: c.io_quiet, idle: c.io_idle };
  const pg = q.data;
  return (
    <>
      <div className="st-foot" style={{ justifyContent: "flex-start" }}>
        <span className="seg" role="group" aria-label="Devices by I/O">
          {IO_FILTERS.map(([k, w]) => <button key={k} type="button" aria-pressed={io === k} onClick={() => setIO(k)}>{w}{count[k] != null ? ` ${num(count[k] ?? 0)}` : ""}</button>)}
        </span>
        <ExportCSV path={path} total={pg?.Total} what="devices" />
      </div>
      {q.isError ? <Failed error={q.error} onRetry={() => q.refetch()} /> : !pg ? <Loading what="the devices" /> : (
        <>
          <DeviceTable d={d} rows={pg.Rows ?? []} />
          <div className="st-foot">
            <span>{num(pg.Total)} devices{pg.Total !== pg.All ? ` match (of ${num(pg.All)})` : ""}; {pg.Rows?.length ? `${num(pg.Offset + 1)}–${num(pg.Offset + pg.Rows.length)} shown` : "none"}</span>
            <span>
              <button type="button" className="more" disabled={off === 0} onClick={() => setOff(Math.max(0, off - 100))}>Previous 100</button>{" "}
              <button type="button" className="more" disabled={pg.Offset + (pg.Rows?.length ?? 0) >= pg.Total} onClick={() => setOff(off + 100)}>Next 100</button>
            </span>
          </div>
        </>
      )}
    </>
  );
}

function DeviceTable({ d, rows }: { d: DecomResp; rows: DecomResp["Devices"] }) {
  const p = d.Platform, a = d.Name;
  return (
    <div className="scroll"><table className="st-tbl st-1l">
      <thead><tr><th>Device</th><th>Group</th><th className="n">Size</th><th>I/O</th><th className="n">Hosts</th><th className="n">VMs</th><th className="n">Masked</th><th>Owner</th></tr></thead>
      <tbody>{rows.map((x) => {
        const href = devHref(p, a, x);
        return (
          <tr key={x.Ref}>
            <td>{href ? <Link to={href}>{x.Ref}</Link> : x.Ref}{x.Snapshot ? <span className="sub">snapshot</span> : null}{x.Datastores?.length ? <span className="sub">{x.Datastores.join(", ")}</span> : null}</td>
            <td>{(x.Groups ?? []).map((g, i) => <span key={g}>{i ? ", " : ""}{groupLink(p, a, g)}</span>)}</td>
            <td className="n">{bytes(x.Bytes)}</td>
            <td className={x.IO === "busy" ? "warn" : x.IO === "idle" ? "" : "note"} title={x.IOScope === "group" ? "From its storage group's numbers: the array gives no per-device numbers" : undefined}>{ioWords(x, d.IdleDays)}{x.IOScope === "group" ? " (group)" : ""}</td>
            <td className="n">{num(x.Hosts)}</td><td className="n">{num(x.VMs)}{x.PVs ? ` + ${num(x.PVs)} PV` : ""}</td><td className="n">{num(x.Masked)}</td>
            <td>{x.Owner}</td>
          </tr>
        );
      })}</tbody>
    </table></div>
  );
}

function Cut({ d, list }: { d: DecomResp; list: string }) {
  const n = d.Truncated?.[list];
  return n ? <div className="st-foot"><span>First 500 of {num(n)}.</span></div> : null;
}

function Tab({ d, tab, f }: { d: DecomResp; tab: string; f: string }) {
  const has = (...v: (string | number | undefined | null)[]) => !f || v.join(" ").toLowerCase().includes(f);
  const p = d.Platform, a = d.Name;
  switch (tab) {
    case "vms":
      return (<><div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>VM</th><th>Cluster</th><th>Host</th><th>Datastores on it</th><th className="n">RDMs</th></tr></thead>
        <tbody>{d.VMs.filter((v) => has(v.VC, v.Name, v.Cluster, v.Host)).map((v) => (
          <tr key={v.VC + v.Name}>
            <td><Link to={refLink("vm", `${v.VC}/${v.Name}`)}>{v.Name}</Link><span className="sub">{v.VC}</span></td><td>{v.Cluster}</td>
            <td><Link to={refLink("host", `${v.VC}/${v.Host}`)}>{v.Host}</Link></td>
            <td>{(v.Datastores ?? []).map((ds, i) => <span key={ds}>{i ? ", " : ""}<Link to={objLink("datastore", { vc: v.VC, name: ds })}>{ds}</Link></span>)}</td>
            <td className="n">{num(v.RDMs)}</td>
          </tr>))}</tbody></table></div><Cut d={d} list="VMs" /></>);
    case "pvs":
      return d.PVs.length === 0 ? <div className="empty">No OpenShift PV on it.</div> : (<div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>Claim</th><th>Cluster</th><th>PV</th><th>Phase</th><th className="n">Pods</th><th>Device</th></tr></thead>
        <tbody>{d.PVs.filter((v) => has(v.Cluster, v.Name, v.Claim)).map((v) => (
          <tr key={v.Cluster + v.Name}><td><Link to={objLink("ocp-pvc", { cluster: v.Cluster, pv: v.Name })}>{v.Claim || v.Name}</Link></td><td>{v.Cluster}</td><td>{v.Name}</td><td>{v.Phase}</td><td className="n">{num(v.Pods)}</td><td className="mono">{v.Device}</td></tr>))}</tbody></table></div>);
    case "hosts":
      return (<><div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>Host</th><th>Cluster</th><th className="n">Devices it sees</th><th className="n">VMs on it</th></tr></thead>
        <tbody>{d.Hosts.filter((h) => has(h.VC, h.Host, h.Cluster)).map((h) => (
          <tr key={h.VC + h.Host}><td><Link to={refLink("host", `${h.VC}/${h.Host}`)}>{h.Host}</Link><span className="sub">{h.VC}</span></td><td>{h.Cluster}</td><td className="n">{num(h.Devices)}</td><td className="n">{num(h.VMs)}</td></tr>))}</tbody></table></div>
        {d.ESXPaths.length > 0 && <p className="note">{num(d.ESXPaths.length)} hosts have live FC paths to its ports (vCenter source).</p>}<Cut d={d} list="Hosts" /></>);
    case "masking":
      return d.Masks.length === 0 ? <div className="empty">{d.Missing.some((m) => /masking|LUN maps/.test(m)) ? "Masking was not read for this array." : "Nothing is presented."}</div> : (<div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>Kind</th><th>Name</th><th>Group</th><th className="n">Devices</th><th className="n">Initiators</th><th>Hosts</th></tr></thead>
        <tbody>{d.Masks.filter((m) => has(m.Name, m.Group, (m.Hosts ?? []).join(" "))).map((m) => (
          <tr key={m.Kind + m.Name}><td>{m.Kind}</td><td>{m.Name}</td><td>{m.Group ? groupLink(p, a, m.Group) : m.Ports ?? ""}</td><td className="n">{num(m.Devices)}</td><td className="n">{num(m.Initiators)}</td><td className="note">{(m.Hosts ?? []).join(", ")}</td></tr>))}</tbody></table></div>);
    case "zones":
      return d.Zones.length === 0 ? <div className="empty">{d.Ports.length ? "No active zone holds its ports." : "No FC port known for it."}</div> : (<><div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>Zone</th><th>Fabric</th><th>Its ports</th><th>Hosts</th><th className="n">Logged in</th></tr></thead>
        <tbody>{d.Zones.filter((z) => has(z.Name, z.Fabric, (z.Hosts ?? []).join(" "))).map((z) => (
          <tr key={z.Site + z.Fabric + z.VSAN + z.Name}>
            <td><Link to={objLink("mds-zone", { fabric: z.Fabric, fsite: z.Site || undefined, vsan: String(z.VSAN), name: z.Name })}>{z.Name}</Link></td>
            <td>{z.Site ? `${z.Site} ` : ""}{z.Fabric} · VSAN {z.VSAN}</td><td>{(z.ArrayPorts ?? []).join(", ")}</td>
            <td className="note">{(z.Hosts ?? []).length ? (z.Hosts ?? []).join(", ") : `${num((z.Initiators ?? []).length)} other members`}</td>
            <td className="n">{num(z.LoggedIn)} of {num((z.Initiators ?? []).length)}</td>
          </tr>))}</tbody></table></div><Cut d={d} list="Zones" /></>);
    case "ports":
      return d.Ports.length === 0 ? <div className="empty">No FC port known for it{p === "powerflex" || p === "vast" ? ": it serves its hosts over IP" : ""}.</div> : (<div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>Port</th><th>WWPN</th><th>Logged in at</th><th className="n">Zones</th><th className="n">Zoned hosts logged in</th></tr></thead>
        <tbody>{d.Ports.filter((x) => has(x.Port, x.WWPN, x.Switch)).map((x) => (
          <tr key={x.WWPN}><td>{p === "powermax" ? <Link to={objLink("pmax-port", { array: a, port: x.Port })}>{x.Port}</Link> : x.Port}</td><td className="mono">{x.WWPN}</td>
            <td>{x.Switch ? <Link to={`/fabric/${enc(x.Switch)}`}>{x.Switch} {x.SwPort}</Link> : <span className="muted">not logged in</span>}{x.Fabric ? <span className="sub">fabric {x.Fabric}</span> : null}</td>
            <td className="n">{num(x.Zones)}</td><td className="n">{num(x.ZonedLoggedIn)}</td></tr>))}</tbody></table></div>);
    default:
      return d.Repl.length + d.Snapshots.length === 0 ? <div className="empty">{d.Missing.some((m) => /replication|SRDF|SnapMirror/i.test(m)) ? "Replication was not fully read: see Not read above." : "No replication and no snapshots."}</div> : (<div className="scroll"><table className="st-tbl st-1l">
        <thead><tr><th>Kind</th><th>Object</th><th>With</th><th>State</th></tr></thead>
        <tbody>
          {d.Repl.map((r) => <tr key={r.Kind + r.System + r.Object + r.Group}><td>{r.Kind === "srdf" ? "SRDF" : "SnapMirror"}</td><td>{r.Object}</td><td>{r.Kind === "srdf" ? arrayLabel(r.System === a ? r.Remote : r.System) : r.Source}</td><td>{r.State || r.Problem}</td></tr>)}
          {d.Snapshots.map((s) => <tr key={s.Kind + s.Object}><td>{s.Kind} snapshots</td><td>{s.Object}</td><td /><td>{num(s.Count)}</td></tr>)}
        </tbody></table></div>);
  }
}
