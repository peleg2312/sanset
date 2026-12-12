import { num, type FILane, type FIUplinkLoad } from "../api";
import { pinText } from "../fistate";

// FI uplink oversubscription and "one uplink down" (internal/api/fi_load.go):
// per FI uplink or SAN port-channel, the vHBAs and hosts on it, their nominal
// speed against the uplink, last week's peak at the MDS end, and the same
// with one uplink (or one port-channel member) down.

const pctOver = (x: number | null | undefined) => (x == null ? "–" : `${Math.round(x * 100)}%`); // after one down it may pass 100%
const tone = (x: number | null | undefined) => (x == null ? "muted" : x > 0.8 ? "crit" : x > 0.6 ? "warn" : undefined);
const ratio = (r: number | undefined) => (r ? `${r.toFixed(1)}:1` : "–");
const countedBy: Record<string, string> = { ucs: "pinned by UCS", logins: "MDS logins behind its port (UCS gave no pinning)", only: "the FI's only uplink" };

export function laneDown(l: FILane): string {
  if (!l.DownWhat) return l.DownNote ?? "–";
  const what = l.DownWhat === "one member" ? "one member down" : "lost, repinned";
  return `${what}: ${num(l.DownSpeedGbps)} Gbps left, ${ratio(l.DownRatio)}, peak ${pctOver(l.DownUtil)}`;
}

/** One lane's row cells (used on the FI page and the switch page). */
export function LaneCells({ l }: { l: FILane }) {
  return <>
    <td className="n" title={countedBy[l.CountedBy] ?? l.CountedBy}>{num(l.VHBAs)}{l.CountedBy === "logins" && <span className="sub muted">by logins</span>}</td>
    <td className="n">{num(l.Hosts)}</td>
    <td className="n" title={`${num(l.VHBAGbps)} Gbps of vHBAs on ${num(l.SpeedGbps)} Gbps`}>{ratio(l.Ratio)}</td>
    <td className="n"><span className={tone(l.PeakUtil)} title="Last 7 days' peak (5-minute) at the MDS end">{pctOver(l.PeakUtil)}</span></td>
    <td>{l.DownWhat
      ? <span className={tone(l.DownUtil)} title={l.DownNote}>{laneDown(l)}</span>
      : <span className="muted">{l.DownNote ?? "–"}</span>}</td>
  </>;
}

export function FILoadSection({ load }: { load: FIUplinkLoad }) {
  const lanes = load.Lanes ?? [];
  if (!lanes.length) return null;
  return (
    <section className="pn fadein" aria-labelledby="fi-load-h" data-testid="fi-load">
      <div className="ph"><h2 id="fi-load-h">Uplink load and one uplink down</h2><span className="note">vHBAs per uplink, last week's peak, and the same if one uplink or port-channel member goes down</span></div>
      {(load.Issues ?? []).map((i) => <div key={i} className="stale-note" role="status">{i}</div>)}
      <div className="scroll">
        <table className="fi-tbl">
          <thead><tr><th>Uplink</th><th className="n">Speed</th><th className="n">vHBAs</th><th className="n">Hosts</th><th className="n">vHBA : uplink</th><th className="n">Peak (7 d)</th><th>One down</th></tr></thead>
          <tbody>
            {lanes.map((l) => (
              <tr key={l.Lane} className={l.Over ? "hot" : undefined}>
                <td><b>{pinText(l.Lane)}</b>{l.Switch && <span className="sub">{l.Switch} {(l.Ports ?? []).join(", ")}</span>}</td>
                <td className="n">{l.SpeedGbps > 0 ? `${num(l.SpeedGbps)} Gbps` : "–"}</td>
                <LaneCells l={l} />
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {(load.Notes ?? []).map((n) => <p key={n} className="note muted">{n}</p>)}
    </section>
  );
}
