// NVMe-oF paths of a host, a device or a subsystem: one row per host, controller and namespace,
// from ESXi's own controller list (GET /api/nvme/paths, docs/nvme-paths.md). Used by the NVMe page
// and the NVMe sections of the host and LUN pages.
import { useState } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { anaTag, api, enc, num, nvmeTransport, qs, shortNAA, type NVMeRow } from "../api";
import { Failed } from "./Status";

type Resp = { Rows: NVMeRow[]; Total: number };
const PAGE = 50;

export function NvmePaths({ params, show = ["host", "device", "subsystem"], title, empty, note }: {
  params: Record<string, string>;
  show?: ("host" | "device" | "subsystem")[];
  title?: string;
  empty?: string; // say this when no row matched; nothing at all when unset
  note?: string;
}) {
  const [pages, setPages] = useState(1);
  const q = useQuery({
    queryKey: ["nvme-paths", params, pages],
    queryFn: ({ signal }) => api<Resp>(`/api/nvme/paths${qs({ ...params, limit: PAGE * pages, offset: 0 })}`, signal),
    placeholderData: keepPreviousData,
    staleTime: 60_000,
  });
  if (q.isError && !q.data) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const rows = q.data?.Rows ?? [];
  const total = q.data?.Total ?? 0;
  if (!q.data) return null;
  if (!total && !empty) return null;
  const down = rows.filter((r) => r.ANA === "inaccessible" || r.ANA === "persistent-loss").length;
  return (
    <section className="pn nv-paths" aria-label={title ?? "NVMe paths"}>
      {title && (
        <div className="ph">
          <h2>{title}<span className="count">{num(total)}</span></h2>
          <span className="note">{note ?? "ESXi's NVMe controllers. NVMe/TCP paths have no HBA, FI or switch: fabric failures do not cut them."}{down ? ` ${down} shown inaccessible.` : ""}</span>
        </div>
      )}
      {!total ? (
        <p className="note">{empty}</p>
      ) : (
        <div className="scroll">
          <table className="st-tbl nv-tbl">
            <thead>
              <tr>
                {show.includes("host") && <th>Host</th>}
                {show.includes("device") && <th>Device</th>}
                <th>Adapter</th>
                <th>Target</th>
                {show.includes("subsystem") && <th>Subsystem</th>}
                <th>Path state</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r, i) => {
                const [w, cls] = anaTag(r.ANA);
                return (
                  <tr key={`${r.VC}/${r.Host}/${r.NAA}/${r.Adapter}/${r.Controller ?? r.Number}/${i}`}>
                    {show.includes("host") && <td><Link to={`/hosts/${enc(r.VC)}/${enc(r.Host)}`}>{r.Host}</Link><span className="sub">{r.Cluster || r.VC}</span></td>}
                    {show.includes("device") && <td><Link className="mono" to={`/luns/${enc(r.NAA)}`} title={r.NAA}>{shortNAA(r.NAA)}</Link><span className="sub">{r.Array ? `${r.Platform === "netapp" ? "NetApp" : r.Platform === "powermax" ? "PowerMax" : r.Platform === "powerflex" ? "PowerFlex" : r.Platform || "array"} ${r.Array}` : "array not linked"}{r.NSID >= 0 ? ` · nsid ${r.NSID}` : ""}</span></td>}
                    <td><span className="mono">{r.Adapter || "–"}</span><span className="sub">{nvmeTransport(r.Transport)}{r.HostWWPN ? ` · ${r.HostWWPN}` : ""}</span></td>
                    <td><span className="mono">{r.Address || "–"}</span><span className="sub">{r.Transport === "fc" ? "array port, through the fabric" : r.Transport ? "IP, no FI or switch" : "transport not given"}</span></td>
                    {show.includes("subsystem") && <td title={r.SubNQN}><Link to={`/nvme${qs({ nqn: r.SubNQN })}`}>{r.Subsystem || r.SubNQN}</Link><span className="sub mono">{clipNQN(r.SubNQN)}</span></td>}
                    <td><span className={`tag ${cls}`} title={r.ANA ? `ANA state ${r.ANA}` : "The source does not give the ANA state"}>{w}</span></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {rows.length < total && (
        <p className="note"><button type="button" className="linkish" onClick={() => setPages(pages + 1)}>Show {num(Math.min(PAGE, total - rows.length))} more</button> of {num(total - rows.length)} left.</p>
      )}
    </section>
  );
}

/** An NQN is long; keep its start and end. */
export function clipNQN(n: string): string {
  return n.length <= 44 ? n : `${n.slice(0, 20)}…${n.slice(-22)}`;
}
