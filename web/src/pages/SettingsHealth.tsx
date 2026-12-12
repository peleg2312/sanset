// Settings > System: SANset's own health strip (docs/settings.md, "Own health").
// Collector leader, how full each state ConfigMap is, and free space on the
// pod volumes. Read from the api; nothing here reaches a polled source.
import { useQuery } from "@tanstack/react-query";
import { api, bytes, fmtDateTime } from "../api";

// Mirrors internal/api/selfhealth.go.
type State = "ok" | "warn" | "crit" | "unknown";
type Line = { state: State; text: string };
type Transition = { at: string; from?: string; to?: string; reason: string; detail?: string };
type Lease = { lease: string; identity: string; holder: string; since?: string; leading: boolean; transitions: Transition[] };
type Fill = { what: string; where: string; bytes: number; limit: number; pct: number; state: State; error?: string };
type Disk = { pod: string; role: string; what: string; path: string; known: boolean; free: number; total: number; topology_bytes: number; free_pct: number; state: State; why?: string };
export type SelfHealth = { leader: Line; election: boolean; leases: Lease[]; stores: Line; fill: Fill[]; volume: Line; disks: Disk[]; at: string };

const TAG: Record<State, { cls: string; text: string }> = {
  ok: { cls: "ok", text: "OK" }, warn: { cls: "warn", text: "Check" }, crit: { cls: "crit", text: "Full" }, unknown: { cls: "info", text: "Not known" },
};
const Tag = ({ s }: { s: State }) => <span className={`tag ${TAG[s].cls}`}>{TAG[s].text}</span>;

export function SelfHealthSection() {
  const q = useQuery({ queryKey: ["self-health"], queryFn: ({ signal }) => api<SelfHealth>("/api/system/health", signal), retry: false, refetchInterval: 60_000 });
  if (q.isPending) return null;
  if (q.isError) return <section className="pn"><div className="ph"><h2>Own health</h2></div><p className="muted" style={{ margin: 16 }}>Not known: {(q.error as Error).message}</p></section>;
  const h = q.data;
  const trans = h.leases.flatMap((l) => l.transitions.map((t) => ({ ...t, lease: l.lease })));
  const fill = h.fill.filter((f) => f.limit > 0 || f.state === "unknown");
  return (
    <section className="pn">
      <div className="ph"><h2>Own health</h2></div>
      <p className="muted">SANset itself: who leads the collectors, how full the ConfigMaps it saves to are, and free disk. Grafana can alert on sanset_leader_transitions_total and sanset_volume_free_bytes.</p>
      <table className="set-sys">
        <tbody>
          <tr>
            <th scope="row">Collector leader</th>
            <td style={{ width: 90 }}><Tag s={h.leader.state} /></td>
            <td>
              {h.leader.text}
              {trans.length > 0 && (
                <details>
                  <summary className="muted">Last {trans.length} changes</summary>
                  <table className="set-sys"><tbody>
                    {trans.map((t, i) => (
                      <tr key={i}>
                        <td className="mono">{fmtDateTime(t.at)}</td>
                        <td>{t.reason}</td>
                        <td className="mono">{t.from || "–"} → {t.to || "–"}</td>
                        <td className="muted">{t.detail ?? ""}</td>
                      </tr>
                    ))}
                  </tbody></table>
                </details>
              )}
            </td>
          </tr>
          <tr>
            <th scope="row">ConfigMap fill</th>
            <td><Tag s={h.stores.state} /></td>
            <td>
              {h.stores.text}
              {fill.length > 0 && (
                <details>
                  <summary className="muted">Each store (warns at 75% of 1 MiB)</summary>
                  <table className="set-sys"><tbody>
                    {fill.map((f) => (
                      <tr key={f.where + f.what}>
                        <td>{f.what}</td>
                        <td className="mono">{f.where}</td>
                        <td>{f.state === "unknown" ? <span className="muted" title={f.error}>not known</span> : <>{bytes(f.bytes) || "0 B"} of {bytes(f.limit)} <Tag s={f.state} /> {Math.round(f.pct)}%</>}</td>
                      </tr>
                    ))}
                  </tbody></table>
                </details>
              )}
            </td>
          </tr>
          <tr>
            <th scope="row">Disk free</th>
            <td><Tag s={h.volume.state} /></td>
            <td>
              {h.volume.text}
              {h.disks.some((d) => d.known) && (
                <details>
                  <summary className="muted">Each volume (warns under 15% or under twice topology.db)</summary>
                  <table className="set-sys"><tbody>
                    {h.disks.map((d, i) => (
                      <tr key={i}>
                        <td>{d.role} {d.what}</td>
                        <td className="mono">{d.pod}:{d.path || "–"}</td>
                        <td>{d.known ? <>{bytes(d.free)} free of {bytes(d.total)} ({Math.round(d.free_pct)}%){d.topology_bytes > 0 ? `, topology.db ${bytes(d.topology_bytes)}` : ""} <Tag s={d.state} /></> : <span className="muted">not known</span>}</td>
                      </tr>
                    ))}
                  </tbody></table>
                </details>
              )}
            </td>
          </tr>
        </tbody>
      </table>
    </section>
  );
}
