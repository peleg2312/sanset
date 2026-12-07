import "./fabric.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type CongestedPort, type CongestionResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";

const roles: { role: CongestedPort["Role"]; title: string; note: string }[] = [
  { role: "culprit", title: "Culprits", note: "The device on this port causes the congestion: slow to take frames (slow drain) or asking for more than its link carries." },
  { role: "spreading", title: "Spreading between switches", note: "Inter-switch links carrying the congestion back towards the senders." },
  { role: "victim", title: "Victims", note: "Devices held back by congestion they did not cause." },
];

const causeText: Record<string, string> = {
  "slow-drain": "Slow drain", "over-utilization": "Over-utilization", victim: "Held back", "isl-tx": "Far end congested", "isl-rx": "Holding credits",
};

function pct(v: number): string {
  return v >= 10 ? `${v.toFixed(0)}%` : v >= 0.1 ? `${v.toFixed(1)}%` : v > 0 ? "<0.1%" : "–";
}

function attached(p: CongestedPort) {
  if (p.Kind === "host" && p.Host) {
    const [vc, h] = p.Host.split("/");
    return <Link to={`/hosts/${enc(vc)}/${enc(h)}`}>{p.Attached}</Link>;
  }
  return <>{p.Attached}</>;
}

// Fabric congestion: Cisco's culprit / victim reading of TxWait and RxWait.
export function CongestionPage() {
  const [all, setAll] = useState<Record<string, boolean>>({});
  const q = useQuery({ queryKey: ["congestion"], queryFn: ({ signal }) => api<CongestionResp>("/api/fabric/congestion", signal), refetchInterval: 60_000 });
  if (q.isPending) return <Loading what="fabric congestion" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  return (
    <>
      <div className="st-head">
        <h1>Fabric congestion<small>{d.Ports.length ? `${num(d.Culprits)} culprit${d.Culprits === 1 ? "" : "s"} · ${num(d.Spreading)} spreading · ${num(d.Victims)} victim${d.Victims === 1 ? "" : "s"}` : "no congestion"}</small></h1>
        <p className="note">Last 15 minutes. Waiting counts from {d.TxWaitWarn}% of the time. Over-utilization: waiting on a link over {(d.UtilWarn * 100).toFixed(0)}% busy, or any link over {(d.UtilBad * 100).toFixed(0)}%.</p>
      </div>
      <StaleNote types={["mds"]} />
      {d.Errors?.length ? <p className="note warn">Some counters are missing: {d.Errors.join("; ")}</p> : null}
      {!d.RxWait && <p className="note">No switch reports RxWait (NX-OS 8.5 and later, 9.x), so victims show only where they also wait to transmit.</p>}
      {!d.Ports.length && (
        <section className="pn cg-empty">
          <p>No port waits for credits, and none runs over {(d.UtilBad * 100).toFixed(0)}% of line rate.</p>
        </section>
      )}
      {roles.map(({ role, title, note }) => {
        const rows = d.Ports.filter((p) => p.Role === role);
        if (!rows.length) return null;
        return (
          <section key={role} className="pn cg-sec fadein" aria-label={title}>
            <div className="ph"><h2>{title}<small>{num(rows.length)}</small></h2><span className="note">{note}</span></div>
            <table className="fixed cg-tbl">
              <thead>
                <tr><th>Port</th><th>Attached</th><th>Reading</th><th className="r">TxWait</th><th className="r">RxWait</th><th className="r">Util</th><th className="r" title="Credit loss recoveries, last 24 hours">Loss 24h</th><th className="r" title="Worst 15 minutes of TxWait in the last 24 hours">Peak 24h</th></tr>
              </thead>
              <tbody>
                {rows.slice(0, all[role] ? 500 : 12).map((p) => (
                  <tr key={`${p.Switch}/${p.Port}`} title={p.Text}>
                    <td><Link to={`/fabric/${enc(p.Switch)}`}>{p.Switch}</Link> {p.Port}<span className={`cg-fab f${p.Fabric.toLowerCase()}`}>{p.Fabric}</span></td>
                    <td>{attached(p)}</td>
                    <td><span className={`tag ${role === "culprit" ? "crit" : "warn"}`}>{causeText[p.Cause] ?? p.Cause}</span></td>
                    <td className="r">{pct(p.TxWaitPct)}</td>
                    <td className="r">{pct(p.RxWaitPct)}</td>
                    <td className="r">{p.Util ? `${(p.Util * 100).toFixed(0)}%` : "–"}</td>
                    <td className="r">{p.CreditLoss ? num(Math.round(p.CreditLoss)) : "–"}</td>
                    <td className="r">{pct(p.TxWaitPeak)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {rows.length > 12 && !all[role] && (
              <p className="cg-foot"><button type="button" className="btn xs" onClick={() => setAll({ ...all, [role]: true })}>Show all {num(Math.min(rows.length, 500))}</button></p>
            )}
            {role === "culprit" && <p className="note cg-foot">{rows[0].Text}</p>}
          </section>
        );
      })}
      <p className="note" style={{ margin: "4px 2px" }}>
        TxWait: time a port had frames to send and no credits. RxWait: time the switch held credits back from the device. Read as in Cisco's MDS congestion guide: TxWait on a device port means that device is the slow one; RxWait on a device port means it is a victim; on links between switches either means the congestion is spreading.
      </p>
    </>
  );
}
