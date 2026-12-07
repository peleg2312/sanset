import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, issueText, num, type HostDetail } from "../api";
import { Failed, Loading } from "../components/Status";

export function HostPage() {
  const { vc = "", name = "" } = useParams();
  const q = useQuery({ queryKey: ["host", vc, name], queryFn: ({ signal }) => api<HostDetail>(`/api/hosts/${enc(vc)}/${enc(name)}`, signal) });
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const wwpns = d.WWPNs ?? [];
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to="/vms?view=hosts">Hosts and VMs</Link> / <span>{vc}</span> / <Link to={`/vms?view=hosts&cluster=${enc(d.Cluster)}`}>Cluster {d.Cluster}</Link> / <span>{d.Name}</span>
      </nav>
      <section className="pn pb" style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div style={{ display: "flex", flexWrap: "wrap", gap: 12, alignItems: "center" }}>
          <h1>{d.Name}</h1>
          {wwpns.length < 2 ? <span className="tag crit">{wwpns.length} HBA: no path redundancy</span> : <span className="tag ok">{wwpns.length} HBAs</span>}
        </div>
        <div className="facts">
          <div><small>vCenter</small><b>{d.VC}</b></div>
          <div><small>Cluster</small><b>{d.Cluster}</b></div>
          <div><small>Fabric interconnect</small><b>{d.FI || "unknown"}</b></div>
          <div><small>LUNs seen</small><b>{num(d.LUNs)}</b></div>
          <div><small>VMs</small><b>{num(d.VMs)}</b></div>
        </div>
        <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
          {d.URL && <a className="btn" href={d.URL} rel="noreferrer">Open in vCenter</a>}
          <Link className="btn" to={`/impact?kind=host&value=${enc(`${d.VC}/${d.Name}`)}`}>What breaks if this host goes down</Link>
        </div>
      </section>
      <div className="grid">
        <section className="pn" aria-labelledby="h-hba">
          <div className="ph"><h2 id="h-hba">HBAs</h2></div>
          <table>
            <thead><tr><th>WWPN</th><th>Fabric interconnect</th><th>Fabric, switch port</th></tr></thead>
            <tbody>{wwpns.map((w) => {
              const hop = (d.Fabric ?? []).find((f) => f.WWPN === w);
              return (
                <tr key={w}>
                  <td className="mono">{w}</td>
                  <td>{hop?.UCSDomain ? <Link to={`/impact?kind=fi&value=${enc(`${hop.UCSDomain}/${hop.FISide}`)}`}>{hop.UCSDomain} FI-{hop.FISide}</Link> : <span className="muted">{d.FI || "unknown"}</span>}</td>
                  <td>
                    {hop?.Switch ? (
                      <>
                        <span className={`tag ${hop.Fabric === "B" ? "lane-b" : "lane-a"}`}>fabric {hop.Fabric || "?"}</span>{" "}
                        <Link to={`/fabric/${enc(hop.Switch)}`}>{hop.Switch}</Link> <span className="mono">{hop.Port}</span>{" "}
                        {hop.Zones === 0 && <span className="tag crit">no zone</span>}
                      </>
                    ) : <span className="muted">not logged in to a polled switch</span>}
                  </td>
                </tr>
              );
            })}</tbody>
          </table>
        </section>
        <section className="pn" aria-labelledby="h-vms">
          <div className="ph"><h2 id="h-vms">VMs on this host</h2><Link to={`/vms?vc=${enc(vc)}&host=${enc(d.Name)}`}>Open as list</Link></div>
          <div className="pb" style={{ display: "flex", flexWrap: "wrap", gap: "6px 14px" }}>
            {(d.VMNames ?? []).map((v) => <Link key={v} to={`/vms/${enc(vc)}/${enc(v)}`}>{v}</Link>)}
            {(d.VMNames ?? []).length === 0 && <span className="muted">No VMs.</span>}
          </div>
        </section>
      </div>
      {(d.Issues ?? []).length > 0 && (
        <section className="pn" aria-labelledby="h-prob">
          <div className="ph"><h2 id="h-prob">Problems on this host and its VMs</h2></div>
          <table><tbody>
            {(d.Issues ?? []).map((i, n) => (
              <tr key={n}><td>{i.Object === d.Name ? i.Object : <Link to={`/vms/${enc(i.VC)}/${enc(i.Object)}`}>{i.Object}</Link>}</td><td><span className="tag crit">{issueText[i.Kind] ?? i.Kind}</span></td><td>{i.Detail}</td></tr>
            ))}
          </tbody></table>
        </section>
      )}
    </>
  );
}
