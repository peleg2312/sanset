// What if, new workload for a compute cluster: the datastore clusters its
// hosts already mount, best first (docs/whatif.md, docs/sites.md).
import { Fragment, useState } from "react";
import { bytes, num, type WIDSChoice, type WIScope } from "../api";
import { ArrayLink } from "../components/ArrayLink";

const stateCls: Record<string, string> = { ok: "ok", warn: "warn", bad: "bad", nodata: "muted" };

/** A storage system under a datastore cluster: a PowerMax opens its array page. */
function Sys({ s }: { s: string }) {
  const [platform, name] = s.split("\u0000");
  return platform === "powermax" ? <ArrayLink name={name} /> : <>{`${platform === "netapp" ? "NetApp" : platform === "powerflex" ? "PowerFlex" : platform} ${name}`}</>;
}

export function WhatIfScope({ s }: { s?: WIScope }) {
  if (!s || s.VCenters.length === 0) return null;
  return (
    <p className="note">
      Ranked: only storage that {s.VCenters.length === 1 ? `vCenter ${s.VCenters[0]}` : `vCenters ${s.VCenters.join(", ")}`} already reaches{s.Site ? `, at site ${s.Site}` : ""}.
      {s.Left ? ` ${num(s.Left)} other arrays and pools left out.` : ""}
    </p>
  );
}

export function WhatIfDSClusters({ c: all }: { c: WIDSChoice[] }) {
  const [more, setMore] = useState(false);
  const c = more ? all : all.slice(0, 8);
  return (<>
    <table className="plan-tbl wi-tbl">
      <thead><tr><th>#</th><th>Datastore cluster</th><th className="wi-r">Mounted</th><th className="wi-r">Size</th><th className="wi-r">VMs</th><th>Storage under it</th><th className="wi-r">Headroom</th><th>Why</th></tr></thead>
      <tbody>
        {c.map((x, i) => (
          <tr key={x.VC + "/" + x.Name}>
            <td>{i + 1}</td>
            <td><b>{x.Name}</b><span className="sub">{x.VC}{x.Site ? ` · ${x.Site}` : ""}</span></td>
            <td className="wi-r" title="Datastores every host of the cluster sees">{x.Mounted} of {x.Datastores}</td>
            <td className="wi-r">{bytes(x.SizeBytes)}</td>
            <td className="wi-r">{num(x.VMs)}</td>
            <td>{x.Systems.length ? x.Systems.map((y, i) => <Fragment key={y}>{i ? ", " : ""}<Sys s={y} /></Fragment>) : <span className="muted">not polled</span>}</td>
            <td className={`wi-r wi-${stateCls[x.State] ?? "muted"}`}><b>{x.Headroom == null ? "—" : `${x.Headroom.toFixed(0)}%`}</b></td>
            <td className="muted">{x.Why}</td>
          </tr>
        ))}
      </tbody>
    </table>
    {c.length < all.length && <button type="button" className="linkish" onClick={() => setMore(true)}>Show all {all.length}</button>}
  </>);
}
