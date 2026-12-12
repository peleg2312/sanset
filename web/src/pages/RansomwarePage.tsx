// Ransomware signals from block storage (internal/api/ransomware.go,
// docs/ransomware.md): PowerMax storage groups whose data stopped reducing
// (encrypted data does not reduce), ONTAP ARP state of SAN volumes, ARP
// events, and what has no signal at all.
import { ErrText } from "../components/ErrText";
import { ransomUnread, storeState } from "../coldstart";
import { useFreshness } from "../components/Stale";
import "./storage.css";
import "./fabric.css";
import "./security.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, lists, bytes, fmtDateTime, num } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { ArrayLink } from "../components/ArrayLink";
import { useUrlState } from "../components/urlState";
import { has, usePresent } from "../components/present";
import { objectHref, unitHref } from "../links";

type SG = { Array: string; SG: string; Source: string; Unreducible: number; Share: number; BaseShare: number; DRR: number; BaseDRR: number; Days: number; Status: "signal" | "watch" | "learning" | "normal"; Why: string };
type Vol = { Cluster: string; SVM: string; Volume: string; State: "protected" | "learning" | "paused" | "off" | "unknown"; Raw: string };
type Ev = { Cluster: string; Node: string; Message: string; Volume: string; Severity: string; At: string; Signal: boolean };
type Gap = { What: string; Detail: string; Count: number; Link?: string; Arrays?: string[] };
export type Resp = {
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
  const q = useQuery({ queryKey: ["ransomware"], queryFn: ({ signal }) => api<Resp>("/api/ransomware", signal).then((d) => lists(d, "Errors")), refetchInterval: 5 * 60_000 });
  const [{ arp, learn }, setUrl] = useUrlState({ arp: "", learn: "" });
  // Only the kinds the site has: no "0 ONTAP ARP off" or empty ONTAP tables without NetApp (present.tsx).
  const pr = usePresent();
  const pm = has(pr, ["PowerMax"]), na = has(pr, ["NetApp"]);
  const [nGroups, setNGroups] = useState(STEP);
  // Volumes shown, per ARP filter: a new filter starts again at STEP.
  const [nv, setNv] = useState({ arp, n: STEP });
  const nVols = nv.arp === arp ? nv.n : STEP;
  const fr = useFreshness();
  if (q.isPending) return <Loading what="ransomware signals" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const c = d.ONTAPCounts;
  // ARP filter in the URL: "" = not protected (off, unknown, paused, learning), or one state, or all.
  const vols = d.ONTAP.filter((v) => (arp === "all" ? true : arp === "off" ? v.State === "off" || v.State === "unknown" : arp === "learning" ? v.State === "learning" : v.State !== "protected"));
  const offN = (c.off ?? 0) + (c.unknown ?? 0);
  const events = [...d.Events].sort((a, b) => Number(b.Signal) - Number(a.Signal) || (b.At ?? "").localeCompare(a.At ?? ""));
  const evSignals = d.Events.filter((e) => e.Signal).length;
  const t = d.Thresholds;
  // Nothing read (no topology yet, or no group with numbers): not "no signal" and "every group normal".
  const unread = ransomUnread(d, storeState(fr.data, fr.isError));
  const none = !(d.Signals + d.Watch + d.Learning + d.Normal) && !d.ONTAP.length;
  // Groups still learning cannot signal yet: when there are several, fold them into one line under the real rows.
  const learning = d.Groups.filter((g) => g.Status === "learning");
  const foldLearn = learning.length >= 3 && learn !== "1";
  const groups = foldLearn ? d.Groups.filter((g) => g.Status !== "learning") : d.Groups;
  return (
    <>
      <div className="st-head">
        <div><h1>Ransomware signals<small>{d.Signals ? `${num(d.Signals)} signal${d.Signals === 1 ? "" : "s"}` : none ? (unread ? unread.head : "nothing read") : d.Learning && !d.Normal && !d.Watch ? `still learning, ${num(d.Learning)} groups` : "no signal"}</small></h1><Purpose everySite /></div>
        <details className="fz-how rp-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li><b>PowerMax</b>: encrypted data does not reduce. SANset learns each storage group's normal share of unreducible data over {t.learn_days} days (median, last day left out). <b>Signal</b>: up {Math.round(100 * t.rise_signal)} points or more and 1.5× its normal, with {bytes(t.min_growth_bytes)}+ more unreducible data. <b>Watch</b>: up {Math.round(100 * t.rise_watch)} points. Where Unisphere gives only the reduction ratio: a drop to {Math.round(100 * t.drr_signal)}% of normal.</li>
            <li><b>ONTAP</b>: the Autonomous Ransomware Protection state of each SAN volume (Harvest), and ARP events. ARP/AI covers SAN volumes from ONTAP 9.17.1.</li>
            <li>A signal is a reason to look, not proof: a backup landing on a new group or a database turning on encryption looks the same.</li>
          </ul>
        </details>
      </div>
      {unread && <p className="note warn" role="status">Ransomware signals {unread.head}. {unread.why}</p>}
      {d.Errors.length ? <p className="note warn">Some data is missing: <ErrText list={d.Errors} /></p> : null}
      <div className="st-kpis adv-kpis">
        {pm && <><a className={`kpi${d.Signals ? " crit" : ""}`} href="#groups"><b>{num(d.Signals)}</b><div><span>Signals</span><small>storage groups</small></div></a>
        <a className={`kpi${d.Watch ? " warn" : ""}`} href="#groups"><b>{num(d.Watch)}</b><div><span>Watch</span><small>rising, not yet a signal</small></div></a>
        <a className="kpi" href="#groups" onClick={() => { if (learning.length >= 3) setUrl({ learn: "1" }); }}><b>{num(d.Learning)}</b><div><span>Learning</span><small>under {t.learn_days} days of history</small></div></a>
        <div className="kpi" title="Groups that reduce as they normally do. They are not listed."><b>{num(d.Normal)}</b><div><span>Normal</span><small>storage groups, not listed</small></div></div></>}
        {na && <a className={`kpi${offN ? " warn" : ""}`} href="#ontap" onClick={() => setUrl({ arp: offN ? "off" : "" })}><b>{num(offN)}</b><div><span title="ONTAP SAN volumes with Autonomous Ransomware Protection off">ONTAP ARP off</span><small>{num(c.protected ?? 0)} protected, {num(c.learning ?? 0)} learning</small></div></a>}
      </div>
      {pm && <section className="pn rp-sec" aria-label="PowerMax storage groups" id="groups">
        <div className="ph"><h2>PowerMax storage groups<span className="count">{num(d.Groups.length)}</span></h2><span className="note">Signals first; normal groups are not listed</span>{learning.length >= 3 && learn === "1" && <button type="button" className="more" onClick={() => setUrl({ learn: "" })}>Fold the {num(learning.length)} learning</button>}</div>
        {d.Groups.length ? (
          <table className="fixed adv-tbl rw-groups">
            <thead><tr><th>State</th><th>Array</th><th>Storage group</th><th className="r" title="Data that does not compress or dedupe. Encrypted data does not.">Unreducible</th><th className="r" title="Share of the group's data that does not reduce, now">Share now</th><th className="r" title={`The group's usual share, learned over ${t.learn_days} days`}>Normal</th><th className="r" title="Data reduction ratio now, and normally (below)">Reduction</th><th>Why</th></tr></thead>
            <tbody>
              {groups.slice(0, nGroups).map((g) => (
                <tr key={g.Array + g.SG}>
                  <td><span className={`tag ${stTag[g.Status]}`}>{g.Status}</span></td>
                  <td className="mono"><ArrayLink name={g.Array} /></td>
                  <td><Link to={objectHref("sg", { array: g.Array, sg: g.SG })}>{g.SG}</Link></td>
                  <td className="r">{bytes(g.Unreducible)}</td>
                  <td className={`r${g.Status === "signal" ? " crit" : ""}`}>{pct(g.Share)}</td>
                  <td className="r">{pct(g.BaseShare)}</td>
                  <td className="r" title="data reduction ratio now, normally">{drr(g.DRR)}<small className="rp-sub">{drr(g.BaseDRR)}</small></td>
                  <td className="note">{g.Why}</td>
                </tr>
              ))}
              {foldLearn && (
                <tr className="rw-learn"><td><span className="tag info">learning</span></td><td colSpan={7}>
                  <b>{num(learning.length)} storage groups</b> have under {t.learn_days} days of history, so they cannot signal yet
                  <span className="muted">: {learning.slice(0, 4).map((g) => g.SG).join(", ")}{learning.length > 4 ? ` and ${num(learning.length - 4)} more` : ""}. </span>
                  <button type="button" className="more" onClick={() => setUrl({ learn: "1" })}>Show them</button>
                </td></tr>)}
            </tbody>
          </table>
        ) : <p className="empty">{d.Learning + d.Normal ? "Every storage group reduces as it normally does." : unread ? `Not checked: ${unread.head}.` : "No storage group read yet."}</p>}
        {groups.length > nGroups && <p className="note rp-foot">First {num(nGroups)} of {num(groups.length)}. <button type="button" className="more" onClick={() => setNGroups(nGroups + STEP * 5)}>Show {num(Math.min(STEP * 5, groups.length - nGroups))} more</button></p>}
      </section>}
      <section className="pn rp-sec" aria-label="Coverage gaps">
        <div className="ph"><h2>Coverage gaps<span className="count">{unread ? "–" : num(d.Gaps.length)}</span></h2><span className="note">Systems this page cannot watch</span></div>
        {unread ? <p className="empty">Not checked: {unread.head === "not readable" ? "the numbers are not readable" : "the numbers are not in yet"}, so a gap cannot be told from a late pull.</p> : d.Gaps.length ? <ul className="rw-gaps">{d.Gaps.map((g) => (
          <li key={g.What}>
            <b>{g.Link
              // The list is on this page (#ontap): follow the link, then bring the list into view.
              ? <Link to={g.Link} onClick={() => requestAnimationFrame(() => document.getElementById(g.Link!.split("#")[1] ?? "")?.scrollIntoView())}>{g.What}{g.Count ? ` (${num(g.Count)})` : ""}</Link>
              : <>{g.What}{g.Count ? ` (${num(g.Count)})` : ""}</>}</b>:{" "}
            {g.Arrays?.length ? <>{g.Arrays.slice(0, 6).map((a, i) => <span key={a}>{i > 0 && ", "}<ArrayLink name={a} /></span>)}{g.Arrays.length > 6 && <span className="muted"> and {num(g.Arrays.length - 6)} more</span>}. </> : null}
            {g.Detail}
          </li>
        ))}</ul> : <p className="empty">{none ? "Nothing read yet." : d.Learning && !d.Normal ? "Every array and SAN volume is watched; the groups above are still learning." : "Every array and SAN volume has a signal."}</p>}
      </section>
      {na && <>
      <section className="pn rp-sec" aria-label="ONTAP SAN volumes" id="ontap">
        <div className="ph">
          <h2>ONTAP SAN volumes<span className="count">{num(vols.length)}</span></h2>
          <span className="note"><abbr className="rw-abbr" title="Autonomous Ransomware Protection: ONTAP's own detector">ARP</abbr> state per volume</span>
          <div className="seg sm" role="group" aria-label="Which volumes">
            <button type="button" aria-pressed={arp === ""} onClick={() => setUrl({ arp: "" })}>Not protected ({num(d.ONTAP.length - (c.protected ?? 0))})</button>
            <button type="button" aria-pressed={arp === "off"} onClick={() => setUrl({ arp: "off" })}>Off ({num(offN)})</button>
            <button type="button" aria-pressed={arp === "learning"} onClick={() => setUrl({ arp: "learning" })}>Learning ({num(c.learning ?? 0)})</button>
            <button type="button" aria-pressed={arp === "all"} onClick={() => setUrl({ arp: "all" })}>All ({num(d.ONTAP.length)})</button>
          </div>
        </div>
        {vols.length ? (
          <div className="rw-scroll"><table className="fixed adv-tbl rw-vols">
            <thead><tr><th>ARP</th><th>Cluster</th><th>SVM</th><th>Volume</th><th>As ONTAP says</th></tr></thead>
            <tbody>{vols.slice(0, nVols).map((v) => <tr key={v.Cluster + v.SVM + v.Volume}><td><span className={`tag ${stTag[v.State]}`}>{v.State}</span></td><td><ArrayLink name={v.Cluster} platform="ontap" /></td><td>{v.SVM}</td><td className="mono"><Link to={objectHref("volume", { cluster: v.Cluster, svm: v.SVM, volume: v.Volume })} title="The volume's page">{v.Volume}</Link></td><td className="mono">{v.Raw || "–"}</td></tr>)}</tbody>
          </table></div>
        ) : <p className="empty">{!d.ONTAP.length ? "No ONTAP SAN volumes in Harvest." : arp === "all" ? "No volumes." : arp ? `No volume with ARP ${arp}.` : "Every SAN volume has ARP on."}</p>}
        {vols.length > nVols && <p className="note rp-foot">First {num(nVols)} of {num(vols.length)}. <button type="button" className="more" onClick={() => setNv({ arp, n: nVols + STEP * 5 })}>Show {num(Math.min(STEP * 5, vols.length - nVols))} more</button></p>}
      </section>
      <section className="pn rp-sec" aria-label="ARP events">
        <div className="ph"><h2>ARP events<span className="count">{num(d.Events.length)}</span>{evSignals ? <small className="crit">{num(evSignals)} possible attack{evSignals === 1 ? "" : "s"}</small> : null}</h2><span className="note">Last 7 days from ONTAP (via Harvest). Attack warnings first.</span></div>
        {d.Events.length ? (
          <div className="rw-scroll rw-scroll-sm"><table className="fixed adv-tbl rw-events">
            <thead><tr><th>When</th><th>Cluster</th><th>Volume</th><th>Event</th></tr></thead>
            <tbody>{events.map((e) => <tr key={e.Cluster + e.Node + e.Message + e.Volume}><td>{e.At ? fmtDateTime(e.At) : "–"}</td><td><ArrayLink name={e.Cluster} platform="ontap" /></td><td className="mono">{e.Volume ? <Link to={unitHref("ontap", e.Cluster, e.Volume)}>{e.Volume}</Link> : "–"}</td><td>{e.Signal ? <span className="tag crit">{e.Message}</span> : <span className="mono" title="arw.* = ONTAP's ransomware protection (ARP) events. Not an attack warning.">{e.Message}</span>}</td></tr>)}</tbody>
          </table></div>
        ) : <p className="empty">No ARP event in 7 days.</p>}
      </section>
      </>}
    </>
  );
}
