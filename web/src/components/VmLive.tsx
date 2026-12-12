import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError, api, enc, ms } from "../api";
import { Spark } from "./Stats";

// One VM's last 5 minutes at 20 s, read live from its vCenter (a vcenter
// source) through the collector's queue: coalesced, cached 30 s, at most
// 30 reads a minute per vCenter. Shown only when a vcenter source has the VM.
type Num = number | null;
type DiskPt = { T: string; ReadMs: Num; WriteMs: Num; ReadIOPS: Num; WriteIOPS: Num; ReadKBps: Num; WriteKBps: Num };
type Pt = { T: string; CPUReadyPct: Num; CPUPct: Num; MemActiveMB: Num; MemConMB: Num; BalloonMB: Num; SwappedMB: Num };
type Live = {
  Covered: boolean; Source?: string; Host?: string;
  Disks?: { Disk: string; Datastore: string; RDM: string; Points: DiskPt[] | null }[] | null;
  Points?: Pt[] | null;
};

const vals = (xs: Num[]) => xs.filter((x): x is number => x != null);
const last = (xs: Num[]) => { const v = vals(xs); return v.length ? v[v.length - 1] : null; };
const peak = (xs: Num[]) => { const v = vals(xs); return v.length ? Math.max(...v) : null; };
const n0 = (v: Num) => (v == null ? "–" : Math.round(v).toLocaleString());
const pct = (v: Num) => (v == null ? "–" : `${v.toFixed(1)}%`);

export function VmLive({ vc, name }: { vc: string; name: string }) {
  const base = `/api/vms/${enc(vc)}/${enc(name)}/live`;
  const check = useQuery({ queryKey: ["vmlive-check", vc, name], queryFn: ({ signal }) => api<Live>(`${base}?check=1`, signal), staleTime: 5 * 60_000, retry: false });
  const [on, setOn] = useState(true);
  const q = useQuery({
    queryKey: ["vmlive", vc, name],
    queryFn: ({ signal }) => api<Live>(base, signal),
    enabled: on && !!check.data?.Covered,
    retry: false,
    staleTime: 30_000,
  });
  if (!check.data?.Covered) return null;
  let body;
  if (!on) body = <button type="button" className="btn xs" onClick={() => setOn(true)}>Read now</button>;
  else if (q.isPending) body = <p className="note">Asking vCenter…</p>;
  else if (q.isError) {
    const busy = q.error instanceof ApiError && q.error.status === 429;
    body = <p className="note">{busy ? "Many live reads of this vCenter just now, so SANset holds back to keep the load on it low." : `vCenter did not answer: ${(q.error as Error).message}`} <button type="button" className="btn xs" onClick={() => q.refetch()}>Try again</button></p>;
  } else {
    const d = q.data;
    const pts = d.Points ?? [];
    const disks = d.Disks ?? [];
    if (!pts.length && !disks.length) body = <p className="note">No samples: the VM is off or vCenter has none for the last 5 minutes.</p>;
    else {
      const ready = pts.map((p) => p.CPUReadyPct);
      body = (
        <table className="st-tbl">
          <thead><tr><th>Disk</th><th className="n">Read now</th><th className="n">Write now</th><th className="n">Worst 20 s</th><th className="n">IOPS</th><th>Last 5 min</th></tr></thead>
          <tbody>
            {disks.map((k) => {
              const p = k.Points ?? [];
              const rl = p.map((x) => x.ReadMs), wl = p.map((x) => x.WriteMs);
              const io = (last(p.map((x) => x.ReadIOPS)) ?? 0) + (last(p.map((x) => x.WriteIOPS)) ?? 0);
              const worst = peak([...rl, ...wl]);
              return (
                <tr key={k.Disk}>
                  <td><b>{k.Disk}</b><span className="sub">{k.RDM ? `RDM ${k.RDM}` : k.Datastore}</span></td>
                  <td className="n">{ms(last(rl) ?? undefined)}</td>
                  <td className="n">{ms(last(wl) ?? undefined)}</td>
                  <td className="n">{ms(worst ?? undefined)}</td>
                  <td className="n">{n0(io)}</td>
                  <td><Spark points={p.map((x) => Math.max(x.ReadMs ?? 0, x.WriteMs ?? 0))} w={120} h={28} /></td>
                </tr>
              );
            })}
            {pts.length > 0 && (
              <tr>
                <td><b>CPU ready</b><span className="sub">waiting for a CPU; above 5% is felt</span></td>
                <td className="n" colSpan={2}>{pct(last(ready))}</td>
                <td className="n">{pct(peak(ready))}</td>
                <td className="n"><span className="sub">CPU {pct(last(pts.map((p) => p.CPUPct)))}</span></td>
                <td><Spark points={vals(ready)} w={120} h={28} /></td>
              </tr>
            )}
            {pts.length > 0 && (
              <tr>
                <td><b>Memory</b><span className="sub">active of consumed</span></td>
                <td className="n" colSpan={2}>{n0(last(pts.map((p) => p.MemActiveMB)))} of {n0(last(pts.map((p) => p.MemConMB)))} MB</td>
                <td className="n" colSpan={2}>{(last(pts.map((p) => p.BalloonMB)) ?? 0) > 0 || (last(pts.map((p) => p.SwappedMB)) ?? 0) > 0
                  ? <span className="tag warn">balloon {n0(last(pts.map((p) => p.BalloonMB)))} MB, swapped {n0(last(pts.map((p) => p.SwappedMB)))} MB</span>
                  : <span className="sub">no balloon, no swap</span>}</td>
                <td />
              </tr>
            )}
          </tbody>
        </table>
      );
    }
  }
  return (
    <section className="pn vmp" aria-labelledby="live-h">
      <div className="ph">
        <h2 id="live-h">Live, 20 s</h2>
        <span className="note">Last 5 minutes from vCenter{q.data?.Source ? ` (${q.data.Source})` : ""}</span>
        {on && q.isSuccess && <button type="button" className="btn xs" onClick={() => q.refetch()} disabled={q.isFetching}>Refresh</button>}
        {on && <button type="button" className="btn xs" onClick={() => setOn(false)}>Stop</button>}
      </div>
      <div className="pb">
        <p className="note">Where this page's numbers come from: latency, IOPS, CPU and memory from vCenter (real 20 s samples, 5-minute average and worst 20 s); if vCenter stops answering and an Aria also reports this VM, Aria's numbers fill in after 15 minutes. Paths and HBAs from vCenter too.</p>
        {body}
      </div>
    </section>
  );
}
