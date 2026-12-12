// Workload changes (internal/api/fingerprints.go, docs/fingerprints.md): objects whose
// workload moved away from their own normal, ranked by impact, in plain words; one
// object's fingerprint (features then vs now, the 168-hour week as heat strips, change
// points) and the objects that look alike; the workload types found by clustering.
import "./workload.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, fmtDateTime, num, type FPDetail, type FPList, type FPRow } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { ArrayLink } from "../components/ArrayLink";
import { useUrlState } from "../components/urlState";
import { objectHref } from "../links";

const kinds: [string, string][] = [["", "All"], ["sg", "Storage groups"], ["pflex", "PowerFlex volumes"], ["ontap", "NetApp LUNs"], ["vm", "VMs"], ["dev", "PowerMax devices"]];
const kindName: Record<string, string> = { sg: "Storage group", pflex: "PowerFlex volume", ontap: "NetApp LUN", vm: "VM", dev: "PowerMax device" };
const PAGE = 50;
const days = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

/** Where the object's own page is, when SANset has one. */
function objLink(r: { kind: string; system: string; id: string }): string | null {
  switch (r.kind) {
    case "vm": return `/vms/${enc(r.system)}/${enc(r.id)}`;
    case "sg": return objectHref("sg", { array: r.system, sg: r.id });
    case "pflex": return objectHref("pfvol", { system: r.system, volume: r.id });
    case "ontap": return `/luns?array=${enc(r.system)}&platform=ontap&q=${enc(r.id.split("/").pop() ?? r.id)}`;
    case "dev": return `/luns?array=${enc(r.system)}&q=${enc(r.id)}`;
  }
  return null;
}

export function WorkloadPage() {
  const [{ kind, q, sel, off }, setUrl] = useUrlState({ kind: "", q: "", sel: "", off: "0" });
  const [text, setText] = useState(q);
  const offset = Number(off) || 0;
  const list = useQuery({
    queryKey: ["fingerprints", kind, q, offset],
    queryFn: ({ signal }) => api<FPList>(`/api/fingerprints?limit=${PAGE}&offset=${offset}${kind ? `&kind=${kind}` : ""}${q ? `&q=${enc(q)}` : ""}`, signal),
    refetchInterval: 10 * 60_000,
  });
  if (list.isPending) return <Loading what="workload changes" />;
  if (list.isError) return <Failed error={list.error} onRetry={() => list.refetch()} />;
  const d = list.data;
  const p = d.params;
  const chosen = sel ? sel.split("|") : null;
  // A fresh install: every object is still learning, so "nothing changed" would be a verdict SANset cannot give yet.
  const young = d.objects > 0 && d.objects - d.learning - d.tiny === 0 && d.learning > 0;
  return (
    <>
      <div className="st-head">
        <div><h1>Workload changes<small>{d.changed ? `${num(d.changed)} changed of ${num(d.objects)}` : young ? `still learning, ${num(d.objects)} objects` : `nothing changed of ${num(d.objects)}`}</small></h1><Purpose everySite /></div>
        <details className="fz-how wl-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li>Each object gets a <b>fingerprint</b> of its last 24 hours: IOPS, MB/s, write share, read and write size, randomness and unreducible data where the array reports them, peaks (p95/p50) and the busy hours.</li>
            <li>It is compared with <b>its own normal</b>: the {p.BaselineDays} days before the last {p.RecentDays}, the same weekday and hour, with robust spreads (median and MAD) and a shrunk covariance (Ledoit-Wolf), so features that move together count once.</li>
            <li><b>Changed</b>: the distance is over {p.ZEnter} (it stays changed until it drops under {p.ZExit}), some feature moved by a plain amount (2× IOPS, 12 points of writes, 1.5× size...) and an hourly change detector (CUSUM) fired in the last day.</li>
            <li>Objects under {num(p.MinIOPS)} IOPS and {num(p.MinMBps)} MB/s are not judged; objects with under 2 weeks of history are learning. Ranked by impact: distance × volume × share of its array, pool or cluster.</li>
            <li>Workload types come from clustering every object's normal fingerprint (k-medoids, {d.k} types, silhouette {d.silhouette}).</li>
          </ul>
        </details>
      </div>
      <div className="st-kpis">
        <div className={`kpi${d.changed ? " warn" : ""}`}><b>{num(d.changed)}</b><div><span>Changed</span><small>against their own normal</small></div></div>
        <div className="kpi"><b>{num(d.objects - d.learning - d.tiny)}</b><div><span>Judged</span><small>of {num(d.objects)} objects</small></div></div>
        <div className="kpi"><b>{num(d.learning)}</b><div><span>Learning</span><small>under 2 weeks of history</small></div></div>
        <div className="kpi"><b>{num(d.tiny)}</b><div><span>Too small</span><small>not judged</small></div></div>
      </div>
      <div className="wl-grid">
        <section className="pn" aria-label="Changed objects">
          <div className="ph">
            <h2>Changed, highest impact first<span className="count">{num(d.total)}</span></h2>
            <span className="note">Computed {fmtDateTime(d.at)}</span>
          </div>
          <div className="wl-filters">
            <div className="seg sm" role="group" aria-label="Kind">
              {kinds.map(([k, l]) => <button key={k} type="button" aria-pressed={kind === k} onClick={() => setUrl({ kind: k, off: "0" })}>{l}{k && d.byKind?.[k] ? ` (${num(d.byKind[k])})` : ""}</button>)}
            </div>
            <form onSubmit={(e) => { e.preventDefault(); setUrl({ q: text.trim(), off: "0" }); }}>
              <input className="inp" type="search" aria-label="Find an object" placeholder="Find an object or array" value={text} onChange={(e) => setText(e.target.value)} />
            </form>
          </div>
          {d.rows.length ? (
            <table className="fixed wl-tbl">
              <thead><tr><th>Object</th><th>What changed</th><th className="r" title="Distance from its own normal (z)">Distance</th><th className="r" title="Distance × volume × share of its array, pool or cluster">Impact</th><th>Since</th></tr></thead>
              <tbody>{d.rows.map((r) => <ChangeRow key={r.kind + r.system + r.id} r={r} selected={!!chosen && chosen[0] === r.kind && chosen[1] === r.system && chosen[2] === r.id}
                onPick={() => setUrl({ sel: [r.kind, r.system, r.id].join("|") })} />)}</tbody>
            </table>
          ) : <p className="empty">{d.objects ? (kind || q ? "No changed object matches." : young ? "No normal yet: every object has under 2 weeks of history, so none is judged. Changes show once objects have 2 weeks." : "No workload changed against its normal.") : "Nothing fingerprinted yet: the collector's first run comes within an hour of its start, and an object needs 2 weeks of history."}</p>}
          {d.total > PAGE && <p className="note wl-pager">
            {offset > 0 && <button type="button" className="more" onClick={() => setUrl({ off: String(Math.max(0, offset - PAGE)) })}>Previous</button>}
            {" "}{num(offset + 1)}-{num(Math.min(d.total, offset + PAGE))} of {num(d.total)}{" "}
            {offset + PAGE < d.total && <button type="button" className="more" onClick={() => setUrl({ off: String(offset + PAGE) })}>Next</button>}
          </p>}
        </section>
        <div className="wl-side">
          {chosen ? <Fingerprint kind={chosen[0]} system={chosen[1]} id={chosen.slice(2).join("|")} onClose={() => setUrl({ sel: "" })} onPick={(k, s, i) => setUrl({ sel: [k, s, i].join("|") })} />
            : d.rows.length > 0 && <p className="note wl-hint">Pick a row to see its fingerprint: each feature then and now, its week hour by hour, and the objects that look alike.</p>}
          <section className="pn" aria-label="Workload types">
            <div className="ph"><h2>Workload types<span className="count">{num(d.types.length)}</span></h2><span className="note">What objects normally do</span></div>
            {d.types.length ? <ul className="wl-types">{d.types.map((t) => (
              <li key={t.id}>
                <b>{t.name}</b> <span className="muted">{num(t.count)}</span>
                <div className="note">{t.typical.writePct}% writes · reads {t.typical.readKB} KB · writes {t.typical.writeKB} KB · busy {t.typical.busy} · peaks ×{t.typical.burst}</div>
              </li>))}</ul> : <p className="empty">Not enough objects with a normal yet.</p>}
          </section>
        </div>
      </div>
    </>
  );
}

function ChangeRow({ r, selected, onPick }: { r: FPRow; selected: boolean; onPick: () => void }) {
  const link = objLink(r);
  return (
    <tr className={`wl-row${selected ? " sel" : ""}`} onClick={onPick}>
      <td>
        <button type="button" className="wl-name" onClick={(e) => { e.stopPropagation(); onPick(); }} title="Show the fingerprint">{r.id}</button>
        <div className="note">{kindName[r.kind] ?? r.kind} · {r.kind === "vm" ? r.system : <ArrayLink name={r.system} platform={r.kind === "ontap" ? "ontap" : r.kind === "pflex" ? "powerflex" : undefined} />}
          {link && <> · <Link to={link} onClick={(e) => e.stopPropagation()}>open</Link></>}</div>
      </td>
      <td className="wl-what">
        {(r.explain ?? []).slice(0, 3).map((x) => <div key={x}>{x}</div>)}
        {r.share >= 0.05 && <div className="muted">{Math.round(100 * r.share)}% of {r.group}'s I/O</div>}
      </td>
      <td className="r">{r.z.toFixed(1)}</td>
      <td className="r">{num(Math.round(r.impact))}</td>
      <td>{r.since ? fmtDateTime(r.since) : "–"}</td>
    </tr>
  );
}

function fmtVal(v: number, unit: string): string {
  switch (unit) {
    case "%": return `${v}%`;
    case "KB": return v >= 1024 ? `${Math.round(v / 1024)} MB` : `${v} KB`;
    case "x": return `×${v}`;
    case "IOPS": return num(v);
    case "MB/s": return `${v} MB/s`;
  }
  return String(v);
}

function Fingerprint({ kind, system, id, onClose, onPick }: { kind: string; system: string; id: string; onClose: () => void; onPick: (k: string, s: string, i: string) => void }) {
  const q = useQuery({
    queryKey: ["fingerprint", kind, system, id],
    queryFn: ({ signal }) => api<FPDetail>(`/api/fingerprints/${kind}/${enc(system)}/${id.split("/").map(enc).join("/")}`, signal),
  });
  return (
    <section className="pn wl-fp" aria-label="Fingerprint">
      <div className="ph"><h2>{id}<small className="muted"> {kindName[kind] ?? kind} on {system}</small></h2><button type="button" className="more" onClick={onClose}>Close</button></div>
      {q.isPending ? <Loading what="fingerprint" /> : q.isError ? <Failed error={q.error} onRetry={() => q.refetch()} /> : <FPBody d={q.data} onPick={onPick} />}
    </section>
  );
}

function FPBody({ d, onPick }: { d: FPDetail; onPick: (k: string, s: string, i: string) => void }) {
  const rows = d.featureRows ?? [];
  return (
    <>
      <p className="wl-status">
        <span className={`tag ${d.status === "changed" ? "warn" : d.status === "ok" ? "ok" : "info"}`}>{d.status === "no_data" ? "no data" : d.status}</span>{" "}
        distance {d.z.toFixed(1)} over {d.features} features{d.since ? `, since ${fmtDateTime(d.since)}` : ""}
        {d.typeBase && <><br /><span className="muted">Type: {d.typeNow && d.typeNow !== d.typeBase ? <>now acts like <b>{d.typeNow}</b> (was {d.typeBase})</> : d.typeBase}</span></>}
      </p>
      {d.explain?.length ? <ul className="wl-explain">{d.explain.map((x) => <li key={x}>{x}</li>)}</ul> : null}
      <h3>Then and now</h3>
      <table className="fixed wl-feat">
        <thead><tr><th>Feature</th><th className="r">Normal</th><th className="r">Last 24 h</th><th title="Part of the distance">Part</th></tr></thead>
        <tbody>{rows.map((f) => (
          <tr key={f.feature}>
            <td>{f.label}</td>
            <td className="r">{f.unit === "shape" ? d.busyBase || "–" : fmtVal(f.base, f.unit)}</td>
            <td className={`r${Math.abs(f.z) >= 3 ? " warn" : ""}`}>{f.unit === "shape" ? d.busyNow || "–" : fmtVal(f.now, f.unit)}</td>
            <td><span className="wl-bar" title={`${Math.round(100 * f.share)}% of the distance, ${f.z.toFixed(1)} spreads`}><i style={{ width: `${Math.round(100 * Math.min(1, f.share))}%` }} /></span></td>
          </tr>))}</tbody>
      </table>
      <h3>The week, hour by hour</h3>
      <HeatStrip label="Normal" v={d.baseProfile} />
      <HeatStrip label="Last 7 days" v={d.profile} />
      <div className="wl-days" aria-hidden="true">{days.map((x) => <span key={x}>{x}</span>)}</div>
      {d.changePoints.length ? <>
        <h3>Change points</h3>
        <ul className="wl-cps">{d.changePoints.map((c, i) => <li key={i}>{c.text || `${c.feature} ${c.up ? "up" : "down"} since ${fmtDateTime(c.start)}`}{!c.end && <span className="tag warn">on</span>}</li>)}</ul>
      </> : null}
      <h3>Looks alike</h3>
      {d.looksLike.length ? <ul className="wl-alike">{d.looksLike.map((n) => (
        <li key={n.kind + n.system + n.id}><button type="button" className="wl-name" onClick={() => onPick(n.kind, n.system, n.id)}>{n.id}</button> <span className="muted">{kindName[n.kind] ?? n.kind} on {n.system} · {n.dist.toFixed(2)}{n.status === "changed" ? " · changed" : ""}</span></li>
      ))}</ul> : <p className="empty">No object of the same type yet.</p>}
      <p className="note">Objects of the same type with the nearest fingerprints: candidates to keep together or move together.</p>
    </>
  );
}

/** 168 cells, Monday 00:00 first, darker = larger share of the week's I/O. */
function HeatStrip({ label, v }: { label: string; v: number[] }) {
  const max = Math.max(1e-9, ...v);
  return (
    <div className="wl-strip" role="img" aria-label={`${label}: share of the week's I/O per hour`}>
      <span className="wl-strip-l">{label}</span>
      <div className="wl-cells">{v.map((x, i) => <i key={i} title={`${days[Math.floor(i / 24)]} ${String(i % 24).padStart(2, "0")}:00 · ${(100 * x).toFixed(2)}%`} style={{ opacity: 0.08 + 0.92 * (x / max) }} />)}</div>
    </div>
  );
}

export default WorkloadPage;
