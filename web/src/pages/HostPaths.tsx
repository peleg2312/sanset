import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { enc, type ESXLUN, type HostALUA } from "../api";
import { hostAriaQ } from "../queries";
import { iops, ms } from "../format";
import { lunTotal } from "../lunlat";

/** Latency cell: amber from 5 ms, red from 20 ms (HBA); DAVG/KAVG use their own limits. */
function latCls(v: number | null | undefined, warn = 5, bad = 20): string {
  return v == null ? "n" : v >= bad ? "n crit" : v >= warn ? "n warn" : "n";
}

/**
 * The host's live paths by ALUA state (topology: zoning, masking, LUN maps). Aria's "Active" counts
 * optimized and non-optimized paths alike; this splits them. NetApp: a LIF on the LUN's own node is
 * active-optimized, on another reporting node active-non-optimized. PowerMax is active/active: all optimized.
 */
function AluaSplit({ a }: { a?: HostALUA }) {
  if (!a || !a.Total) return null;
  const opt = a.Optimized + a.ActiveActive;
  return (
    <div className="pb" style={{ display: "flex", gap: 24, flexWrap: "wrap", alignItems: "baseline", paddingTop: 0 }} aria-label="Paths by ALUA state">
      <span title="Paths the topology (zoning, masking, LUN maps, logins) gives this host: the split on the right adds up to this. ESXi's own counts (Aria) are above and can differ"><small className="muted">Live paths, by zoning and masking</small> <b>{a.Live}</b> <span className="muted">=</span></span>
      <span title="I/O goes here: NetApp LIFs on the LUN's own node, and every PowerMax path (active/active)"><small className="muted">Active-optimized</small> <b>{opt}</b></span>
      <span title="NetApp LIFs on the HA partner or another reporting node: used only when the optimized paths fail"><small className="muted">Active-non-optimized</small> <b className={a.NonOptimized && !a.Optimized && !a.ActiveActive ? "warn" : ""}>{a.NonOptimized}</b></span>
      {a.Unknown > 0 && <span title="NetApp paths whose LUN node or LIF node is not known"><small className="muted">Not known</small> <b>{a.Unknown}</b></span>}
      {a.Live - opt - a.NonOptimized - a.Unknown > 0 && <span title="Live paths to arrays with neither ALUA nor active/active known (PowerFlex, other)"><small className="muted">Other</small> <b>{a.Live - opt - a.NonOptimized - a.Unknown}</b></span>}
      {/* Not live is not part of the sum after "=": it read "972 = 972 + 0 + not live 972". Said on its own line. */}
      <span className="note">{a.Devices} LUN{a.Devices === 1 ? "" : "s"}{a.ActiveActive ? "; PowerMax paths are all active (active/active)" : ""}{a.Capped ? "; first 400 LUNs" : ""}</span>
      {a.Total > a.Live && <span className="note hp-notlive" title="Zoned and masked, but the HBA or the array port is not logged in"><b>{(a.Total - a.Live).toLocaleString("en-US")}</b> more zoned and masked paths are not live: the HBA or the array port is not logged in</span>}
    </div>
  );
}

const lunWorst = (l: ESXLUN) => lunTotal(l) ?? 0;

/**
 * The host's storage paths as ESXi reports them through Aria: total and active paths, the path policy,
 * each FC HBA's latency and IOPS, and each LUN's DAVG/KAVG when Aria collects them (aria hosts.go).
 */
export function HostPathsCard({ vc, name }: { vc: string; name: string }) {
  const q = useQuery(hostAriaQ(vc, name));
  const [allLUNs, setAllLUNs] = useState(false);
  const d = q.data;
  if (q.isPending || q.isError || !d) return null;
  if (!d.Read) {
    return (
      <section className="pn" aria-labelledby="h-apaths">
        <div className="ph"><h2 id="h-apaths">Paths</h2><span className="note">from Aria</span></div>
        <p className="pb muted" style={{ margin: 0 }}>Aria has no path counts or HBA numbers for this host yet (aria.hosts off, the host not in Aria, or the first hourly read not done).</p>
        <AluaSplit a={d.ALUA} />
      </section>
    );
  }
  const total = d.Paths, active = d.Active;
  const down = total != null && active != null ? total - active : 0;
  const tone = down > 0 ? (active === 0 || (total != null && active != null && active < total / 2) ? "crit" : "warn") : "";
  const luns = [...(d.LUNs ?? [])].sort((x, y) => lunWorst(y) - lunWorst(x));
  const shown = allLUNs ? luns : luns.slice(0, 10);
  return (
    <section className="pn" aria-labelledby="h-apaths">
      <div className="ph"><h2 id="h-apaths">Paths</h2><span className="note">as ESXi reports them, through Aria</span></div>
      <div className="pb" style={{ display: "flex", gap: 24, flexWrap: "wrap", alignItems: "baseline" }}>
        <span><small className="muted">Paths</small> <b>{total ?? "?"}</b></span>
        <span title="ESXi counts optimized and non-optimized paths as active alike: the split is below"><small className="muted">Active</small> <b className={tone}>{active ?? "?"}</b></span>
        <span><small className="muted">Policy</small> <b className="mono">{d.Policy || "?"}</b></span>
        {down > 0 && <span className={tone}><b>{down} path{down > 1 ? "s" : ""} standby or dead (Aria)</b></span>}
      </div>
      <AluaSplit a={d.ALUA} />
      {d.HBAs.length > 0 && (
        <div className="scroll">
          <table>
            <thead><tr><th>HBA</th><th>WWPN</th><th>Fabric</th><th className="n">Read latency</th><th className="n">Write latency</th><th className="n" title="Read + write">IOPS</th><th className="n" title="Time I/O waits in the adapter's queue">Queue</th></tr></thead>
            <tbody>
              {d.HBAs.map((h) => (
                <tr key={h.HBA}>
                  <td className="mono">{h.HBA}</td>
                  <td className="mono">{h.WWPN || <span className="muted">not FC or not read</span>}</td>
                  <td>{h.Fabric ? <span className={`tag ${h.Fabric === "B" ? "lane-b" : "lane-a"}`}>{h.Fabric}</span> : <span className="muted">?</span>}</td>
                  <td className={latCls(h.ReadMs)}>{ms(h.ReadMs)}</td>
                  <td className={latCls(h.WriteMs)}>{ms(h.WriteMs)}</td>
                  <td className="n" title={`read ${iops(h.ReadIOPS)} / write ${iops(h.WriteIOPS)}`}>{h.ReadIOPS == null && h.WriteIOPS == null ? "–" : iops((h.ReadIOPS ?? 0) + (h.WriteIOPS ?? 0))}</td>
                  <td className={latCls(h.QueueMs, 1, 2)}>{ms(h.QueueMs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {luns.length > 0 ? (
        <>
          <div className="scroll">
            <table>
              <thead><tr><th>LUN</th><th className="n" title="Device latency: HBA, fabric and array">DAVG</th><th className="n" title="Kernel latency: time in the ESXi storage stack">KAVG</th><th className="n" title="Queued in ESXi">QAVG</th><th className="n" title="Guest-visible device latency: DAVG + KAVG of the same sample">Total (DAVG + KAVG) ▾</th></tr></thead>
              <tbody>
                {shown.map((l) => (
                  <tr key={l.NAA} className={lunWorst(l) >= 25 || (l.KernelMs ?? 0) >= 2 ? "hot" : undefined}>
                    <td className="mono"><Link to={`/luns/${enc(l.NAA)}`}>{l.NAA}</Link></td>
                    <td className={latCls(l.DeviceMs, 15, 25)}>{ms(l.DeviceMs)}</td>
                    <td className={latCls(l.KernelMs, 1, 2)}>{ms(l.KernelMs)}</td>
                    <td className={latCls(l.QueueMs, 1, 2)}>{ms(l.QueueMs)}</td>
                    <td className={latCls(lunTotal(l), 15, 25)} title={l.TotalMs != null && Math.abs(l.TotalMs - (lunTotal(l) ?? 0)) >= 0.1 ? `Aria's own total counter reads ${ms(l.TotalMs)} (another sample)` : undefined}>{ms(lunTotal(l))}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {luns.length > 10 && (
            <div className="st-foot">
              <span>{luns.length} LUNs with ESXi latency (Aria); top {shown.length} shown, worst first</span>
              <button type="button" className="more" aria-expanded={allLUNs} onClick={() => setAllLUNs(!allLUNs)}>{allLUNs ? "Show fewer" : `Show all ${luns.length}`}</button>
            </div>
          )}
        </>
      ) : d.LUNNote ? <p className="pb note" style={{ margin: 0 }}>{d.LUNNote}.</p> : null}
    </section>
  );
}
