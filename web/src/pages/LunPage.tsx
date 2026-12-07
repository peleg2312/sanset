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
          <div><small>Array, storage group</small><b className="muted">from the array collectors</b></div>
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
      <section className="pn" aria-labelledby="h-hosts">
        <div className="ph"><h2 id="h-hosts">Hosts that see it</h2><span className="note">{num((d.HostRefs ?? []).length)}</span></div>
        <div className="pb"><Refs kind="host" refs={d.HostRefs} empty="No host sees it." /></div>
      </section>
    </>
  );
}
