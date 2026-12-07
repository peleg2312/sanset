import { lunHealthQ, lunQ } from "../queries";
import "./storage.css";
import { useMemo, useState, type ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, bytes, enc, latState, ms, num, platformName, platformOf, refLink, type DeviceHealth, type DevicePath } from "../api";
import { Failed, Loading } from "../components/Status";
import { median, Spark, useStat } from "../components/Stats";
import { kindTag } from "../components/kindTag";
import { PathChanges } from "../components/ChangeList";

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

function layers(h: DeviceHealth, platform: "powermax" | "powerflex" | "other"): Layer[] {
  const out: Layer[] = [];
  const g = [...(h.Groups ?? [])].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0];
  const vms = h.VMs ?? [];
  const vNow = med(vms.flatMap((v) => (v.Write.Now == null ? [] : [v.Write.Now])));
  const vNorm = med(vms.flatMap((v) => (v.Write.Normal == null ? [] : [v.Write.Normal])));
  if (g) {
    // The host and guest share is what the VMs see above the array.
    const hostNow = vNow != null && g.Now != null ? Math.max(0, vNow - g.Now) : null;
    const hostNorm = vNorm != null && g.Normal != null ? Math.max(0, vNorm - g.Normal) : null;
    out.push({
      name: "Guest and host", where: `${num(h.VMsTotal)} VMs (Aria)`, measure: "VM write latency above the array",
      now: ms(hostNow), normal: ms(hostNorm), st: latState(hostNow, hostNorm, h.SlowMs, h.SlowRatio),
    });
  } else {
    // No array numbers for this device: the VMs' own latency is the whole picture.
    out.push({
      name: "VMs", where: `${num(h.VMsTotal)} VMs (Aria)`, measure: "VM write latency, median",
      now: ms(vNow), normal: ms(vNorm), st: latState(vNow, vNorm, h.SlowMs, h.SlowRatio),
    });
  }
  const ports = h.Ports ?? [];
  // PowerFlex runs over IP, so it has no fabric layer.
  if (platform !== "powerflex" || ports.length) {
    const util = Math.max(0, ...ports.map((p) => p.Util ?? 0));
    const crc = ports.reduce((s, p) => s + (p.CRC ?? 0), 0);
    const busiest = [...ports].sort((a, b) => (b.Util ?? 0) - (a.Util ?? 0))[0];
    const bad = ports.filter((p) => (p.CRC ?? 0) > 0);
    out.push({
      name: "Fabric", where: ports.length ? `${ports.length} switch ports (MDS)` : "no polled switch port", measure: "Busiest port, CRC last hour",
      now: ports.length ? `${Math.round(util * 100)}%, ${num(crc)}` : "–", normal: "under 70%, 0",
      st: !ports.length ? "none" : util >= 0.9 || crc > 100 ? "crit" : util >= 0.7 || crc > 0 ? "warn" : "ok",
      note: bad.length ? `CRC on ${bad.map((p) => `${p.Switch} ${p.Port}`).join(", ")}` : busiest ? `busiest ${busiest.Switch} ${busiest.Port}` : undefined,
    });
  }
  for (const x of h.Groups ?? []) {
    out.push({
      name: "Storage group", where: `${x.Name} (Unisphere)`, measure: "Write response time", now: ms(x.Now), normal: ms(x.Normal),
      st: latState(x.Now, x.Normal, h.SlowMs, h.SlowRatio),
    });
  }
  if (!(h.Groups ?? []).length && platform === "powermax") out.push({ name: "Array", where: "not polled", measure: "Write response time", now: "–", normal: "–", st: "none" });
  // One cause: the layer that adds the milliseconds. A slow storage group explains the latency before
  // host time does, and link errors only after both; other off-normal layers are shown as "Also off".
  const primary = ["Storage group", "Guest and host", "VMs", "Fabric"].map((n) => out.find((l) => l.name === n && l.st === "crit")).find(Boolean);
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
  if (!cause) return `Every layer is within its 4-week normal (slow is ${h.SlowMs} ms or more and ${h.SlowRatio}x normal).`;
  const rest = ls.filter((l) => l !== cause && l.st === "ok").map((l) => l.name.toLowerCase());
  const also = ls.filter((l) => l !== cause && l.st === "crit");
  const tail = also.length ? ` Also off normal: ${also.map((l) => `${l.name.toLowerCase()} (${l.note ?? l.now})`).join(", ")}; worth fixing, but it does not explain the milliseconds.` : "";
  if (cause.name === "Storage group") {
    return `${cause.where.replace(" (Unisphere)", "")} is at ${cause.now} against a normal ${cause.normal}, and ${dev} is in it. ${rest.length ? `The ${rest.join(" and ")} ${rest.length > 1 ? "are" : "is"} normal, so look at the array: what else writes to this group, and its write cache.` : ""}${tail}`;
  }
  if (cause.name === "VMs") return `The VMs write at ${cause.now} against a normal ${cause.normal}. This array is not polled for latency, so check the hosts and the array itself.${tail}`;
  if (cause.name === "Fabric") return `A switch port on the path is off normal (${cause.note ?? cause.now}). Check cable and optics, and the other devices on that port.`;
  return `The VMs see ${cause.now} more than the array reports (normal ${cause.normal}), so the time is spent on the hosts: queue depth, a busy host, or a guest problem.`;
}

function LayerTable({ ls, children }: { ls: Layer[]; children?: ReactNode }) {
  return (
    <table className="st-tbl">
      <thead><tr><th>Layer</th><th>Measure</th><th className="n">Now</th><th className="n">Normal</th><th>Verdict</th></tr></thead>
      <tbody>
        {ls.map((l, i) => (
          <tr key={i} className={l.primary ? "hot" : undefined}>
            <td><b>{l.name}</b><span className="sub">{l.where}</span></td>
            <td>{l.measure}{l.note && <span className="sub">{l.note}</span>}</td>
            <td className={`n ${l.primary ? "crit" : l.st === "crit" ? "warn" : ""}`}>{l.now}</td>
            <td className="n">{l.normal}</td>
            <td><Mark st={l.st} primary={l.primary} /></td>
          </tr>
        ))}
        {children}
      </tbody>
    </table>
  );
}

function Paths({ paths, from, total, hostRefs }: { paths: DevicePath[]; from: number; total: number; hostRefs: string[] }) {
  // Host name to its vCenter/name ref, to link each leg's host.
  const hostRef = useMemo(() => new Map(hostRefs.map((r) => [r.split("/").slice(1).join("/"), r])), [hostRefs]);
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
      <div className="ph">
        <h2 id="h-mask">Masking and paths<span className="count">{num(rows.length)} legs</span></h2>
        <div className="tools">
          <select className="sel sm" aria-label="Host" value={host} onChange={(e) => setHost(e.target.value)}>
            <option value="">All {hosts.length} hosts</option>
            {hosts.map((h) => <option key={h}>{h}</option>)}
          </select>
          <select className="sel sm" aria-label="Fabric" value={fabric} onChange={(e) => setFabric(e.target.value)}>
            <option value="">Fabric A and B</option><option value="A">Fabric A</option><option value="B">Fabric B</option>
          </select>
        </div>
      </div>
      <div className="scroll">
        <table className="st-tbl">
          <thead><tr><th>Host</th><th>Initiator pWWN</th><th>Fabric</th><th>Host port</th><th>Zone</th><th title="Switch port the array port logs in on">Switch port to array</th><th>State</th></tr></thead>
          <tbody>
            {shown.map((p, i) => {
              const ok = p.LoggedIn && p.Zoned && p.Sees;
              // A host's legs follow each other: name it on its first leg only.
              const again = i > 0 && shown[i - 1].Host === p.Host;
              return (
                <tr key={i} className={ok ? undefined : "hot"}>
                  <td>{again ? <span className="sr-only">{p.Host}</span> : hostRef.has(p.Host) ? <Link to={refLink("host", hostRef.get(p.Host)!)}>{p.Host}</Link> : p.Host}</td>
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
      <div className="st-foot">
        <span>
          {num(shown.length)} of {num(rows.length)} legs{from < total ? `, from ${num(from)} of ${num(total)} VMs` : ""}.
          {oneFabric.length > 0 && <> <b className="warn">{oneFabric.slice(0, 3).join(", ")}{oneFabric.length > 3 ? ` +${oneFabric.length - 3}` : ""}</b> on one fabric only: <Link to="/impact">outage impact</Link>.</>}
        </span>
        {rows.length > 12 && <button type="button" className="more" aria-expanded={all} onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${num(rows.length)}`}</button>}
      </div>
    </section>
  );
}

type DevicePoint = { Time: string; Values: Record<string, number> };

// DeviceNow reads one PowerMax device's last hour from Unisphere when asked.
// Per-device numbers are not pulled in bulk; this goes through the
// collector's queue for that Unisphere and is cached 30 seconds.
function DeviceNow({ naa, dev }: { naa: string; dev: string }) {
  const [on, setOn] = useState(false);
  const q = useQuery({
    queryKey: ["devlat", naa],
    queryFn: ({ signal }) => api<{ Points: DevicePoint[] | null }>(`/api/luns/${enc(naa)}/device-latency`, signal),
    enabled: on,
    retry: false,
  });
  const head = <td><b>LUN</b><span className="sub">{dev}</span></td>;
  if (!on) {
    return (
      <tr>{head}<td colSpan={4}>
        <button type="button" className="btn xs" onClick={() => setOn(true)} title="Asks Unisphere for the last hour of this one LUN">Read LUN latency</button>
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
      <td>Response time<span className="sub">read {ms(last.ReadResponseTime)}, write {ms(last.WriteResponseTime)}, {Math.round(last.IoRate ?? 0)} IOPS</span></td>
      <td className="n">{ms(last.ResponseTime)}</td>
      <td className="n">peak {ms(peak)}</td>
      <td><Spark points={rt} w={120} h={28} /></td>
    </tr>
  );
}

export function LunPage() {
  const { naa = "" } = useParams();
  const q = useQuery(lunQ(naa));
  const hq = useQuery({ ...lunHealthQ(naa), refetchInterval: 60_000 });
  const g0 = q.data?.PowerMax && (q.data.PowerMax.StorageGroups ?? [])[0];
  const gs = useStat(g0 ? `${q.data!.PowerMax!.Array}/${g0}` : "", "group");
  const pfv = q.data?.PowerFlex;
  const ps = useStat(pfv ? `${pfv.System}/${pfv.Name}` : "", "pflex");
  const [copied, setCopied] = useState(false);
  if (q.isPending) return <Loading what={naa} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const pm = d.PowerMax;
  const pf = d.PowerFlex;
  const plat = platformOf(d.NAA);
  const platform = pm || plat === "powermax" ? "powermax" : pf || plat === "powerflex" ? "powerflex" : "other";
  const h = hq.data;
  const [vtitle, vtone] = verdicts[d.Delete.Verdict] ?? [d.Delete.Verdict, "warn"];
  const [klabel] = kindTag[d.Kind] ?? [d.Kind];
  const dev = pm ? pm.Device : pf ? pf.Name : `…${d.NAA.slice(-8)}`;
  const title = pm ? <>LUN {pm.Device} <small>on {arrayLabel(pm.Array)}</small></>
    : pf ? <>Volume {pf.Name} <small>on {pf.System}</small></>
      : <>{plat ? `${platformName[plat]} LUN` : "LUN"} <span className="mono">{dev}</span></>;
  const ls = h ? layers(h, platform) : [];
  const g = [...(h?.Groups ?? [])].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0];
  const gst = g ? latState(g.Now, g.Normal, h!.SlowMs, h!.SlowRatio) : "none";
  const vms = h?.VMs ?? [];
  const vNow = med(vms.flatMap((v) => (v.Write.Now == null ? [] : [v.Write.Now])));
  const vNorm = med(vms.flatMap((v) => (v.Write.Normal == null ? [] : [v.Write.Normal])));
  const vst = h ? latState(vNow, vNorm, h.SlowMs, h.SlowRatio) : "none";
  const pNorm = median(ps.data?.Spark ?? []);
  const pst = h ? latState(ps.data?.Write, pNorm, h.SlowMs, h.SlowRatio) : "none";
  const vmIOPS = vms.reduce((s, v) => s + (v.IOPS.Now ?? 0), 0);
  const vmIOPSNorm = vms.reduce((s, v) => s + (v.IOPS.Normal ?? 0), 0);
  const maxIOPS = Math.max(1, ...vms.map((v) => v.IOPS.Now ?? 0));
  const legs = h?.Paths ?? [];
  const okLegs = legs.filter((p) => p.LoggedIn && p.Zoned && p.Sees).length;
  const ds = d.DatastoreRefs ?? [];
  const rdms = d.RDMVMRefs ?? [];
  const pvcs = d.PVCs ?? [];
  const sdcs = pf?.SDCs ?? [];
  const busy = vmIOPS > 0;
  const blockers = [
    ...(ds.length ? [`Datastore ${ds.map((x) => x.split("/")[1]).join(", ")} in vCenter, ${num(d.VMs)} VMs`] : []),
    ...(rdms.length ? [`RDM of ${rdms.slice(0, 3).map((x) => x.split("/")[1]).join(", ")}${rdms.length > 3 ? ` +${rdms.length - 3}` : ""}`] : []),
    ...(pvcs.length ? [`OpenShift volume ${pvcs.map((p) => p.Claim || p.PV).join(", ")}`] : []),
    ...(busy ? [`Active I/O: ${kilo(vmIOPS)} write IOPS from its VMs now`] : []),
  ];
  const passes = [
    ...(ds.length ? [] : ["Not a VMware datastore"]),
    ...(rdms.length ? [] : ["Not an RDM of any VM"]),
    ...(d.OpenShift && !pvcs.length ? ["Not an OpenShift volume"] : []),
  ];
  const cause = ls.find((l) => l.primary);
  const fab = ls.find((l) => l.name === "Fabric" && l.st !== "none");
  const copy = () => { navigator.clipboard?.writeText(d.NAA); setCopied(true); setTimeout(() => setCopied(false), 1200); };
  const tone = (st: string) => (st === "crit" ? "crit" : st === "warn" ? "warn" : "");
  return (
    <>
      <div className="st-head" style={{ flexDirection: "column", alignItems: "stretch", gap: 8 }}>
        <h1 className="st-title">{title}</h1>
        <div className="st-meta">
          <span className="mono">{d.NAA}</span>
          <button type="button" className="btn xs" onClick={copy} aria-live="polite">{copied ? "Copied" : "Copy"}</button>
          <span>{ds.length ? "" : `· ${klabel} `}{d.SizeBytes ? `· ${bytes(d.SizeBytes)}` : ""}{pm?.Name && !ds.some((x) => x.endsWith(`/${pm.Name}`)) ? ` · ${pm.Name}` : ""}</span>
          {d.RDMNoHosts && <b className="crit">stale RDM, no host sees it</b>}
          {(pm?.StorageGroups ?? []).map((sg) => <Link key={sg} className="ent" to={`/luns?group=${enc(`${pm!.Array}/${sg}`)}`}><small>Group</small><b>{sg}</b></Link>)}
          {ds.slice(0, 2).map((x) => <span key={x} className="ent static"><small>Datastore</small><b>{x.split("/")[1]}</b></span>)}
          {pf && <span className="ent static"><small>Pool</small><b>{pf.Pool}</b></span>}
          {pm && <span className="ent static"><small>Unisphere</small><b>{pm.Unisphere}</b></span>}
        </div>
      </div>

      <section className="st-kpis" aria-label="Now">
        {g ? (
          <>
            <a className={`kpi ${tone(gst)}`} href="#why"><b>{ms(g.Now)}</b><div><span>group write</span><small>normal {ms(g.Normal)}</small></div></a>
            <div className="kpi"><b>{kilo(g.IOPS)}</b><div><span>group IOPS</span><small>normal {kilo(h?.IOPSNormal)}</small></div></div>
          </>
        ) : ps.data?.Write != null ? (
          <>
            <a className={`kpi ${tone(pst)}`} href="#why"><b>{ms(ps.data.Write)}</b><div><span>volume write</span><small>normal {ms(pNorm)}, read {ms(ps.data.Read)}</small></div></a>
            <div className="kpi"><b>{kilo(ps.data.IOPS)}</b><div><span>volume IOPS</span><small>PowerFlex</small></div></div>
          </>
        ) : (
          <>
            <a className={`kpi ${tone(vst)}`} href="#why"><b>{ms(vNow)}</b><div><span>VM write, median</span><small>{vNorm != null ? `normal ${ms(vNorm)}` : hq.isError ? "metrics not reachable" : "Aria"}</small></div></a>
            <div className="kpi"><b>{kilo(vmIOPS)}</b><div><span>VM write IOPS</span><small>normal {kilo(vmIOPSNorm)}</small></div></div>
          </>
        )}
        <div className="kpi"><b>{num(d.VMs)}</b><div><span>VMs</span><small>on {num(d.Hosts)} hosts{pvcs.length ? `, ${pvcs.length} PVCs` : ""}</small></div></div>
        {legs.length > 0 ? (
          <div className={`kpi ${okLegs < legs.length ? "warn" : ""}`}><b>{num(okLegs)}/{num(legs.length)}</b><div><span>paths working</span><small>host to array</small></div></div>
        ) : pf ? (
          <div className="kpi"><b>{num(sdcs.length)}</b><div><span>SDCs mapped</span><small>PowerFlex, over IP</small></div></div>
        ) : null}
      </section>

      {h && g && (
        <section className="pn" id="why" aria-labelledby="h-why">
          <div className="ph"><h2 id="h-why">{cause ? `Why ${ms(g.Now)}` : "Latency by layer"}</h2><span className="note">vs 4-week normal</span></div>
          <div className={`callout slim st-why ${cause ? "crit" : "ok"}`}><p>{why(ls, h, dev)}</p></div>
          <div className="cols" style={{ gap: 0 }}>
            <div className="scroll">
              <LayerTable ls={ls}>{pm && <DeviceNow naa={d.NAA} dev={dev} />}</LayerTable>
              {gs.data?.Spark && (
                <div className="pb">
                  <small className="note">Group write, last 24 h{g.Normal != null ? `, normal ${ms(g.Normal)}` : ""}</small>
                  <Spark points={gs.data.Spark} state={gst} w={520} h={56} />
                </div>
              )}
            </div>
            <div className="scroll">
              <table className="st-tbl">
                <thead><tr><th>VM</th><th className="n">Write IOPS</th><th className="n">Normal</th><th className="n">Latency</th></tr></thead>
                <tbody>
                  {vms.map((v) => {
                    const st = latState(v.Write.Now, v.Write.Normal, h.SlowMs, h.SlowRatio);
                    const up = v.IOPS.Now != null && v.IOPS.Normal != null && v.IOPS.Now > 1.5 * v.IOPS.Normal;
                    return (
                      <tr key={v.VC + v.Name}>
                        <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link><span className="sub">{v.Host}</span></td>
                        <td className="n">
                          <span className="st-iobar" style={{ width: `${Math.max(2, ((v.IOPS.Now ?? 0) / maxIOPS) * 70)}px`, background: up ? "var(--critical)" : "#cbbfb0" }} />
                          <b>{kilo(v.IOPS.Now)}</b>
                        </td>
                        <td className="n">{kilo(v.IOPS.Normal)}</td>
                        <td className={`n ${tone(st)}`}>{ms(v.Write.Now)}</td>
                      </tr>
                    );
                  })}
                  {!vms.length && <tr><td colSpan={4} className="note">No VM uses it.</td></tr>}
                </tbody>
              </table>
              {h.VMsTotal > vms.length && <p className="st-foot" style={{ margin: 0 }}>Busiest {vms.length} of {num(h.VMsTotal)} VMs.</p>}
            </div>
          </div>
        </section>
      )}
      {h && !g && (
        <section className="pn" id="why" aria-labelledby="h-why">
          <div className="ph"><h2 id="h-why">VMs on it<span className="count">{num(h.VMsTotal)}</span></h2><span className="note">{ps.data?.Write != null ? "VM numbers from Aria" : `VM numbers from Aria; ${platform === "powerflex" ? "PowerFlex" : plat ? platformName[plat] : "this array"} latency is not polled`}{fab ? `. Fabric ${verdictText[fab.st].toLowerCase()}, busiest port ${fab.now.split(",")[0]}` : ""}</span></div>
          {cause && <div className="callout slim st-why crit"><p>{why(ls, h, dev)}</p></div>}
          <div className="scroll">
              <table className="st-tbl">
                <thead><tr><th>VM</th><th className="n">Write IOPS</th><th className="n">Normal</th><th className="n">Latency</th></tr></thead>
                <tbody>
                  {vms.map((v) => {
                    const st = latState(v.Write.Now, v.Write.Normal, h.SlowMs, h.SlowRatio);
                    const up = v.IOPS.Now != null && v.IOPS.Normal != null && v.IOPS.Now > 1.5 * v.IOPS.Normal;
                    return (
                      <tr key={v.VC + v.Name}>
                        <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link><span className="sub">{v.Host}</span></td>
                        <td className="n">
                          <span className="st-iobar" style={{ width: `${Math.max(2, ((v.IOPS.Now ?? 0) / maxIOPS) * 70)}px`, background: up ? "var(--critical)" : "#cbbfb0" }} />
                          <b>{kilo(v.IOPS.Now)}</b>
                        </td>
                        <td className="n">{kilo(v.IOPS.Normal)}</td>
                        <td className={`n ${tone(st)}`}>{ms(v.Write.Now)}</td>
                      </tr>
                    );
                  })}
                  {!vms.length && <tr><td colSpan={4} className="note">No VM uses it.</td></tr>}
                </tbody>
              </table>
              {h.VMsTotal > vms.length && <p className="st-foot" style={{ margin: 0 }}>Busiest {vms.length} of {num(h.VMsTotal)} VMs.</p>}
          </div>
        </section>
      )}

      <div className="cols">
        <section className="pn" aria-labelledby="h-del">
          <div className="ph"><h2 id="h-del">Can I remove it?</h2><span className={`status ${vtone === "ok" ? "ok" : vtone === "warn" ? "warn" : ""}`}>{vtitle}</span></div>
          <ul className="st-checks">
            <li>{d.Delete.Reason}</li>
            {blockers.map((b) => <li key={b}><b className="crit">✕ </b>{b}</li>)}
            {passes.map((b) => <li key={b}><b style={{ color: "var(--ok)" }}>✓ </b>{b}</li>)}
            {d.Delete.Missing.length > 0 && <li className="note">Not checked: {d.Delete.Missing.join(", ")}.</li>}
          </ul>
        </section>
        <section className="pn" aria-labelledby="h-cons">
          <div className="ph"><h2 id="h-cons">Used by</h2></div>
          <table className="st-tbl">
            <tbody>
              {ds.length > 0 && <tr><td>Datastore</td><td>{ds.map((x) => x.split("/")[1]).join(", ")}</td><td className="note" style={{ whiteSpace: "nowrap" }}>{ds.map((x) => x.split("/")[0]).join(", ")}</td></tr>}
              <tr><td>VMs</td><td><Refs kind="vm" refs={d.VMRefs} max={3} /></td><td className="n">{num(d.VMs)}</td></tr>
              <tr><td>Hosts</td><td><Refs kind="host" refs={d.HostRefs} max={3} /></td><td className="n">{num(d.Hosts)}</td></tr>
              {rdms.length > 0 && <tr><td>RDM</td><td><Refs kind="vm" refs={d.RDMVMRefs} max={3} /></td><td className="n">{rdms.length}</td></tr>}
              {pvcs.length > 0 && <tr><td>OpenShift</td><td>{pvcs.map((p) => `${p.Cluster}/${p.Claim || p.PV}`).join(", ")}</td><td className="note">{pvcs.map((p) => (p.Pods ?? []).join(", ")).join("; ")}</td></tr>}
              {pf && <tr><td>SDCs</td><td>{sdcs.slice(0, 4).map((m) => m.SDC).join(", ") || <span className="muted">none</span>}{sdcs.length > 4 ? `, +${sdcs.length - 4}` : ""}</td><td className="n">{sdcs.length}</td></tr>}
            </tbody>
          </table>
        </section>
      </div>

      {legs.length > 0 && h && <Paths paths={legs} from={h.PathsFrom} total={h.VMsTotal} hostRefs={d.HostRefs ?? []} />}

      <PathChanges related={`lun:${naa}`} what="this LUN" />
    </>
  );
}

function Refs({ kind, refs, max }: { kind: string; refs: string[] | null; max: number }) {
  const r = refs ?? [];
  if (!r.length) return <span className="muted">none</span>;
  return <>{r.slice(0, max).map((x, i) => <span key={x}>{i ? ", " : ""}<Link to={refLink(kind, x)}>{x.split("/")[1] ?? x}</Link></span>)}{r.length > max ? `, +${num(r.length - max)}` : ""}</>;
}
