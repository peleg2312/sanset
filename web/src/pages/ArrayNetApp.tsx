import { Link } from "react-router-dom";
import { num, type NAArrayHealth, type NAPair } from "../api";
import { objectHref } from "../links";

// NetApp cluster components on the array page's Nodes tab (internal/api/netapp_ha.go, netapp_box.go):
// HA pairs with the takeover load and rolling upgrade readiness, spare disks per node,
// aggregates not online or rebuilding, and what was not read (never shown as fine).

const nodeHref = (cluster: string, node: string) => objectHref("node", { cluster, node });

function pct(v?: number | null) {
  return v == null ? "–" : `${Math.round(v)}%`;
}

function PairRow({ p, cluster }: { p: NAPair; cluster: string }) {
  const tone = p.Tone === "ok" ? "" : p.Tone;
  const ready = p.Ready === "not ready" ? "crit" : p.Ready === "not known" ? "muted" : "";
  return (
    <tr>
      <td><Link to={nodeHref(cluster, p.A)}>{p.A}</Link>{p.B ? <> / <Link to={nodeHref(cluster, p.B)}>{p.B}</Link></> : <span className="muted"> / partner not read</span>}</td>
      <td className="n">{pct(p.PeakA)}</td>
      <td className="n">{pct(p.PeakB)}</td>
      <td className="n"><b className={tone} title={p.Text}>{pct(p.Sum)}</b></td>
      <td><span className={ready} title={p.ReadyWhy}>{p.Ready}</span>{p.Ready !== "ready" && p.ReadyWhy ? <span className="sub">{p.ReadyWhy}</span> : null}</td>
    </tr>
  );
}

export function NetAppBox({ h, cluster }: { h: NAArrayHealth; cluster: string }) {
  const metric = h.Pairs.find((p) => p.Metric)?.Metric ?? "headroom used";
  const nodes = [...new Set((h.Spares ?? []).map((s) => s.Node))];
  const badAggrs = (h.Aggrs ?? []).filter((a) => (a.State && a.State !== "online") || (a.RAIDStatus && a.RAIDStatus !== "normal"));
  return (
    <div className="ar-sub">
      {h.NotRead && h.NotRead.length > 0 && <p className="note">Not read for this cluster: {h.NotRead.join(", ")}. They are not counted as fine.</p>}
      <h3>HA pairs: can the partner carry a takeover?</h3>
      {h.Pairs.length === 0 ? <p className="muted">No HA partners read (node_labels ha_partner).</p> : (
        <table className="st-tbl st-1l">
          <thead><tr><th>HA pair</th><th className="n" title={`Each node's ${metric}, highest of 7 days`}>First node peak</th><th className="n">Second node peak</th>
            <th className="n" title="Both nodes' work on one node, at the highest point they reached together in 7 days: over 100% the partner is past its optimal point">Together on one node</th>
            <th title="Rolling upgrade: every step is a takeover and a giveback of one node">Rolling upgrade</th></tr></thead>
          <tbody>{h.Pairs.map((p) => <PairRow key={p.A} p={p} cluster={cluster} />)}</tbody>
        </table>
      )}
      <p className="note">Load is {metric} (ONTAP's own optimal point is 100%) at the highest 15-minute point of the last 7 days.</p>
      <h3>Spare disks per node</h3>
      {nodes.length === 0 ? <p className="muted">Not read: Harvest's Disk template exports no disk_labels for this cluster.</p> : (
        <p>{nodes.map((n, i) => {
          const rows = (h.Spares ?? []).filter((s) => s.Node === n);
          const zero = rows.some((s) => s.Spares === 0 && s.InUse > 0 && !s.Shared);
          return <span key={n}>{i ? " · " : ""}<Link to={nodeHref(cluster, n)}>{n}</Link>{" "}
            <span className={zero ? "crit" : ""}>{rows.map((s) => (s.Shared && s.Spares === 0 ? `${s.Type} partitioned` : `${num(s.Spares)} ${s.Type}`)).join(", ")}</span></span>;
        })}</p>
      )}
      {badAggrs.length > 0 && <>
        <h3>Aggregates not normal</h3>
        <ul>{badAggrs.map((a) => <li key={a.Aggr}><Link to={objectHref("aggr", { cluster, aggr: a.Aggr })}>{a.Aggr}</Link>: {a.State !== "online" ? a.State : `RAID ${a.RAIDStatus}`}</li>)}</ul>
      </>}
    </div>
  );
}
