import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, enc, qs, type PathLat, type PathLatency } from "../api";
import { num } from "../format";
import { ArrayLink, ArrayPortLink } from "./ArrayLink";
import "./pathlatency.css";

// Per-path latency from MDS SAN Analytics (docs/path-latency.md): one line with the switch-side split
// (array vs path) and who owns the time, then a table of the paths behind a toggle. A path much slower
// than the host's other paths to the same array opens the table and is marked: a path problem, not the array.
const ms = (v: number | null | undefined) => (v == null ? "–" : `${v < 9.95 ? v.toFixed(1) : v.toFixed(0)} ms`);
const n1 = (v: number | null | undefined, unit = "") => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : v.toFixed(0)}${unit}`);
const verdict: Record<string, [string, string]> = {
  path: ["Path", "crit"], array: ["Array", "warn"], normal: ["Normal", "info"], idle: ["No I/O", "info"],
};
const short = (w: string) => (w.startsWith("fcid ") ? w : `…${w.split(":").slice(-3).join(":")}`);

export function pathLatencyQ(p: { vm?: string; host?: string; lun?: string; window?: string; limit?: number }) {
  return {
    queryKey: ["pathlat", p.vm ?? "", p.host ?? "", p.lun ?? "", p.window ?? "30m", p.limit ?? 100],
    queryFn: ({ signal }: { signal: AbortSignal }) => api<PathLatency>(`/api/paths/latency${qs({ vm: p.vm, host: p.host, lun: p.lun, window: p.window, limit: p.limit })}`, signal),
    staleTime: 60_000,
  };
}

function ownerLine(d: PathLatency): string {
  const idle = (d.Paths ?? []).filter((x) => x.Verdict === "idle").length;
  // Paths listed but no time: say why ("No per-path numbers" sat beside "Show 3 paths").
  if (d.ECTMs == null && !d.Note && idle > 0 && idle === (d.Paths ?? []).length) return `${idle === 1 ? "The measured path" : `All ${idle} measured paths`} carried no I/O in this window, so there is no time to show.`;
  if (d.ECTMs == null) return d.Note || "No per-path numbers.";
  const split = `Switch-side time ${ms(d.ECTMs)}: ${ms(d.DALMs)} in the array, ${ms(d.PathMs)} on the path`;
  if (d.Owner === "path" && d.Imbalanced > 0) return `${split}. ${d.Imbalanced === 1 ? "One path is" : `${d.Imbalanced} paths are`} much slower than the host's other paths to the same array: a path problem, not the array.`;
  if (d.Owner === "path") return `${split}. Most of it is outside the array: transfer, fabric or host.`;
  if (d.Owner === "array") return `${split}. Most of it is the array's.`;
  return `${split}. Normal.`;
}

/** One VM's or host's paths, each read left to right as HBA → switch port → array port (Dec 12, Gilad: a clear
 *  layout, full HBA details, colour only on the problem parts). The estate-wide Paths page keeps the wide table. */
function PathChain({ rows }: { rows: PathLat[] }) {
  return (
    <table className="pl-table pl-chain">
      <thead><tr><th>HBA</th><th aria-hidden="true" /><th>Switch port</th><th aria-hidden="true" /><th>Array port</th>
        <th className="n" title="Exchange completion time: command to status">Total</th><th className="n" title="Data access latency: the array's part">In array</th><th className="n" title="Transfer, fabric and host side">On path</th><th className="n">IOPS</th><th /></tr></thead>
      <tbody>
        {rows.map((p) => {
          const bad = p.Imbalanced || p.Verdict === "path";
          const [vt, tone] = p.Imbalanced ? ["Slower than its other paths", "crit"] : verdict[p.Verdict] ?? [p.Verdict, "info"];
          const ip = p.Initiator, tp = p.Target;
          return (
            <tr key={`${p.Fabric}|${ip.FCID}|${tp.FCID}`} className={bad ? "crit" : ""} title={`VSAN ${p.VSAN}; read ${ms(p.ReadMs)}, write ${ms(p.WriteMs)}${p.ErrorsPerMin ? `; ${n1(p.ErrorsPerMin)} errors a minute` : ""}`}>
              <td><span className={`pl-fab ${p.Fabric === "B" ? "lane-b" : "lane-a"}`}>{p.Fabric}</span> <span className="mono pl-wwpn">{ip.WWPN}</span>{ip.Host ? <small className="muted"> {ip.Host.split(".")[0]}</small> : null}</td>
              <td className="pl-arr" aria-hidden="true">→</td>
              <td className="mono">{ip.Switch || p.Switch} {ip.Port}</td>
              <td className="pl-arr" aria-hidden="true">→</td>
              <td className="mono" title={tp.WWPN}>{tp.FEPort ? `${tp.Array} ${tp.FEPort}` : short(tp.WWPN)}{tp.Port ? <small className="muted"> via {tp.Switch} {tp.Port}</small> : null}</td>
              <td className="n"><b>{ms(p.ECTMs)}</b></td>
              <td className="n">{ms(p.DALMs)}</td>
              <td className={`n${bad ? " pl-hot" : ""}`}>{ms(p.PathMs)}</td>
              <td className="n">{n1(p.IOPS)}</td>
              <td>{bad ? <span className={`tag ${tone}`}>{vt}</span> : <span className="muted">{p.Verdict === "array" ? "in the array" : vt}</span>}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export function PathRows({ rows, showHost }: { rows: PathLat[]; showHost?: boolean }) {
  if (!showHost) return <PathChain rows={rows} />;
  return (
    <table className="pl-table">
      <thead><tr>
        {showHost && <th>Host</th>}<th>HBA</th><th>Array port</th><th>Fabric</th><th title="Exchange completion time: command to status">ECT</th>
        <th title="Data access latency: command to first data, the array's part">In array</th><th title="ECT minus DAL: transfer, fabric and host side">On path</th>
        <th title="Median ECT of the host's other paths to the same array">Siblings</th><th>IOPS</th><th>MB/s</th><th>I/O KB</th><th title="I/Os in flight">Queued</th><th title="Aborts and failures a minute">Errors/min</th><th>Verdict</th>
      </tr></thead>
      <tbody>
        {rows.map((p) => {
          const [vt, tone] = p.Imbalanced ? ["Path (imbalanced)", "crit"] : verdict[p.Verdict] ?? [p.Verdict, "info"];
          return (
            <tr key={`${p.Fabric}|${p.Initiator.FCID}|${p.Target.FCID}`} className={p.Imbalanced ? "hot" : ""}
              title={`Seen on ${p.Switch}, fabric ${p.Fabric}, VSAN ${p.VSAN}${p.WriteHostDelayMs != null ? `; write data from host ${ms(p.WriteHostDelayMs)}, array asks for it after ${ms(p.WriteArrayDelayMs)}` : ""}`}>
              {showHost && <td>{p.Initiator.Host ? <Link to={`/hosts/${enc(p.Initiator.VC)}/${enc(p.Initiator.Host)}`}>{p.Initiator.Host.split(".")[0]}</Link> : "–"}</td>}
              <td className="mono" title={p.Initiator.WWPN}>{short(p.Initiator.WWPN)}</td>
              <td title={p.Target.WWPN}>{p.Target.FEPort && p.Target.Array ? <><ArrayLink name={p.Target.Array} /> <ArrayPortLink array={p.Target.Array} port={p.Target.FEPort} className="mono" /></> : <span className="mono">{p.Target.FEPort || short(p.Target.WWPN)}</span>}</td>
              <td><span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></td>
              <td className="n" title={`read ${ms(p.ReadMs)}, write ${ms(p.WriteMs)}`}><b>{ms(p.ECTMs)}</b></td>
              <td className="n">{ms(p.DALMs)}</td>
              <td className="n">{ms(p.PathMs)}</td>
              <td className="n">{ms(p.SiblingMs)}</td>
              <td className="n">{p.IOPS == null ? "–" : p.IOPS < 10 ? n1(p.IOPS) : num(Math.round(p.IOPS))}</td>
              <td className="n">{n1(p.MBps)}</td>
              <td className="n">{n1(p.IOKB)}</td>
              <td className="n">{n1(p.Outstanding)}</td>
              <td className={`n ${p.ErrorsPerMin ? "warn" : ""}`}>{n1(p.ErrorsPerMin)}</td>
              <td><span className={`tag ${tone}`}>{vt}</span></td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

/** A VM disk, to name it in the per-path line. */
export type PathDiskName = { naa: string; name: string; array?: string };

/**
 * When the VM is slow and its paths are not: say why the two disagree, so the line never reads
 * "normal" next to a slow VM. Either the slow disks' paths have no SAN Analytics (not measured
 * here), or the switch sees fast answers and the time goes after it (host-side link, host queue, guest).
 */
export function vmPathLine(d: PathLatency, vmMs?: number | null, slowMs?: number, names?: PathDiskName[]): string | null {
  if (vmMs == null || slowMs == null || vmMs < slowMs || d.ECTMs == null || d.ECTMs >= slowMs || d.Owner === "path") return null;
  const find = (naa: string) => names?.find((n) => n.naa.toLowerCase() === naa.toLowerCase());
  const few = (xs: string[]) => (xs.length > 3 ? `${xs.slice(0, 3).join(", ")} and ${xs.length - 3} more` : xs.join(", "));
  // The array once when every disk named is on it ("001A5, 001A6 and 26 more on PowerMax 000120000001"), not after each disk.
  const list = (naas: string[]) => {
    const arrays = new Set(naas.map((n) => find(n)?.array ?? ""));
    const one = arrays.size === 1 ? [...arrays][0] : "";
    const each = naas.map((n) => { const x = find(n); return x ? `${x.name}${x.array && !one ? ` on ${arrayLabel(x.array)}` : ""}` : `…${n.slice(-8)}`; });
    return `${few(each)}${one ? ` on ${arrayLabel(one)}` : ""}`;
  };
  const disks = d.Disks ?? [];
  const blind = disks.filter((x) => x.Covered === 0);
  const seen = disks.filter((x) => x.Covered > 0);
  if (blind.length) {
    return `${ms(d.ECTMs)} on the paths of ${seen.length ? list(seen.map((x) => x.NAA)) : "some of its disks"}, which is normal. `
      + `The VM's ${ms(vmMs)} is not there: ${list(blind.map((x) => x.NAA))} ${blind.length === 1 ? "goes" : "go"} through switch ports without SAN Analytics, so ${blind.length === 1 ? "its" : "their"} time is not measured here. `
      + `"Where the latency comes from" and "Why it is slow" below show where it goes.`;
  }
  // SAN Analytics times the exchange at the analytics port (usually the array side): frames held on a full or
  // slow-draining host-side link (or FI uplink) are not in that number, so the host is not the only suspect.
  return `${ms(d.ECTMs)} on its paths, which is normal, while the VM waits ${ms(vmMs)}: the switches see the array answer fast, `
    + `so the time is lost between that switch port and the VM: the host-side links (a full or slow-draining host port, the FI uplinks), `
    + `the ESXi host (queue, kernel) or inside the VM. "What changed" and "Where the latency comes from" below show which.`;
}

/** Per-path latency of a VM, host or device (give one of vm, host, lun as "vc/name" or an NAA). */
export function PathLatencyBlock(p: { vm?: string; host?: string; lun?: string; vmMs?: number | null; slowMs?: number; names?: PathDiskName[] }) {
  const [open, setOpen] = useState(false);
  const q = useQuery(pathLatencyQ({ vm: p.vm, host: p.host, lun: p.lun }));
  if (q.isPending) return null;
  if (q.isError) return <section className="pl"><div className="pl-line note">Per-path latency not read: {q.error instanceof Error ? q.error.message : String(q.error)}</div></section>;
  const d = q.data;
  const rows = d.Paths ?? [];
  if (!rows.length && !d.Wanted) return null; // no SAN Analytics on this estate: nothing to say here
  const show = open || d.Imbalanced > 0;
  const why = vmPathLine(d, p.vmMs, p.slowMs, p.names);
  const tone = d.Owner === "path" ? "callout crit" : d.Owner === "array" || why ? "callout warn" : "note";
  return (
    <section className="pl" aria-label="Per-path latency">
      <div className={`pl-line ${tone}`}>
        <b>Per-path latency</b> ({d.Window}, SAN Analytics): {why ?? ownerLine(d)}
        {d.Note && d.ECTMs != null && !why ? <span className="muted"> {d.Note}</span> : null}
        {d.Errors?.length ? <span className="muted"> ({d.Errors.join("; ")})</span> : null}{" "}
        {rows.length > 0 && <button type="button" className="btn xs pl-tog" aria-expanded={show} onClick={() => setOpen(!show)}>{show ? "Hide paths" : `Show ${rows.length} paths`}</button>}
      </div>
      {show && rows.length > 0 && <PathRows rows={rows} />}
      {show && (d.LUNs?.length ?? 0) > 0 && (
        <p className="note pl-luns">Slowest LUNs on these paths: {d.LUNs!.filter((l, i, a) => a.findIndex((x) => x.LUN === l.LUN && (x.Array || x.TargetWWPN) === (l.Array || l.TargetWWPN)) === i).slice(0, 5).map((l) => `LUN ${l.LUN} on ${l.Array ? arrayLabel(l.Array) : short(l.TargetWWPN)} ${ms(l.ECTMs)}`).join(", ")}</p>
      )}
    </section>
  );
}
