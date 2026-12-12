import { Link } from "react-router-dom";
import { enc, fiLink, portLink, shortNAA, type HostDegraded, type PathCount } from "../api";
import { degradedTargets, onePathLUNs, onePathText } from "../degraded";

/**
 * "Already degraded": one warning line when a host already runs with a path down (one fabric, no path,
 * an HBA down), with links to where the down HBAs are. On the VM page it names the VM's host and adds its
 * LUNs left on one path. Nothing when all is well or not known (api topology/degraded.go).
 */
// "Already degraded: Already on one fabric" said it twice: the label keeps "Already", the line drops it.
const line = (l: string, afterHost: boolean) => {
  if (!l.startsWith("Already ")) return afterHost ? `: ${l}` : l;
  const t = l.slice("Already ".length);
  return afterHost ? ` ${t}` : t.charAt(0).toUpperCase() + t.slice(1);
};

export function DegradedNote({ d, host, counts }: { d?: HostDegraded | null; host?: { vc: string; name: string }; counts?: PathCount[] | null }) {
  const one = onePathText(onePathLUNs(counts).map(shortNAA));
  if (!d && !one) return null;
  const targets = degradedTargets(d);
  return (
    <div className="stale-note" role="status">
      {d && (
        <span title={d.Line}>
          <b>Already degraded:</b>{" "}
          {host && <>host <Link to={`/hosts/${enc(host.vc)}/${enc(host.name)}`}>{host.name}</Link></>}
          {line(d.Line, !!host)}
          {targets.map((t) => <span key={t.label}> <Link to={"sw" in t ? portLink(t.sw, t.port) : fiLink(t.domain, t.side)}>{t.label}</Link></span>)}
        </span>
      )}
      {one && <span title="Live paths per LUN: one more failure on that path and the LUN is lost"><b>{d ? "Also:" : "Already degraded:"}</b> {one}.</span>}
    </div>
  );
}
