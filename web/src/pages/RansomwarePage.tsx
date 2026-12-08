// Ransomware signals from block storage (internal/api/ransomware.go,
// docs/ransomware.md): PowerMax storage groups whose data stopped reducing
// (encrypted data does not reduce), ONTAP ARP state of SAN volumes, ARP
// events, and what has no signal at all.
import "./storage.css";
import "./fabric.css";
import "./security.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, bytes, enc, fmtDateTime, num } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";

type SG = { Array: string; SG: string; Source: string; Unreducible: number; Share: number; BaseShare: number; DRR: number; BaseDRR: number; Days: number; Status: "signal" | "watch" | "learning" | "normal"; Why: string };
type Vol = { Cluster: string; SVM: string; Volume: string; State: "protected" | "learning" | "paused" | "off" | "unknown"; Raw: string };
type Ev = { Cluster: string; Node: string; Message: string; Volume: string; Severity: string; At: string; Signal: boolean };
type Gap = { What: string; Detail: string; Count: number };
type Resp = {
  Groups: SG[]; Signals: number; Watch: number; Learning: number; Normal: number;
  ONTAP: Vol[]; ONTAPCounts: Record<string, number>; Events: Ev[]; Gaps: Gap[]; Thresholds: Record<string, number>; Errors: string[];
};

const stTag: Record<string, string> = { signal: "crit", watch: "warn", learning: "info", normal: "ok", off: "crit", unknown: "warn", paused: "warn", protected: "ok" };
const pct = (x: number) => (x < 0 ? "–" : `${Math.round(100 * x)}%`);
const drr = (x: number) => (x > 0 ? `${x.toFixed(1)}:1` : "–");
// Rows drawn at first, then this many more per click: all 1,000+ groups and 300 volumes at once
// was a ~0.9 s freeze at 4x CPU (one long layout of ~1,400 table rows).
const STEP = 100;

export function RansomwarePage() {
  const q = useQuery({ queryKey: ["ransomware"], queryFn: ({ signal }) => api<Resp>("/api/ransomware", signal), refetchInterval: 5 * 60_000 });
  const [allVols, setAllVols] = useState(false);
  const [nGroups, setNGroups] = useState(STEP);
  const [nVols, setNVols] = useState(STEP);
  if (q.isPending) return <Loading what="ransomware signals" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const c = d.ONTAPCounts;
  const vols = allVols ? d.ONTAP : d.ONTAP.filter((v) => v.State !== "protected");
  const t = d.Thresholds;
  return (
    <>
      <div className="st-head">
        <div><h1>Ransomware signals<small>{d.Signals ? `${num(d.Signals)} signal${d.Signals === 1 ? "" : "s"}` : "no signal"}</small></h1><Purpose /></div>
        <details className="fz-how rp-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li><b>PowerMax</b>: encrypted data does not reduce. SANset learns each storage group's normal share of unreducible data over {t.learn_days} days (median, last day left out). <b>Signal</b>: up {Math.round(100 * t.rise_signal)} points or more and 1.5× its normal, with {bytes(t.min_growth_bytes)}+ more unreducible data. <b>Watch</b>: up {Math.round(100 * t.rise_watch)} points. Where Unisphere gives only the reduction ratio: a drop to {Math.round(100 * t.drr_signal)}% of normal.</li>
            <li><b>ONTAP</b>: the Autonomous Ransomware Protection state of each SAN volume (Harvest), and ARP events. ARP/AI covers SAN volumes from ONTAP 9.17.1.</li>
            <li>A signal is a reason to look, not proof: a backup landing on a new group or a database turning on encryption looks the same.</li>
          </ul>
        </details>
      </div>
      {d.Errors.length ? <p className="note warn">Some data is missing: {d.Errors.join("; ")}</p> : null}
      <div className="st-kpis">
        <a className={`kpi${d.Signals ? " crit" : ""}`} href="#groups"><b>{num(d.Signals)}</b><div><span>Signals</span><small>storage groups</small></div></a>
        <a className={`kpi${d.Watch ? " warn" : ""}`} href="#groups"><b>{num(d.Watch)}</b><div><span>Watch</span><small>rising, not yet a signal</small></div></a>
        <a className="kpi" href="#groups"><b>{num(d.Learning)}</b><div><span>Learning</span><small>under {t.learn_days} days of history</small></div></a>
        <a className="kpi" href="#groups"><b>{num(d.Normal)}</b><div><span>Normal</span><small>storage groups</small></div></a>
        <a className={`kpi${(c.off ?? 0) + (c.unknown ?? 0) ? " warn" : ""}`} href="#ontap"><b>{num(c.protected ?? 0)}</b><div><span>ONTAP volumes protected</span><small>{num(c.learning ?? 0)} learning, {num((c.off ?? 0) + (c.unknown ?? 0))} off</small></div></a>
      </div>
      <section className="pn rp-sec" aria-label="PowerMax storage groups" id="groups">
        <div className="ph"><h2>PowerMax storage groups<span className="count">{num(d.Groups.length)}</span></h2><span className="note">Signals first; normal groups are not listed</span></div>
        {d.Groups.length ? (
          <table className="fixed adv-tbl">
            <thead><tr><th>State</th><th>Array</th><th>Storage group</th><th className="r">Unreducible</th><th className="r">Share now</th><th className="r">Normal</th><th className="r">Reduction</th><th>Why</th></tr></thead>
            <tbody>
              {d.Groups.slice(0, nGroups).map((g) => (
                <tr key={g.Array + g.SG}>
                  <td><span className={`tag ${stTag[g.Status]}`}>{g.Status}</span></td>
                  <td className="mono" title={g.Array}>{arrayLabel(g.Array)}</td>
                  <td><Link to={`/luns?group=${enc(`${g.Array}/${g.SG}`)}`}>{g.SG}</Link></td>
                  <td className="r">{bytes(g.Unreducible)}</td>
                  <td className={`r${g.Status === "signal" ? " crit" : ""}`}>{pct(g.Share)}</td>
                  <td className="r">{pct(g.BaseShare)}</td>
                  <td className="r" title="data reduction ratio now, normally">{drr(g.DRR)}<small className="rp-sub">{drr(g.BaseDRR)}</small></td>
                  <td className="note">{g.Why}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : <p className="empty">Every storage group reduces as it normally does.</p>}
        {d.Groups.length > nGroups && <p className="note rp-foot">First {num(nGroups)} of {num(d.Groups.length)}. <button type="button" className="more" onClick={() => setNGroups(nGroups + STEP * 5)}>Show {num(Math.min(STEP * 5, d.Groups.length - nGroups))} more</button></p>}
      </section>
      <section className="pn rp-sec" aria-label="ONTAP SAN volumes" id="ontap">
        <div className="ph">
          <h2>ONTAP SAN volumes<span className="count">{num(vols.length)}</span></h2>
          <div className="seg sm" role="group" aria-label="Which volumes">
            <button type="button" aria-pressed={!allVols} onClick={() => { setAllVols(false); setNVols(STEP); }}>Not protected</button>
            <button type="button" aria-pressed={allVols} onClick={() => { setAllVols(true); setNVols(STEP); }}>All</button>
          </div>
        </div>
        {vols.length ? (
          <table className="fixed adv-tbl">
            <thead><tr><th>ARP</th><th>Cluster</th><th>SVM</th><th>Volume</th><th>As ONTAP says</th></tr></thead>
            <tbody>{vols.slice(0, nVols).map((v) => <tr key={v.Cluster + v.SVM + v.Volume}><td><span className={`tag ${stTag[v.State]}`}>{v.State}</span></td><td>{v.Cluster}</td><td>{v.SVM}</td><td className="mono">{v.Volume}</td><td className="mono">{v.Raw || "–"}</td></tr>)}</tbody>
          </table>
        ) : <p className="empty">{d.ONTAP.length ? "Every SAN volume has ARP on." : "No ONTAP SAN volumes in Harvest."}</p>}
        {vols.length > nVols && <p className="note rp-foot">First {num(nVols)} of {num(vols.length)}. <button type="button" className="more" onClick={() => setNVols(nVols + STEP * 5)}>Show {num(Math.min(STEP * 5, vols.length - nVols))} more</button></p>}
      </section>
      <section className="pn rp-sec" aria-label="ARP events">
        <div className="ph"><h2>ARP events<span className="count">{num(d.Events.length)}</span></h2><span className="note">Last 7 days, from Harvest's EMS collector</span></div>
        {d.Events.length ? (
          <table className="fixed adv-tbl">
            <thead><tr><th>When</th><th>Cluster</th><th>Volume</th><th>Event</th></tr></thead>
            <tbody>{d.Events.map((e) => <tr key={e.Cluster + e.Node + e.Message + e.Volume}><td>{e.At ? fmtDateTime(e.At) : "–"}</td><td>{e.Cluster}</td><td className="mono">{e.Volume || "–"}</td><td>{e.Signal ? <span className="tag crit">{e.Message}</span> : <span className="mono">{e.Message}</span>}</td></tr>)}</tbody>
          </table>
        ) : <p className="empty">No ARP event in 7 days.</p>}
      </section>
      <section className="pn rp-sec" aria-label="Coverage gaps">
        <div className="ph"><h2>Coverage gaps<span className="count">{num(d.Gaps.length)}</span></h2><span className="note">What has no signal</span></div>
        {d.Gaps.length ? <ul className="rw-gaps">{d.Gaps.map((g) => <li key={g.What}><b>{g.What}{g.Count ? ` (${num(g.Count)})` : ""}</b>: {g.Detail}</li>)}</ul> : <p className="empty">Every array and SAN volume has a signal.</p>}
      </section>
    </>
  );
}
