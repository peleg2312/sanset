import { Link } from "react-router-dom";
import { enc, shortNAA, type PathRow } from "../api";

// SanPath draws VM → host → HBA → FI → MDS port → array port → device, one
// lane per HBA, coloured by fabric. Hops SANset does not collect yet are drawn dashed.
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
              <div key={l.WWPN} className={`path${l.Fabric ? ` fabric-${l.Fabric.toLowerCase()}` : ""}`} role="list" aria-label={`Path ${i + 1} through HBA ${l.WWPN}${l.Fabric ? `, fabric ${l.Fabric}` : ""}`}>
                <Node label="VM" value={vm.Name} />
                <Node label="ESXi host" value={l.Host} to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`} />
                <Node label={`HBA ${i + 1}${l.Fabric ? `, fabric ${l.Fabric}` : ""}`} value={l.WWPN} />
                <Node label="Fabric interconnect" value={l.UCSDomain ? `${l.UCSDomain} FI-${l.FISide}` : l.FI || "unknown"} />
                {l.Switch ? (
                  <Node label={`MDS port, VSAN ${l.VSAN}`} value={`${l.Switch} ${l.SwitchPort}`} />
                ) : (
                  <Node label="MDS port" value="not logged in to a polled switch" later />
                )}
                <Node {...targetNode(l)} />
                {l.Array ? (
                  <Node label={`Storage group, array ${l.Array}`} value={(l.StorageGroups ?? []).join(", ") || "in no storage group"} bad={!(l.StorageGroups ?? []).length} />
                ) : (
                  <Node label="Storage group" value="not known to Unisphere" later />
                )}
                <Node label={l.HostSeesLUN ? (l.Device ? `Device ${l.Device}` : "Device") : "Device, host does not see it"} value={shortNAA(naa)} to={`/luns/${enc(naa)}`} bad={!l.HostSeesLUN} />
              </div>
            );
          })}
        </figure>
      ))}
      <p className="note">MDS port and zoned array ports come from the switches' FLOGI database and active zoneset. Storage groups and devices come from Unisphere.</p>
    </div>
  );
}

function targetNode(l: PathRow): { label: string; value: string; later?: boolean; bad?: boolean } {
  const t = l.Targets ?? [];
  if (!l.Switch) return { label: "Array port", value: "unknown", later: true };
  if (t.length === 0 && !l.ZonesRead) return { label: "Array port", value: `zones of fabric ${l.Fabric || "?"} not read`, later: true };
  if (t.length === 0) return { label: "Array port", value: "HBA is in no active zone", bad: true };
  const first = `${t[0].WWPN}${t[0].SwitchPort ? ` on ${t[0].Switch} ${t[0].SwitchPort}` : ""}`;
  return { label: t.length === 1 ? "Zoned array port" : `Zoned array ports (${t.length})`, value: t.length === 1 ? first : `${first} +${t.length - 1}` };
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
