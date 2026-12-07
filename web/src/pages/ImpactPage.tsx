import { Link, useSearchParams } from "react-router-dom";
import { useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc, num, qs, type Impact, type ImpactVM } from "../api";
import { Failed, Loading } from "../components/Status";

const what: Record<string, string> = { switch: "MDS switch", port: "switch port", fabric: "fabric", host: "ESXi host", fi: "fabric interconnect" };

function VMs({ rows, total, unit, offset, limit, onPage }: { rows: ImpactVM[]; total: number; unit: string; offset: number; limit: number; onPage: (o: number) => void }) {
  if (total === 0) return <div className="pb muted">None.</div>;
  return (
    <>
      <table>
        <thead><tr><th>VM</th><th>Cluster</th><th>Host</th><th className="n">{unit}</th></tr></thead>
        <tbody>
          {rows.map((v) => (
            <tr key={v.VC + v.Name}>
              <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link> <span className="muted">{v.VC}</span></td>
              <td>{v.Cluster || <span className="muted">none</span>}</td>
              <td><Link to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
              <td className="n">{num(v.Devices)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {total > limit && (
        <div className="pb" style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <span className="note">Showing {num(offset + 1)} to {num(offset + rows.length)} of {num(total)}.</span>
          <button type="button" className="btn" disabled={offset === 0} onClick={() => onPage(Math.max(0, offset - limit))}>Previous</button>
          <button type="button" className="btn" disabled={offset + limit >= total} onClick={() => onPage(offset + limit)}>Next</button>
        </div>
      )}
    </>
  );
}

// ImpactPage answers "what breaks if I take this down".
export function ImpactPage() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const value = sp.get("value") ?? "";
  const cluster = sp.get("cluster") ?? "";
  const [aOff, setAOff] = useState(0);
  const [rOff, setROff] = useState(0);
  const q = useQuery({
    queryKey: ["impact", kind, value, cluster, aOff, rOff],
    queryFn: ({ signal }) => api<Impact>(`/api/impact${qs({ kind, value, cluster, access_offset: aOff, redundancy_offset: rOff, limit: 50 })}`, signal),
    enabled: kind !== "" && value !== "",
    placeholderData: keepPreviousData,
  });
  const pickCluster = (c: string) => {
    setAOff(0);
    setROff(0);
    const n = new URLSearchParams(sp);
    if (c) n.set("cluster", c);
    else n.delete("cluster");
    setSp(n);
  };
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
      {(d.Clusters ?? []).length > 1 && (
        <section className="pn" aria-labelledby="h-cl">
          <div className="ph"><h2 id="h-cl">By cluster</h2><span className="note">{num((d.Clusters ?? []).length)} clusters, worst first</span>
            {cluster && <button type="button" className="linkish" onClick={() => pickCluster("")}>Show every cluster</button>}</div>
          <table>
            <thead><tr><th>Cluster</th><th className="n">VMs that lose a device</th><th className="n">VMs on fewer paths</th></tr></thead>
            <tbody>
              {(d.Clusters ?? []).map((c) => (
                <tr key={c.Cluster} aria-selected={c.Cluster === cluster}>
                  <td><button type="button" className="linkish" onClick={() => pickCluster(c.Cluster)}>{c.Cluster || "no cluster"}</button></td>
                  <td className="n">{c.LoseAccess ? <b style={{ color: "var(--critical)" }}>{num(c.LoseAccess)}</b> : 0}</td>
                  <td className="n">{num(c.LoseRedundancy)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
      <section className="pn" aria-labelledby="h-lose">
        <div className="ph"><h2 id="h-lose">Lose access{cluster && ` in ${cluster}`}</h2><span className="note">{num(d.LoseAccessTotal)}</span></div>
        <VMs rows={d.LoseAccess ?? []} total={d.LoseAccessTotal} unit="Devices lost" offset={d.AccessOffset} limit={d.Limit} onPage={setAOff} />
      </section>
      <section className="pn" aria-labelledby="h-red">
        <div className="ph"><h2 id="h-red">Lose redundancy{cluster && ` in ${cluster}`}</h2><span className="note">{num(d.LoseRedundancyTotal)}</span></div>
        <VMs rows={d.LoseRedundancy ?? []} total={d.LoseRedundancyTotal} unit="Devices on fewer paths" offset={d.RedundancyOffset} limit={d.Limit} onPage={setROff} />
      </section>
    </>
  );
}
