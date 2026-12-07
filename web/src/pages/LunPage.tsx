import { useMemo, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, bytes, enc, latState, ms, num, refLink, type DeviceHealth, type DevicePath, type LUNDetail } from "../api";
import { Failed, Loading } from "../components/Status";
import { Spark, useStat } from "../components/Stats";
import { kindTag } from "../components/kindTag";

const verdicts: Record<string, [string, string]> = {
  in_use: ["No, in use", "crit"],
  do_not_delete: ["No, used two ways", "crit"],
  remove_mapping_first: ["Not yet: remove the stale RDM mappings first", "warn"],
  unmask_first: ["Not yet: unmask it from its hosts first", "warn"],
  safe_to_unmask: ["No VMware user found", "ok"],
};

type St = "crit" | "warn" | "ok" | "none";
type Layer = { name: string; where: string; measure: string; now: string; normal: string; st: St; note?: string; primary?: boolean };
const verdictText: Record<St, string> = { crit: "Cause", warn: "Watch", ok: "Normal", none: "No data" };

function med(v: number[]): number | null {
  if (!v.length) return null;
  const s = [...v].sort((a, b) => a - b);
  return s[Math.floor(s.length / 2)];
}
const kilo = (n: number | null | undefined) => (n == null ? "–" : Math.round(n).toLocaleString("en-US"));

function layers(h: DeviceHealth): Layer[] {
  const out: Layer[] = [];
  const g = [...(h.Groups ?? [])].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0];
  const vms = h.VMs ?? [];
  const vNow = med(vms.flatMap((v) => (v.Write.Now == null ? [] : [v.Write.Now])));
  const vNorm = med(vms.flatMap((v) => (v.Write.Normal == null ? [] : [v.Write.Normal])));
  // The host and guest share is what the VMs see above the array.
  const hostNow = vNow != null && g?.Now != null ? Math.max(0, vNow - g.Now) : null;
  const hostNorm = vNorm != null && g?.Normal != null ? Math.max(0, vNorm - g.Normal) : null;
  out.push({
    name: "Guest and host", where: `${num(h.VMsTotal)} VMs (Aria)`, measure: "VM write latency above the array",
    now: ms(hostNow), normal: ms(hostNorm), st: latState(hostNow, hostNorm, h.SlowMs, h.SlowRatio),
  });
  const ports = h.Ports ?? [];
  const util = Math.max(0, ...ports.map((p) => p.Util ?? 0));
  const crc = ports.reduce((s, p) => s + (p.CRC ?? 0), 0);
  const busiest = [...ports].sort((a, b) => (b.Util ?? 0) - (a.Util ?? 0))[0];
  const bad = ports.filter((p) => (p.CRC ?? 0) > 0);
  out.push({
    name: "Fabric", where: ports.length ? `${ports.length} switch ports (MDS)` : "no polled switch port", measure: "Busiest port, CRC errors last hour",
    now: ports.length ? `${Math.round(util * 100)}%, ${num(crc)}` : "–", normal: "under 70%, 0",
    st: !ports.length ? "none" : util >= 0.9 || crc > 100 ? "crit" : util >= 0.7 || crc > 0 ? "warn" : "ok",
    note: bad.length ? `CRC on ${bad.map((p) => `${p.Switch} ${p.Port}`).join(", ")}` : busiest ? `busiest ${busiest.Switch} ${busiest.Port}` : undefined,
  });
  for (const x of h.Groups ?? []) {
    out.push({
      name: "Storage group", where: `${x.Name} (Unisphere)`, measure: "Write response time", now: ms(x.Now), normal: ms(x.Normal),
      st: latState(x.Now, x.Normal, h.SlowMs, h.SlowRatio),
    });
  }
  if (!(h.Groups ?? []).length) out.push({ name: "Array", where: "not polled", measure: "Write response time", now: "–", normal: "–", st: "none" });
  // One cause: the layer that adds the milliseconds. A slow storage group explains the latency before
  // host time does, and link errors only after both; other off-normal layers are shown as "Also off".
  const primary = ["Storage group", "Guest and host", "Fabric"].map((n) => out.find((l) => l.name === n && l.st === "crit")).find(Boolean);
  if (primary) primary.primary = true;
  return out;
}

function Mark({ st, primary }: { st: St; primary?: boolean }) {
  if (st === "crit" && !primary) return <b className="warn" style={{ whiteSpace: "nowrap" }}>◆ Also off</b>;
  const c = st === "crit" ? "crit" : st === "warn" ? "warn" : undefined;
  return <b className={c} style={{ whiteSpace: "nowrap", color: st === "ok" ? "var(--ok)" : st === "none" ? "var(--muted)" : undefined }}>{st === "crit" ? "▲ " : st === "warn" ? "◆ " : st === "ok" ? "● " : ""}{verdictText[st]}</b>;
}

function why(ls: Layer[], h: DeviceHealth, dev: string): string {
  const cause = ls.find((l) => l.primary);
  if (!cause) return `Every layer is within its 4-week normal. Slow is ${h.SlowMs} ms or more and at least ${h.SlowRatio}x normal.`;
  const rest = ls.filter((l) => l !== cause && l.st === "ok").map((l) => l.name.toLowerCase());
  const also = ls.filter((l) => l !== cause && l.st === "crit");
  const tail = also.length ? ` Also off normal: ${also.map((l) => `${l.name.toLowerCase()} (${l.note ?? l.now})`).join(", ")}; worth fixing, but it does not explain the milliseconds.` : "";
  if (cause.name === "Storage group") {
    return `${cause.where.replace(" (Unisphere)", "")} is at ${cause.now} against a normal ${cause.normal}, and ${dev} is in it. ${rest.length ? `The ${rest.join(" and ")} ${rest.length > 1 ? "are" : "is"} normal, so look at the array: what else writes to this group, and its write cache.` : ""}${tail}`;
  }
  if (cause.name === "Fabric") return `A switch port on the path is off normal (${cause.note ?? cause.now}). Check cable and optics, and the other devices on that port.`;
  return `The VMs see ${cause.now} more than the array reports (normal ${cause.normal}), so the time is spent on the hosts: queue depth, a busy host, or a guest problem.`;
}

function Paths({ paths, from, total }: { paths: DevicePath[]; from: number; total: number }) {
  const [host, setHost] = useState("");
  const [fabric, setFabric] = useState("");
  const [all, setAll] = useState(false);
  const hosts = useMemo(() => [...new Set(paths.map((p) => p.Host))].sort(), [paths]);
  const rows = paths.filter((p) => (!host || p.Host === host) && (!fabric || p.Fabric === fabric));
  const shown = all ? rows : rows.slice(0, 12);
  const fabrics = new Map<string, Set<string>>();
  for (const p of paths) if (p.LoggedIn && p.Zoned && p.Sees) fabrics.set(p.Host, (fabrics.get(p.Host) ?? new Set()).add(p.Fabric));
  const oneFabric = hosts.filter((h) => (fabrics.get(h)?.size ?? 0) < 2);
  return (
    <section className="pn" aria-labelledby="h-mask">
      <div className="ph"><h2 id="h-mask">Masking and paths</h2><span className="note">Host HBA to zone to array port, checked against fabric logins</span></div>
      <div className="filters" style={{ border: 0, borderBottom: "1px solid var(--line)", borderRadius: 0 }}>
        <label className="fl">Host
          <select className="sel" value={host} onChange={(e) => setHost(e.target.value)}>
            <option value="">All {hosts.length} hosts</option>
            {hosts.map((h) => <option key={h}>{h}</option>)}
          </select>
        </label>
        <label className="fl">Fabric
          <select className="sel" value={fabric} onChange={(e) => setFabric(e.target.value)}>
            <option value="">A and B</option><option value="A">A</option><option value="B">B</option>
          </select>
        </label>
      </div>
      <div className="scroll">
        <table>
          <thead><tr><th>Host</th><th>Initiator pWWN</th><th>Fabric</th><th>Host port</th><th>Zone</th><th>Array port</th><th>State</th></tr></thead>
          <tbody>
            {shown.map((p, i) => {
              const ok = p.LoggedIn && p.Zoned && p.Sees;
              return (
                <tr key={i} className={ok ? undefined : "hot"}>
                  <td>{p.Host}</td>
                  <td className="mono">{p.WWPN}</td>
                  <td>{p.Fabric || "?"}</td>
                  <td>{p.Switch ? `${p.Switch} ${p.Port}` : <span className="muted">not logged in</span>}</td>
                  <td className="mono">{p.Zone || <span className="muted">none</span>}</td>
                  <td>{p.TargetSwitch ? `${p.TargetSwitch} ${p.TargetPort}` : p.Target ? <span className="mono">{p.Target}</span> : "–"}</td>
                  <td>{ok ? "OK" : <b className="crit">{!p.LoggedIn ? "Not logged in, check HBA" : !p.Zoned ? "Not zoned" : "Host does not see it"}</b>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <div className="pb note">
        Showing {num(shown.length)} of {num(rows.length)} legs, read from {num(from)} of {num(total)} VMs on this device.
        {rows.length > 12 && <> <button type="button" className="linkish" onClick={() => setAll(!all)}>{all ? "Show fewer" : "Show all"}</button></>}
        {oneFabric.length > 0 && <> <b className="warn">{oneFabric.slice(0, 3).join(", ")}{oneFabric.length > 3 ? ` and ${oneFabric.length - 3} more` : ""}</b> reach{oneFabric.length === 1 ? "es" : ""} it on one fabric only: <Link to="/impact">see what an outage would do</Link>.</>}
      </div>
    </section>
  );
}

type DevicePoint = { Time: string; Values: Record<string, number> };

// DeviceNow reads one PowerMax device's last hour from Unisphere when asked.
// Per-device numbers are not pulled in bulk; this goes through the
// collector's queue for that Unisphere and is cached 30 seconds.
function DeviceNow({ naa, dev, powermax }: { naa: string; dev: string; powermax: boolean }) {
  const [on, setOn] = useState(false);
  const q = useQuery({
    queryKey: ["devlat", naa],
    queryFn: ({ signal }) => api<{ Points: DevicePoint[] | null }>(`/api/luns/${enc(naa)}/device-latency`, signal),
    enabled: on,
    retry: false,
  });
  const head = <td><b>Device</b><span className="sub" style={{ textDecoration: "none" }}>{dev}</span></td>;
  if (!powermax) return <tr>{head}<td colSpan={4} className="note">Per-device numbers come from Unisphere; this is not a PowerMax device it reports.</td></tr>;
  if (!on) {
    return (
      <tr>{head}<td colSpan={4}>
        <button type="button" className="btn" onClick={() => setOn(true)}>Read this device's latency now</button>
        <span className="note" style={{ marginLeft: 10 }}>Asks Unisphere for the last hour of this one device. The storage group stands in for it otherwise.</span>
      </td></tr>
    );
  }
  if (q.isPending) return <tr>{head}<td colSpan={4} className="note">Asking Unisphere…</td></tr>;
  if (q.isError) return <tr>{head}<td colSpan={4} className="note">Unisphere did not answer: {(q.error as Error).message}</td></tr>;
  const pts = q.data.Points ?? [];
  const last = pts[pts.length - 1]?.Values ?? {};
  const rt = pts.map((p) => p.Values.ResponseTime ?? 0);
  const peak = rt.length ? Math.max(...rt) : null;
  return (
    <tr>
      {head}
      <td>Response time (device, Unisphere)<span className="sub" style={{ textDecoration: "none" }}>read {ms(last.ReadResponseTime)}, write {ms(last.WriteResponseTime)}, {Math.round(last.IoRate ?? 0)} IOPS</span></td>
      <td className="n">{ms(last.ResponseTime)}</td>
      <td className="n">peak {ms(peak)}</td>
      <td><Spark points={rt} w={120} h={28} /></td>
    </tr>
  );
}

export function LunPage() {
  const { naa = "" } = useParams();
  const q = useQuery({ queryKey: ["lun", naa], queryFn: ({ signal }) => api<LUNDetail>(`/api/luns/${enc(naa)}`, signal) });
  const hq = useQuery({ queryKey: ["lunhealth", naa], queryFn: ({ signal }) => api<DeviceHealth>(`/api/luns/${enc(naa)}/health`, signal), retry: false, refetchInterval: 60_000 });
  const g0 = q.data?.PowerMax && (q.data.PowerMax.StorageGroups ?? [])[0];
  const gs = useStat(g0 ? `${q.data!.PowerMax!.Array}/${g0}` : "", "group");
  if (q.isPending) return <Loading what={naa} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const pm = d.PowerMax;
  const h = hq.data;
  const [vtitle, vtone] = verdicts[d.Delete.Verdict] ?? [d.Delete.Verdict, "warn"];
  const [klabel] = kindTag[d.Kind] ?? [d.Kind];
  const dev = pm ? pm.Device : d.PowerFlex ? d.PowerFlex.Name : `…${d.NAA.slice(-8)}`;
  const title = pm ? `Device ${pm.Device} on ${arrayLabel(pm.Array)}` : d.PowerFlex ? `Volume ${d.PowerFlex.Name} on ${d.PowerFlex.System}` : "LUN";
  const ls = h ? layers(h) : [];
  const g = [...(h?.Groups ?? [])].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0];
  const gst = g ? latState(g.Now, g.Normal, h!.SlowMs, h!.SlowRatio) : "none";
  const vms = h?.VMs ?? [];
  const vmIOPS = vms.reduce((s, v) => s + (v.IOPS.Now ?? 0), 0);
  const maxIOPS = Math.max(1, ...vms.map((v) => v.IOPS.Now ?? 0));
  const legs = h?.Paths ?? [];
  const okLegs = legs.filter((p) => p.LoggedIn && p.Zoned && p.Sees).length;
  const ds = d.DatastoreRefs ?? [];
  const busy = vmIOPS > 0;
  const blockers = [
    ...(ds.length ? [`Mounted in vCenter as datastore ${ds.map((x) => x.split("/")[1]).join(", ")}, ${num(d.VMs)} VMs`] : []),
    ...((d.RDMVMRefs ?? []).length ? [`RDM of ${(d.RDMVMRefs ?? []).slice(0, 3).map((x) => x.split("/")[1]).join(", ")}${(d.RDMVMRefs ?? []).length > 3 ? ` and ${(d.RDMVMRefs ?? []).length - 3} more` : ""}`] : []),
    ...((d.PVCs ?? []).length ? [`OpenShift volume ${(d.PVCs ?? []).map((p) => p.Claim || p.PV).join(", ")}`] : []),
    ...(busy ? [`Active I/O: ${kilo(vmIOPS)} write IOPS from its VMs now`] : []),
  ];
  const passes = [
    ...(ds.length ? [] : ["Not a VMware datastore"]),
    ...((d.RDMVMRefs ?? []).length ? [] : ["Not used as an RDM by any VM"]),
    ...(d.OpenShift && !(d.PVCs ?? []).length ? ["Not an OpenShift persistent volume"] : []),
  ];
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to="/luns">LUNs and devices</Link>{pm && <> / <Link to={`/luns?array=${enc(pm.Array)}`}>{arrayLabel(pm.Array)}</Link></>} / <b>{dev}</b>
      </nav>
      <div className="pagehead">
        <div>
          <h1>{title}</h1>
          <p className="note" style={{ margin: "4px 0 10px" }}>
            <span className="mono">{d.NAA}</span> · {klabel}{d.SizeBytes ? ` · ${bytes(d.SizeBytes)}` : ""}{pm?.Name ? ` · ${pm.Name}` : ""}
            {d.RDMNoHosts && <> · <b className="crit">stale RDM, no host sees it</b></>}
          </p>
          <div className="ents">
            {pm && <Link className="ent" to={`/luns?array=${enc(pm.Array)}`}><small>Array</small><b>{arrayLabel(pm.Array)}</b></Link>}
            {(pm?.StorageGroups ?? []).map((sg) => <Link key={sg} className="ent" to="/heatmap"><small>Storage group</small><b>{sg}</b></Link>)}
            {ds.slice(0, 2).map((x) => <span key={x} className="ent static"><small>Datastore</small><b>{x.split("/")[1]}</b></span>)}
            {d.PowerFlex && <span className="ent static"><small>Pool</small><b>{d.PowerFlex.Pool}</b></span>}
            {pm && <span className="ent static"><small>Unisphere</small><b>{pm.Unisphere}</b></span>}
          </div>
        </div>
        <button type="button" className="btn" onClick={() => navigator.clipboard?.writeText(d.NAA)}>Copy NAA</button>
      </div>

      <section className="kpis" aria-label="Now">
        <div className={`kpi ${gst === "crit" ? "crit" : gst === "warn" ? "warn" : ""}`}>
          <small className="note">Write response, storage group</small>
          <b>{g ? ms(g.Now) : "–"}</b>
          <span>{g ? <>4-week normal {ms(g.Normal)}. <a href="#why">See why</a></> : hq.isError ? "metrics not reachable" : "not polled"}</span>
        </div>
        <div className="kpi">
          <small className="note">Host IOPS, storage group</small>
          <b>{kilo(g?.IOPS)}</b>
          <span>4-week normal {kilo(h?.IOPSNormal)}</span>
        </div>
        <div className="kpi">
          <small className="note">Users</small>
          <b>{num(d.VMs)}</b>
          <span>VMs on {num(d.Hosts)} hosts{(d.PVCs ?? []).length ? `, ${(d.PVCs ?? []).length} PVCs` : ""}</span>
        </div>
        <div className={`kpi ${legs.length && okLegs < legs.length ? "warn" : ""}`}>
          <small className="note">Paths</small>
          <b>{legs.length ? `${num(okLegs)} / ${num(legs.length)}` : "–"}</b>
          <span>host-to-array legs working</span>
        </div>
      </section>

      {h && (
        <section className="pn" id="why" aria-labelledby="h-why">
          <div className="ph"><h2 id="h-why">Why {g ? ms(g.Now) : "this latency"}</h2><span className="note">Every layer checked against its 4-week normal</span></div>
          <div className={`callout ${ls.some((l) => l.st === "crit") ? "crit" : "ok"}`} style={{ margin: "14px 18px 0", borderRadius: 8 }}>
            <div><p style={{ fontSize: 15 }}>{why(ls, h, dev)}</p></div>
          </div>
          <div className="cols" style={{ padding: "6px 0 0" }}>
            <div className="scroll">
              <table>
                <thead><tr><th>Layer</th><th>Measure</th><th className="n">Now</th><th className="n">Normal</th><th>Verdict</th></tr></thead>
                <tbody>
                  {ls.map((l, i) => (
                    <tr key={i} className={l.primary ? "hot" : undefined}>
                      <td><b>{l.name}</b><span className="sub" style={{ textDecoration: "none" }}>{l.where}</span></td>
                      <td>{l.measure}{l.note && <span className="sub" style={{ textDecoration: "none" }}>{l.note}</span>}</td>
                      <td className={`n ${l.primary ? "crit" : l.st === "crit" ? "warn" : ""}`}>{l.now}</td>
                      <td className="n">{l.normal}</td>
                      <td><Mark st={l.st} primary={l.primary} /></td>
                    </tr>
                  ))}
                  <DeviceNow naa={d.NAA} dev={dev} powermax={!!pm} />
                </tbody>
              </table>
              {gs.data?.Spark && (
                <div className="pb">
                  <small className="note">Storage group write response, last 24 hours</small>
                  <Spark points={gs.data.Spark} state={gst} w={520} h={70} />
                </div>
              )}
            </div>
            <div className="scroll">
              <table>
                <thead><tr><th>VMs writing to it (Aria)</th><th>Write IOPS now</th><th className="n">Normal</th><th className="n">Latency</th></tr></thead>
                <tbody>
                  {vms.map((v) => {
                    const st = latState(v.Write.Now, v.Write.Normal, h.SlowMs, h.SlowRatio);
                    const up = v.IOPS.Now != null && v.IOPS.Normal != null && v.IOPS.Now > 1.5 * v.IOPS.Normal;
                    return (
                      <tr key={v.VC + v.Name}>
                        <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link><span className="sub" style={{ textDecoration: "none" }}>{v.Host}</span></td>
                        <td style={{ minWidth: 160 }}>
                          <span style={{ display: "inline-block", verticalAlign: "middle", height: 10, borderRadius: 2, marginRight: 8, width: `${Math.max(2, ((v.IOPS.Now ?? 0) / maxIOPS) * 90)}px`, background: up ? "var(--critical)" : "#cbbfb0" }} />
                          <b>{kilo(v.IOPS.Now)}</b>
                        </td>
                        <td className="n">{kilo(v.IOPS.Normal)}</td>
                        <td className={`n ${st === "crit" ? "crit" : st === "warn" ? "warn" : ""}`}>{ms(v.Write.Now)}</td>
                      </tr>
                    );
                  })}
                  {!vms.length && <tr><td colSpan={4} className="note">No VM uses it.</td></tr>}
                </tbody>
              </table>
              {h.VMsTotal > vms.length && <p className="pb note" style={{ margin: 0 }}>The busiest {vms.length} of {num(h.VMsTotal)} VMs.</p>}
            </div>
          </div>
        </section>
      )}

      <div className="cols">
        <section className="pn" aria-labelledby="h-del">
          <div className="ph"><h2 id="h-del">Removal check</h2><span className={`status ${vtone === "ok" ? "ok" : vtone === "warn" ? "warn" : ""}`}>{vtitle}{blockers.length ? `, ${blockers.length} blocker${blockers.length > 1 ? "s" : ""}` : ""}</span></div>
          <ul className="rows">
            <li><span>{d.Delete.Reason}</span><span /></li>
            {blockers.map((b) => <li key={b}><span><b className="crit">✕ </b>{b}</span><span /></li>)}
            {passes.map((b) => <li key={b}><span><b style={{ color: "var(--ok)" }}>✓ </b>{b}</span><span /></li>)}
            <li><span className="note">Checked: {d.Delete.Checked.join("; ")}. Not covered yet: {d.Delete.Missing.join(", ")}.</span><span /></li>
          </ul>
        </section>
        <section className="pn" aria-labelledby="h-cons">
          <div className="ph"><h2 id="h-cons">Consumers</h2><span className="note">vCenter, OpenShift, PowerFlex</span></div>
          <table>
            <thead><tr><th>Consumer</th><th>Name</th><th>Detail</th></tr></thead>
            <tbody>
              <tr><td>Datastore</td><td>{ds.length ? ds.map((x) => <span key={x}>{x.split("/")[1]} </span>) : <span className="muted">none</span>}</td><td>{ds.length ? ds.map((x) => x.split("/")[0]).join(", ") : ""}</td></tr>
              <tr><td>VMs</td><td><Refs kind="vm" refs={d.VMRefs} max={3} /></td><td>{num(d.VMs)} in total</td></tr>
              <tr><td>Hosts</td><td><Refs kind="host" refs={d.HostRefs} max={3} /></td><td>{num(d.Hosts)} see it</td></tr>
              <tr><td>RDM</td><td><Refs kind="vm" refs={d.RDMVMRefs} max={3} /></td><td>{(d.RDMVMRefs ?? []).length ? `${(d.RDMVMRefs ?? []).length} VMs` : ""}</td></tr>
              <tr><td>OpenShift PV</td><td>{(d.PVCs ?? []).length ? (d.PVCs ?? []).map((p) => `${p.Cluster}/${p.Claim || p.PV}`).join(", ") : <span className="muted">{d.OpenShift ? "none" : "not polled"}</span>}</td><td>{(d.PVCs ?? []).map((p) => (p.Pods ?? []).join(", ")).join("; ")}</td></tr>
              {d.PowerFlex && <tr><td>PowerFlex SDCs</td><td>{(d.PowerFlex.SDCs ?? []).slice(0, 4).map((m) => m.SDC).join(", ") || <span className="muted">none</span>}</td><td>{(d.PowerFlex.SDCs ?? []).length} mapped</td></tr>}
            </tbody>
          </table>
        </section>
      </div>

      {legs.length > 0 && h && <Paths paths={legs} from={h.PathsFrom} total={h.VMsTotal} />}
    </>
  );
}

function Refs({ kind, refs, max }: { kind: string; refs: string[] | null; max: number }) {
  const r = refs ?? [];
  if (!r.length) return <span className="muted">none</span>;
  return <>{r.slice(0, max).map((x, i) => <span key={x}>{i ? ", " : ""}<Link to={refLink(kind, x)}>{x.split("/")[1] ?? x}</Link></span>)}{r.length > max ? `, +${num(r.length - max)}` : ""}</>;
}
