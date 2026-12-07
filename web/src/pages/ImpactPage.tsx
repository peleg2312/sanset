import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, qs, type Impact, type ImpactVM } from "../api";
import { Failed, Loading } from "../components/Status";

const what: Record<string, string> = { switch: "MDS switch", port: "switch port", fabric: "fabric", host: "ESXi host", fi: "fabric interconnect" };

function VMs({ rows, total, unit }: { rows: ImpactVM[]; total: number; unit: string }) {
  if (total === 0) return <div className="pb muted">None.</div>;
  return (
    <>
      <table>
        <thead><tr><th>VM</th><th>Host</th><th className="n">{unit}</th></tr></thead>
        <tbody>
          {rows.map((v) => (
            <tr key={v.VC + v.Name}>
              <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link> <span className="muted">{v.VC}</span></td>
              <td><Link to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
              <td className="n">{num(v.Devices)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {total > rows.length && <div className="pb note">Showing the first {num(rows.length)} of {num(total)}.</div>}
    </>
  );
}

// ImpactPage answers "what breaks if I take this down".
export function ImpactPage() {
  const [sp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const value = sp.get("value") ?? "";
  const q = useQuery({
    queryKey: ["impact", kind, value],
    queryFn: ({ signal }) => api<Impact>(`/api/impact${qs({ kind, value })}`, signal),
    enabled: kind !== "" && value !== "",
  });
  if (!kind || !value) {
    return (
      <>
        <h1 style={{ marginBottom: 12 }}>Maintenance impact</h1>
        <section className="pn pb">
          Pick what you plan to take down: a switch, port or fabric interconnect from <Link to="/fabric">Fabrics and zones</Link>, a whole fabric
          (<Link to="/impact?kind=fabric&value=A">A</Link>, <Link to="/impact?kind=fabric&value=B">B</Link>), or an ESXi host from its page.
        </section>
      </>
    );
  }
  if (q.isPending) return <Loading what={`impact of ${value}`} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const safe = d.LoseAccessCount === 0;
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><Link to="/impact">Maintenance impact</Link> / <span>{what[kind] ?? kind} {value}</span></nav>
      <section className={`verdict ${safe ? (d.LoseRedundancyCount ? "warn" : "ok") : "crit"}`}>
        <span className="note">If {what[kind] ?? kind} {value} goes down</span>
        <b>{safe ? (d.LoseRedundancyCount ? `No VM loses storage; ${num(d.LoseRedundancyCount)} VMs run on fewer paths until it is back.` : "No VM has a path through it.") : `${num(d.LoseAccessCount)} VMs lose a device.`}</b>
        <span className="note">
          Based on each VM's HBA lanes and where each HBA logs in.
          {d.Unknown > 0 && ` ${num(d.Unknown)} lanes are on HBAs ${kind === "fi" ? "no polled UCS domain reports" : "not seen on a polled switch"} and are not judged.`}
          {kind === "host" && " A host going down stops its VMs unless they are moved first."}
        </span>
      </section>
      <section className="pn" aria-labelledby="h-lose">
        <div className="ph"><h2 id="h-lose">Lose access</h2><span className="note">{num(d.LoseAccessCount)}</span></div>
        <VMs rows={d.LoseAccess ?? []} total={d.LoseAccessCount} unit="Devices lost" />
      </section>
      <section className="pn" aria-labelledby="h-red">
        <div className="ph"><h2 id="h-red">Lose redundancy</h2><span className="note">{num(d.LoseRedundancyCount)}</span></div>
        <VMs rows={d.LoseRedundancy ?? []} total={d.LoseRedundancyCount} unit="Devices on fewer paths" />
      </section>
    </>
  );
}
