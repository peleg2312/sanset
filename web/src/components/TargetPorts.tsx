import { pmaxPortHref } from "../dellLinks";
import { naLIFHref, objLink } from "../data/objects";
import { useState } from "react";
import { Link } from "react-router-dom";
import { ms } from "../format";
import { portLink } from "../api";
import type { TargetPort } from "../data/perf";

// The array target ports a path reaches (NetApp LIFs, PowerMax front-end ports). One short line by default
// ("2 of 8 NetApp LIFs busy, worst lif_fc_b2 96%", or "8 array ports, all fine"); "show" opens a compact
// table, worst first. A VM on many LIFs once got a long run of rows; that is now behind the toggle.
const pct = (v: number | null | undefined) => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : v.toFixed(0)}%`);
const mbs = (v: number | null | undefined) => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : v.toFixed(0)} MB/s`);
const rank = (p: TargetPort) => (p.State === "bad" ? 0 : p.State === "warn" ? 1 : p.State === "nodata" ? 3 : 2);
const alua = (p: TargetPort) => (p.Platform !== "netapp" ? "" : p.ALUA === "optimized" ? "direct" : p.ALUA === "non-optimized" ? "other node" : "?");

export function TargetPorts({ ports, notes }: { ports?: TargetPort[] | null; notes?: string[] | null }) {
  const [open, setOpen] = useState(false);
  if (!ports?.length) return null;
  const worst = ports.some((p) => p.State === "bad") ? "crit" : ports.some((p) => p.State === "warn") ? "warn" : "";
  const na = ports.some((p) => p.Platform === "netapp");
  const line = notes?.length ? notes.join("; ") : `${ports.length} array ${ports.length === 1 ? "port" : "ports"}${ports.some((p) => p.State !== "nodata") ? ", none busy." : ", no numbers yet."}`;
  const rows = [...ports].sort((a, b) => rank(a) - rank(b) || (b.Busy ?? -1) - (a.Busy ?? -1));
  return (
    <section className="tport" aria-label="Array target ports">
      <div className={`tp-line ${notes?.length ? `callout ${worst}` : "note"}`}>
        {line}{" "}
        <button type="button" className="link" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide the ports" : "Show the ports"}</button>
      </div>
      {open && (
        <table className="tp-table">
          <thead><tr><th>Port</th><th>{na && rows.some((p) => p.Platform !== "netapp") ? "Node / array" : na ? "Node" : "Array"}</th><th>Fabric</th><th>Busy</th><th>Latency</th><th>MB/s</th>{na && <th>LUN node</th>}<th>MDS port</th></tr></thead>
          <tbody>
            {rows.map((p) => (
              <tr key={p.WWPN} className={p.State === "bad" ? "crit" : p.State === "warn" ? "warn" : ""} title={`${p.Platform === "netapp" ? "NetApp LIF" : "PowerMax port"} ${p.Name} on ${p.System}${p.Sub ? `, home ${p.Sub}` : ""}`}>
                <td className="mono">{p.Platform === "netapp" ? <Link to={naLIFHref(p.WWPN)}>{p.Name}</Link> : <Link to={pmaxPortHref(p.System, p.Name)}>{p.Name}</Link>}</td>
                <td>{p.Platform === "netapp" ? ((p.Node || p.Sub) ? <Link to={objLink("netapp-node", { cluster: p.System, node: p.Node || p.Sub })}>{p.Node || p.Sub}</Link> : p.System) : <Link to={`/arrays/${encodeURIComponent(p.System)}`}>{p.System}</Link>}</td>
                <td>{p.Fabric || "–"}</td>
                <td>{p.State === "bad" || p.State === "warn" ? <span className={`tp-busy ${p.State === "bad" ? "crit" : "warn"}`}>{pct(p.Busy)}</span> : pct(p.Busy)}</td>
                <td>{ms(p.LatMs)}</td>
                <td>{mbs(p.MBps)}</td>
                {na && <td>{alua(p)}</td>}
                <td>{p.Switch ? <Link to={portLink(p.Switch, p.SwitchPort ?? "")}>{p.Switch} {p.SwitchPort}{p.MDSUtil != null ? ` ${pct(Math.min(p.MDSUtil, 1) * 100)}` : ""}{p.MDSTxWait != null && p.MDSTxWait >= 1 ? `, TxWait ${pct(p.MDSTxWait)}` : ""}</Link> : "–"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}
