import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, issueText, num, type Summary } from "../api";
import { Failed, Loading } from "../components/Status";

export function Home() {
  const q = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  if (q.isPending) return <Loading what="the estate" />;
  if (q.isError) return <Failed error={q.error} />;
  const s = q.data.Summary;
  const k = s.LUNsByKind;
  const issues = Object.entries(s.Issues ?? {}).sort((a, b) => b[1] - a[1]);
  return (
    <>
      <div>
        <h1>Search and estate health</h1>
        <p className="note">Press / anywhere to search by VM, host, datastore, NAA or WWN. Partial names work.</p>
      </div>
      <section className="tiles" aria-label="Estate size">
        <Link className="tile" to="/vms"><b>{num(s.VMs)}</b><span>VMs</span></Link>
        <Link className="tile" to="/vms"><b>{num(s.Hosts)}</b><span>ESXi hosts in {num(s.Clusters)} clusters</span></Link>
        <div className="tile"><b>{num(s.VCenters)}</b><span>vCenters</span></div>
        <div className="tile"><b>{num(s.Datastores)}</b><span>datastores</span></div>
        <Link className="tile" to="/luns"><b>{num(s.LUNs)}</b><span>LUNs and devices</span></Link>
      </section>
      <div className="grid">
        <section className="pn" aria-labelledby="h-common">
          <div className="ph"><h2 id="h-common">Common tasks</h2></div>
          <div className="pb" style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            <div><Link to="/vms?problems=1"><b>Why is this VM slow?</b></Link><br /><span className="note">Open a VM for its SAN path and latency.</span></div>
            <div><Link to="/luns"><b>Can I remove this LUN?</b></Link><br /><span className="note">Every user of a NAA, with a delete check.</span></div>
            <div><Link to="/luns?kind=unused"><b>What can I reclaim?</b></Link><br /><span className="note">LUNs no datastore or VM uses.</span></div>
          </div>
        </section>
        <section className="pn" aria-labelledby="h-luns">
          <div className="ph"><h2 id="h-luns">LUNs by use</h2></div>
          <table>
            <tbody>
              {[
                ["datastore", "Datastores"],
                ["rdm", "RDMs"],
                ["unused", "Unused (orphans)"],
                ["conflict", "Both datastore and RDM"],
                ["stale_rdm", "Stale RDMs, no host sees them"],
              ].map(([kind, label]) => (
                <tr key={kind}>
                  <td><Link to={`/luns?kind=${kind}`}>{label}</Link></td>
                  <td className="n">{num(k[kind] ?? 0)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
        <section className="pn" aria-labelledby="h-risk">
          <div className="ph"><h2 id="h-risk">Topology risks</h2><span className="note">from the latest inventory</span></div>
          {issues.length === 0 ? (
            <div className="empty">No data problems found.</div>
          ) : (
            <table>
              <tbody>
                {issues.map(([kind, n]) => (
                  <tr key={kind}>
                    <td>{kind === "path_host_blind" ? <Link to="/vms?problems=1">{issueText[kind]}</Link> : issueText[kind] ?? kind}</td>
                    <td className="n">{num(n)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
      </div>
      <p className="note">Arrays, fabrics, alerts and capacity appear here as their collectors are added (build steps 4 and 5).</p>
    </>
  );
}
