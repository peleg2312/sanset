import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, bytes, enc, num, refLink, type LUNDetail } from "../api";
import { Failed, Loading } from "../components/Status";
import { kindTag } from "./LunList";

const verdicts: Record<string, [string, string]> = {
  in_use: ["In use. Do not remove.", "crit"],
  do_not_delete: ["Do not remove: used two ways.", "crit"],
  remove_mapping_first: ["Not yet: remove the stale RDM mappings first.", "warn"],
  unmask_first: ["Not yet: unmask it from its hosts first.", "warn"],
  safe_to_unmask: ["No VMware user found.", "ok"],
};

function Refs({ kind, refs, empty }: { kind: string; refs: string[] | null; empty: string }) {
  const r = refs ?? [];
  if (r.length === 0) return <span className="muted">{empty}</span>;
  return (
    <div style={{ display: "flex", flexWrap: "wrap", gap: "6px 14px" }}>
      {r.slice(0, 300).map((x) => <Link key={x} to={refLink(kind, x)}>{x}</Link>)}
      {r.length > 300 && <span className="muted">and {num(r.length - 300)} more</span>}
    </div>
  );
}

export function LunPage() {
  const { naa = "" } = useParams();
  const q = useQuery({ queryKey: ["lun", naa], queryFn: ({ signal }) => api<LUNDetail>(`/api/luns/${enc(naa)}`, signal) });
  if (q.isPending) return <Loading what={naa} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const [vtitle, vtone] = verdicts[d.Delete.Verdict] ?? [d.Delete.Verdict, "warn"];
  const [klabel, ktone] = kindTag[d.Kind] ?? [d.Kind, "info"];
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><Link to="/luns">LUNs and devices</Link> / <span className="mono">{d.NAA}</span></nav>
      <section className="pn pb" style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div style={{ display: "flex", flexWrap: "wrap", gap: 12, alignItems: "center" }}>
          <h1 className="mono" style={{ fontSize: 22, overflowWrap: "anywhere" }}>{d.NAA}</h1>
          <span className={`tag ${ktone}`}>{klabel}</span>
          {d.RDMNoHosts && <span className="tag crit">stale RDM</span>}
        </div>
        <div className="facts">
          <div><small>Size</small><b>{bytes(d.SizeBytes) || "unknown"}</b></div>
          <div><small>Hosts that see it</small><b>{num(d.Hosts)}</b></div>
          <div><small>VMs using it</small><b>{num(d.VMs)}</b></div>
          {d.PowerFlex ? (
            <div><small>PowerFlex volume</small><b>{d.PowerFlex.System} / {d.PowerFlex.Name}{d.PowerFlex.Snapshot ? " (snapshot)" : ""}</b><span className="note">pool {d.PowerFlex.Pool}, {d.PowerFlex.Type}</span></div>
          ) : d.PowerMax ? (
            <div><small>PowerMax device</small><b>{d.PowerMax.Array} / {d.PowerMax.Device}{d.PowerMax.Name ? ` (${d.PowerMax.Name})` : ""}</b><span className="note">storage group {(d.PowerMax.StorageGroups ?? []).join(", ") || "none"}</span></div>
          ) : (
            <div><small>Array, storage group</small><b className="muted">not known to Unisphere or PowerFlex</b></div>
          )}
        </div>
      </section>

      <section className={`verdict ${vtone}`} aria-labelledby="h-del">
        <span className="note" id="h-del">Can I remove this LUN?</span>
        <b>{vtitle}</b>
        <span>{d.Delete.Reason}</span>
        <span className="note">Checked: {d.Delete.Checked.join("; ")}. Not covered yet: {d.Delete.Missing.join(", ")}.</span>
      </section>

      <div className="grid">
        <section className="pn" aria-labelledby="h-ds">
          <div className="ph"><h2 id="h-ds">Datastores</h2></div>
          <div className="pb"><Refs kind="datastore" refs={d.DatastoreRefs} empty="Not a datastore." /></div>
        </section>
        <section className="pn" aria-labelledby="h-rdm">
          <div className="ph"><h2 id="h-rdm">RDM of</h2></div>
          <div className="pb"><Refs kind="vm" refs={d.RDMVMRefs} empty="No VM maps it as an RDM." /></div>
        </section>
      </div>
      <section className="pn" aria-labelledby="h-vms">
        <div className="ph"><h2 id="h-vms">VMs whose path reaches it</h2><span className="note">{num((d.VMRefs ?? []).length)}</span></div>
        <div className="pb"><Refs kind="vm" refs={d.VMRefs} empty="None." /></div>
      </section>
      {(d.OpenShift || (d.PVCs ?? []).length > 0) && (
        <section className="pn" aria-labelledby="h-pvc">
          <div className="ph"><h2 id="h-pvc">OpenShift volumes</h2><span className="note">{num((d.PVCs ?? []).length)}</span></div>
          <div className="pb">
            {(d.PVCs ?? []).length === 0 ? <span className="muted">No OpenShift persistent volume uses it.</span> : (
              <table>
                <thead><tr><th scope="col">Cluster / claim</th><th scope="col">Persistent volume</th><th scope="col">Pods</th></tr></thead>
                <tbody>
                  {(d.PVCs ?? []).map((p) => (
                    <tr key={p.Cluster + p.PV}>
                      <td>{p.Cluster} / {p.Claim || <span className="muted">no claim</span>}</td>
                      <td><span className="mono">{p.PV}</span> {p.Phase !== "Bound" && <span className="tag warn">{p.Phase}</span>}</td>
                      <td>{(p.Pods ?? []).length ? (p.Pods ?? []).join(", ") : <span className="muted">no running pod</span>}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </div>
        </section>
      )}
      {d.PowerFlex && (
        <section className="pn" aria-labelledby="h-sdc">
          <div className="ph"><h2 id="h-sdc">PowerFlex SDC mappings</h2><span className="note">{num((d.PowerFlex.SDCs ?? []).length)}</span></div>
          <div className="pb">
            {(d.PowerFlex.SDCs ?? []).length === 0 ? <span className="muted">Mapped to no SDC.</span> : (
              <div style={{ display: "flex", flexWrap: "wrap", gap: "6px 18px" }}>
                {(d.PowerFlex.SDCs ?? []).map((m) => (
                  <span key={m.SDC}>{m.SDC} <span className="muted mono">{m.IP}</span>{m.OS.toLowerCase() !== "esx" && <span className="tag crit" style={{ marginLeft: 6 }}>{m.OS || "not ESXi"}</span>}</span>
                ))}
              </div>
            )}
          </div>
        </section>
      )}
      <section className="pn" aria-labelledby="h-hosts">
        <div className="ph"><h2 id="h-hosts">Hosts that see it</h2><span className="note">{num((d.HostRefs ?? []).length)}</span></div>
        <div className="pb"><Refs kind="host" refs={d.HostRefs} empty="No host sees it." /></div>
      </section>
    </>
  );
}
