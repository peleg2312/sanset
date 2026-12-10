import { Link } from "react-router-dom";
import { ms } from "../format";
import { portLink } from "../api";
import type { TargetPort } from "../data/perf";

// The array target ports a path reaches (NetApp LIFs, PowerMax front-end ports), one short line each:
// latency, busy %, MB/s and the MDS port they log in on. A one-line call-out says "1 of 4 ... busy".
const pct = (v: number | null | undefined) => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : v.toFixed(0)}%`);
const mbs = (v: number | null | undefined) => (v == null ? "–" : `${v < 10 ? v.toFixed(1) : v.toFixed(0)} MB/s`);

export function TargetPorts({ ports, notes }: { ports?: TargetPort[] | null; notes?: string[] | null }) {
  if (!ports?.length) return null;
  const worst = ports.some((p) => p.State === "bad") ? "crit" : ports.some((p) => p.State === "warn") ? "warn" : "";
  return (
    <section className="tport" aria-label="Array target ports">
      {notes?.map((n) => <div key={n} className={`callout ${worst}`}>{n}</div>)}
      <div className="tp-list">
        {ports.map((p) => (
          <div key={p.WWPN} className={`tp-row ${p.State === "bad" ? "crit" : p.State === "warn" ? "warn" : ""}`} title={`${p.Platform === "netapp" ? "NetApp LIF" : "PowerMax port"} ${p.Name} on ${p.System}${p.Sub ? `, ${p.Sub}` : ""}${p.Fabric ? `, fabric ${p.Fabric}` : ""}`}>
            <b>{p.Name}</b>
            <span className="tp-sub">{p.Fabric && `${p.Fabric} · `}{p.Platform === "netapp" ? p.Sub || p.System : p.System}</span>
            <span>{ms(p.LatMs)}</span>
            <span>{pct(p.Busy)} busy</span>
            <span>{mbs(p.MBps)}</span>
            {p.Switch && <Link to={portLink(p.Switch, p.SwitchPort ?? "")} className="tp-mds">{p.Switch} {p.SwitchPort}{p.MDSUtil != null ? ` ${pct(p.MDSUtil * 100)}` : ""}{p.MDSTxWait != null && p.MDSTxWait >= 1 ? `, TxWait ${pct(p.MDSTxWait)}` : ""}</Link>}
          </div>
        ))}
      </div>
    </section>
  );
}
