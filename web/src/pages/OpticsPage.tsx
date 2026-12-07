import "./fabric.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type OpticPort, type OpticsResp } from "../api";
import { Failed, Loading } from "../components/Status";

const states: { state: OpticPort["State"]; title: string; note: string }[] = [
  { state: "bad", title: "Failing", note: "Below the optic's alarm level: the link is down or about to drop." },
  { state: "weak", title: "Weak", note: "Below the optic's warning level: bits get lost, CRC errors follow." },
  { state: "dropping", title: "Dropping", note: "Still above the warning level, but falling against its own last 7 days." },
];

function dbm(v: number) {
  return v.toFixed(1);
}

function attached(p: OpticPort) {
  if (p.Kind === "host" && p.Host) {
    const [vc, h] = p.Host.split("/");
    return <Link to={`/hosts/${enc(vc)}/${enc(h)}`}>{p.Attached}</Link>;
  }
  return <>{p.Attached}</>;
}

// SFP optics: Rx/Tx light levels against each optic's own limits and its own normal.
export function OpticsPage() {
  const [all, setAll] = useState<Record<string, boolean>>({});
  const q = useQuery({ queryKey: ["optics"], queryFn: ({ signal }) => api<OpticsResp>("/api/fabric/optics", signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="optics" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const problems = d.Bad + d.Weak + d.Dropping;
  return (
    <>
      <div className="st-head">
        <h1>Optics<small>{problems ? `${num(problems)} of ${num(d.Total)} need a look` : `${num(d.Total)} optics, all fine`}</small></h1>
        <p className="note">SFP light levels, read hourly. Each optic is checked against its own warning and alarm levels, and against its own last 7 days.</p>
      </div>
      {d.Errors?.length ? <p className="note warn">Some readings are missing: {d.Errors.join("; ")}</p> : null}
      {!d.Total && (
        <section className="pn cg-empty">
          <p>No optic readings yet. They arrive within an hour of the collector starting; a switch whose release refuses "show interface transceiver details" is asked again a day later.</p>
        </section>
      )}
      {d.Total > 0 && !problems && (
        <section className="pn cg-empty">
          <p>Every optic is above its warning level and within {d.DropDB} dB of its normal.</p>
        </section>
      )}
      {states.map(({ state, title, note }) => {
        const rows = d.Ports.filter((p) => p.State === state);
        if (!rows.length) return null;
        return (
          <section key={state} className="pn cg-sec fadein" aria-label={title}>
            <div className="ph"><h2>{title}<small>{num(rows.length)}</small></h2><span className="note">{note}</span></div>
            <table className="fixed cg-tbl op-tbl">
              <thead>
                <tr>
                  <th>Port</th><th>Attached</th><th className="r" title="Received light now, dBm">Rx</th>
                  <th className="r" title="Against its median of the last 7 days">vs 7 days</th>
                  <th className="r" title="Distance to the optic's own low warning level">To warning</th>
                  <th className="r" title="Transmitted light now, dBm">Tx</th><th className="r">Temp</th><th className="r" title="CRC errors, last 24 hours">CRC 24h</th>
                </tr>
              </thead>
              <tbody>
                {rows.slice(0, all[state] ? 500 : 12).map((p) => (
                  <tr key={`${p.Switch}/${p.Port}`} title={p.Text}>
                    <td><Link to={`/fabric/${enc(p.Switch)}`}>{p.Switch}</Link> {p.Port}<span className={`cg-fab f${p.Fabric.toLowerCase()}`}>{p.Fabric}</span></td>
                    <td>{attached(p)}</td>
                    <td className={`r ${state === "ok" ? "" : "op-bad"}`}>{dbm(p.RxDBm)}</td>
                    <td className="r">{p.RxNormal ? (p.RxDrop > 0.05 ? `−${p.RxDrop.toFixed(1)} dB` : "steady") : "–"}</td>
                    <td className="r">{p.RxWarnLo ? `${p.RxMargin > 0 ? "" : "−"}${Math.abs(p.RxMargin).toFixed(1)} dB` : "–"}</td>
                    <td className="r">{dbm(p.TxDBm)}</td>
                    <td className="r">{p.TempC ? `${p.TempC.toFixed(0)}°` : "–"}</td>
                    <td className={`r ${p.CRC24h ? "op-bad" : ""}`}>{p.CRC24h ? num(p.CRC24h) : "–"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {rows.length > 12 && !all[state] && (
              <p className="cg-foot"><button type="button" className="btn xs" onClick={() => setAll({ ...all, [state]: true })}>Show all {num(Math.min(rows.length, 500))}</button></p>
            )}
            <p className="note cg-foot">{rows[0].Text}</p>
          </section>
        );
      })}
      <p className="note" style={{ margin: "4px 2px" }}>
        Rx is the light arriving from the far end: a falling Rx usually means a dirty or bent fibre, a bad patch panel or a failing optic at the other end. Tx is the switch's own optic. Clean the fibre first; replace the optic if Rx stays low.
      </p>
    </>
  );
}
