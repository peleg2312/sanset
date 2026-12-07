import { Link } from "react-router-dom";
import { enc, shortNAA, type PathRow } from "../api";

// SanPath draws VM → host → HBA → FI → MDS port → array port → device, one
// lane per HBA. Hops SANset does not collect yet are drawn dashed.
export function SanPath({ vm, rows }: { vm: { VC: string; Name: string }; rows: PathRow[] }) {
  const byDev = new Map<string, PathRow[]>();
  for (const r of rows) byDev.set(r.NAA, [...(byDev.get(r.NAA) ?? []), r]);
  if (rows.length === 0) return <div className="empty">No path: the VM has no host or no LUN in the inventory.</div>;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 18 }}>
      {[...byDev.entries()].map(([naa, lanes]) => (
        <figure key={naa} style={{ margin: 0 }}>
          <figcaption className="note" style={{ marginBottom: 4 }}>
            {lanes[0].Via === "rdm" ? "RDM" : "Datastore"} device <span className="mono">{naa}</span>, {lanes.filter((l) => l.HostSeesLUN).length} of {lanes.length} paths seen by the host
          </figcaption>
          {lanes.map((l, i) => {
            return (
              <div key={l.WWPN} className="path" role="list" aria-label={`Path ${i + 1} through HBA ${l.WWPN}`}>
                <Node label="VM" value={vm.Name} />
                <Node label="ESXi host" value={l.Host} to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`} />
                <Node label={`HBA ${i + 1}`} value={l.WWPN} />
                <Node label="Fabric interconnect" value={l.FI || "unknown"} />
                <Node label="MDS port" value="step 4" later />
                <Node label="Array port" value="step 4" later />
                <Node label={l.HostSeesLUN ? "Device" : "Device, host does not see it"} value={shortNAA(naa)} to={`/luns/${enc(naa)}`} bad={!l.HostSeesLUN} />
              </div>
            );
          })}
        </figure>
      ))}
      <p className="note">Fabric A or B per HBA, MDS and array ports come from the MDS and array collectors (build step 4).</p>
    </div>
  );
}

function Node(p: { label: string; value: string; to?: string; later?: boolean; bad?: boolean }) {
  const cls = `nd${p.later ? " later" : ""}${p.bad ? " bad" : ""}`;
  const body = (
    <>
      <small>{p.label}</small>
      <b>{p.value}</b>
    </>
  );
  return (
    <div role="listitem" style={{ padding: "0 6px" }}>
      {p.to ? <Link className={cls} to={p.to}>{body}</Link> : <div className={cls}>{body}</div>}
    </div>
  );
}
