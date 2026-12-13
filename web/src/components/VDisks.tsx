import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, bytes, enc, num, objLink, qs, shortNAA, type VMDisksResp, type VDisk } from "../api";

// A VM's virtual disks as vCenter lists them, RVTools style (docs/vsphere-facts.md): the SCSI
// controller and unit DBAs quote ("scsi2:7"), thin or thick, RDM physical or virtual, sharing.
// From the vCenter export SANset already reads; a kuparashit-only vCenter shows "not read".

const provText: Record<string, string> = { thin: "Thin", "thick-lazy": "Thick, lazy zeroed", "thick-eager": "Thick, eager zeroed" };
const busText: Record<string, string> = { physicalSharing: "physical", virtualSharing: "virtual" };

function kind(d: VDisk): { text: string; title?: string; warn?: boolean } {
  if (d.Provision === "rdm" || d.RDM) {
    if (d.RDMMode === "physical") return { text: "RDM, physical", title: "Physical compatibility: no VM snapshots (so no snapshot-based backup of this disk) and no Storage vMotion of the RDM" };
    if (d.RDMMode === "virtual") return { text: "RDM, virtual", title: "Virtual compatibility: VM snapshots work; the guest does not see the array's SCSI device" };
    return { text: "RDM" };
  }
  return { text: provText[d.Provision] ?? (d.Provision || "not given") };
}

export function VDisks({ vc, vm }: { vc: string; vm: string }) {
  const [all, setAll] = useState(false);
  const q = useQuery({ queryKey: ["vdisks", vc, vm], queryFn: ({ signal }) => api<VMDisksResp>(`/api/vsphere/vm-disks${qs({ vc, vm })}`, signal), staleTime: 60_000 });
  if (q.isPending || q.isError) return null;
  const r = q.data;
  const head = <div className="ph"><h2 id="vdisks-h">Virtual disks<span className="count">{r.Read ? num(r.Disks.length) : ""}</span></h2><span className="note">as vCenter lists them</span></div>;
  if (!r.Read) {
    return (
      <section className="pn vmp" aria-labelledby="vdisks-h">
        {head}
        <div className="pb note">Not read: SCSI unit, thin or thick and RDM mode come from a vCenter source. This VM's vCenter is read from the kuparashit export only.</div>
      </section>
    );
  }
  const shown = all ? r.Disks : r.Disks.slice(0, 12);
  const shared = r.Disks.some((d) => (d.BusSharing && d.BusSharing !== "noSharing") || d.Sharing === "sharingMultiWriter");
  return (
    <section className="pn vmp" aria-labelledby="vdisks-h">
      {head}
      <div className="scroll">
        <table className="disklist vdl">
          <thead><tr><th title="Controller and unit, as the guest and vCenter name it">Disk</th><th className="n">Size</th><th>Type</th><th>On</th><th title="Disk sharing (multi-writer) and the SCSI controller's bus sharing">Sharing</th><th>Mode</th><th className="n" title="vCenter Limit - IOPs on the disk: I/O over it waits in ESXi">IOPS limit</th></tr></thead>
          <tbody>
            {shown.map((d, i) => {
              const k = kind(d);
              const bus = busText[d.BusSharing];
              return (
                <tr key={`${d.Unit}-${i}`}>
                  <td className="mono"><b>{d.Unit || "?"}</b></td>
                  <td className="n">{d.SizeKB != null ? bytes(d.SizeKB * 1024) : <span className="muted">–</span>}</td>
                  <td title={k.title}>{k.text}</td>
                  <td>{d.RDM ? <Link className="mono" to={`/luns/${enc(d.RDM)}`} title={d.RDM}>NAA {shortNAA(d.RDM)}</Link> : d.Datastore ? <Link to={objLink("datastore", { vc, name: d.Datastore })}>{d.Datastore}</Link> : <span className="muted">–</span>}</td>
                  <td>{d.Sharing === "sharingMultiWriter" ? "multi-writer" : ""}{d.Sharing === "sharingMultiWriter" && bus ? ", " : ""}{bus ? `bus ${bus}` : ""}{!bus && d.Sharing !== "sharingMultiWriter" && <span className="muted">none</span>}</td>
                  <td className="muted">{(d.Mode || "").replace(/_/g, " ")}</td>
                  <td className="n">{d.IOPSLimit != null ? <b className="crit">{num(d.IOPSLimit)}</b> : <span className="muted">none</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {r.Disks.length > 12 && (
        <div className="st-foot">
          <span>{all ? num(r.Disks.length) : 12} of {num(r.Disks.length)} disks</span>
          <button type="button" className="more" aria-expanded={all} onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${num(r.Disks.length)}`}</button>
        </div>
      )}
      {shared && <p className="note" style={{ margin: "6px 12px 10px" }}>Shared disks or a shared SCSI bus (clustering: Oracle RAC, WSFC): no vMotion with physical bus sharing and no VM snapshots on those disks.</p>}
    </section>
  );
}
