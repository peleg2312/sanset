import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, enc, num, objLink } from "../api";

// The LUN page's QoS card for a NetApp LUN (GET /api/luns/{naa}/netapp-qos, internal/api/lunqos.go):
// which QoS policy holds it (on the LUN or on its volume), its use against the max, the time each I/O
// waits in QoS, and the share of writes that are not 4 KB aligned against its normal.

export type LunQoS = {
  Cluster: string; SVM: string; Volume: string; LUN: string; Policy?: string; On?: "lun" | "volume"; MaxText?: string;
  MaxIOPS: number; MaxMBs: number; IOPS: number | null; MBps: number | null; UsePct: number | null; Throttle: number | null;
  Misaligned: number | null; MisalignedNormal: number | null; MisalignedWarn: number; MisalignedBad: number;
};

const tone = (v: number | null | undefined, warn: number, bad: number) => (v == null ? undefined : v >= bad ? "crit" : v >= warn ? "warn" : undefined);

export function NaLunQoS({ naa }: { naa: string }) {
  const q = useQuery({ queryKey: ["netapp-qos", naa], queryFn: ({ signal }) => api<LunQoS>(`/api/luns/${enc(naa)}/netapp-qos`, signal), staleTime: 60_000, retry: false });
  const d = q.data;
  if (!d) return null;
  const vol = objLink("netapp-volume", { cluster: d.Cluster, svm: d.SVM, volume: d.Volume });
  const max = [d.MaxIOPS > 0 ? `${num(d.MaxIOPS)} IOPS` : "", d.MaxMBs > 0 ? `${num(d.MaxMBs)} MB/s` : ""].filter(Boolean).join(", ") || d.MaxText || "no max";
  const use = [d.IOPS != null ? `${num(Math.round(d.IOPS))} IOPS` : "", d.MBps != null ? `${d.MBps < 10 ? d.MBps.toFixed(1) : num(Math.round(d.MBps))} MB/s` : ""].filter(Boolean).join(", ");
  return (
    <section className="pn" aria-labelledby="h-naqos">
      <div className="ph"><h2 id="h-naqos">QoS and write alignment</h2><span className="note">Harvest, 15-minute averages</span></div>
      <dl className="ob-facts">
        <div title="qos_workload_labels: a policy on the LUN, else on its volume"><dt>QoS policy</dt><dd>{d.Policy ? <>{d.Policy} <span className="muted">on {d.On === "lun" ? "this LUN" : <>its volume <Link to={vol}>{d.Volume}</Link></>}</span></> : <span className="muted">none read</span>}</dd></div>
        {d.Policy && <div><dt>QoS max</dt><dd>{max}</dd></div>}
        {d.Policy && <div title={d.On === "volume" ? "The volume's load: a volume policy's max covers every LUN in it together" : "This LUN's load"}><dt>Use now</dt>
          <dd className={tone(d.UsePct, 85, 95)}>{use || "–"}{d.UsePct != null ? ` (${d.UsePct.toFixed(0)}% of the max)` : ""}</dd></div>}
        {d.Throttle != null && <div title="qos_detail throttle: time ONTAP holds each I/O back on purpose to keep it under the max"><dt>Waiting in QoS</dt><dd className={tone(d.Throttle, 0.5, 2)}>{d.Throttle.toFixed(1)} ms</dd></div>}
        <div title="lun_write_partial_blocks: writes that do not start or end on a 4 KB boundary make ONTAP read, merge and write back"><dt>Misaligned writes</dt>
          <dd className={tone(d.Misaligned, d.MisalignedWarn, d.MisalignedBad)}>{d.Misaligned != null ? `${d.Misaligned.toFixed(0)}%` : <span className="muted">not read</span>}{d.MisalignedNormal != null ? <span className="muted"> (usually {d.MisalignedNormal.toFixed(0)}%)</span> : null}</dd></div>
      </dl>
    </section>
  );
}
