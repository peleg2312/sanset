import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, bytes, enc, issueText, refLink, shortNAA, type VMDetail } from "../api";
import { Failed, Loading } from "../components/Status";
import { SanPath } from "../components/SanPath";
import { LatencyChart } from "../components/LatencyChart";

const ranges = ["1h", "6h", "24h", "168h"];
const rangeLabel: Record<string, string> = { "1h": "Last 1 hour", "6h": "Last 6 hours", "24h": "Last 24 hours", "168h": "Last 7 days" };

export function VmPage() {
  const { vc = "", name = "" } = useParams();
  const [range, setRange] = useState("6h");
  const q = useQuery({ queryKey: ["vm", vc, name], queryFn: ({ signal }) => api<VMDetail>(`/api/vms/${enc(vc)}/${enc(name)}`, signal) });
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const paths = d.Paths ?? [];
  const blind = paths.filter((p) => !p.HostSeesLUN).length;
  const oneFabric = (d.Issues ?? []).some((i) => i.Kind === "single_fabric");
  const fabric = paths.find((p) => p.HostSeesLUN && p.Fabric)?.Fabric;
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to="/vms">Hosts and VMs</Link> / <Link to={`/vms?vc=${enc(vc)}`}>{vc}</Link> /
        {d.Cluster && <><Link to={`/vms?cluster=${enc(d.Cluster)}`}>Cluster {d.Cluster}</Link> /</>}
        {d.Host && <><Link to={`/hosts/${enc(vc)}/${enc(d.Host)}`}>{d.Host}</Link> /</>}
        <span>{d.Name}</span>
      </nav>
      <section className="pn pb" style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div style={{ display: "flex", flexWrap: "wrap", gap: 12, alignItems: "center" }}>
          <h1>{d.Name}</h1>
          {oneFabric && <span className="tag crit">storage on fabric {fabric} only: no redundancy</span>}
          {blind > 0 ? <span className="tag crit">{blind} path{blind > 1 ? "s" : ""}: host does not see the LUN</span>
            : paths.length > 0 ? <span className={oneFabric ? "tag" : "tag ok"}>{paths.length} paths, host sees every LUN</span> : <span className="tag warn">no SAN path</span>}
        </div>
        <div className="facts">
          <div><small>vCenter</small><b>{d.VC}</b></div>
          <div><small>Cluster</small><b>{d.Cluster || "unknown"}</b></div>
          <div><small>Host</small><b>{d.Host ? <Link to={`/hosts/${enc(vc)}/${enc(d.Host)}`}>{d.Host}</Link> : "unknown"}</b></div>
          <div><small>Datastore</small><b>{d.Datastore || "none"}</b>{d.DatastoreCluster && <span className="note"> in {d.DatastoreCluster}</span>}</div>
          {d.DatastoreSize > 0 && <div><small>Datastore size</small><b>{bytes(d.DatastoreSize)}</b></div>}
          <div><small>RDMs</small><b>{(d.RDMs ?? []).length ? (d.RDMs ?? []).map((n) => <Link key={n} className="mono" to={`/luns/${enc(n)}`} style={{ marginRight: 8 }}>{shortNAA(n)}</Link>) : "none"}</b></div>
        </div>
        {d.URL && <div><a className="btn" href={d.URL} rel="noreferrer">Open in vCenter</a></div>}
      </section>

      {(d.Issues ?? []).length > 0 && (
        <section className="pn" aria-labelledby="h-prob">
          <div className="ph"><h2 id="h-prob">Problems</h2></div>
          <table><tbody>
            {(d.Issues ?? []).map((i, n) => (
              <tr key={n}><td><span className="tag crit">{issueText[i.Kind] ?? i.Kind}</span></td><td>{i.Detail}</td></tr>
            ))}
          </tbody></table>
        </section>
      )}

      <section className="pn" aria-labelledby="h-path">
        <div className="ph"><h2 id="h-path">SAN path, end to end</h2></div>
        <div className="pb"><SanPath vm={d} rows={paths} /></div>
      </section>

      <section className="pn" aria-labelledby="h-lat">
        <div className="ph">
          <h2 id="h-lat">Latency</h2>
          <div className="seg" role="group" aria-label="Time range">
            {ranges.map((r) => <button key={r} type="button" aria-pressed={range === r} onClick={() => setRange(r)}>{rangeLabel[r]}</button>)}
          </div>
        </div>
        <div className="pb"><LatencyChart vc={vc} name={name} range={range} /></div>
      </section>

      <section className="pn" aria-labelledby="h-shared">
        <div className="ph"><h2 id="h-shared">Shared storage</h2><span className="note">other VMs on the same datastore LUN</span></div>
        <div className="pb">
          {(d.SharedDatastoreVMs ?? []).length === 0 ? <span className="muted">No other VM uses this datastore's LUN.</span> : (
            <div style={{ display: "flex", flexWrap: "wrap", gap: "6px 14px" }}>
              {(d.SharedDatastoreVMs ?? []).map((r) => <Link key={r} to={refLink("vm", r)}>{r}</Link>)}
            </div>
          )}
        </div>
      </section>
    </>
  );
}
