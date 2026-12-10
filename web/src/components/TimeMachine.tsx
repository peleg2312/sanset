import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { api, diffRows, fieldLabel, fmtDateTime, fromLocalInput, refLink, timeMachinePath, toLocalInput, type Latency, type TimeMachine, type TMKind, type TMSection } from "../api";
import { Failed } from "./Status";
import { ChangeList } from "./ChangeList";
import { LatencyChart, type ChartLine } from "./LatencyChart";
import "./timemachine.css";

/** ?at= on a VM, host or LUN page: the page shows the object as it was then. */
export function useAsOf(): string {
  const [sp] = useSearchParams();
  return sp.get("at") ?? "";
}

/** "View as of…": pick a past time; the page switches to past mode (?at=). */
export function AsOfButton({ label = "View as of…" }: { label?: string }) {
  const [sp, setSp] = useSearchParams();
  const [open, setOpen] = useState(false);
  const [v, setV] = useState(() => toLocalInput(new Date(Date.now() - 3600_000)));
  const go = () => {
    const at = fromLocalInput(v);
    if (!at) return;
    const n = new URLSearchParams(sp);
    n.set("at", at);
    setSp(n);
    setOpen(false);
  };
  if (!open) {
    return <button className="btn xs" type="button" title="See this object as it was at a past time (post-mortems)" onClick={() => setOpen(true)}>{label}</button>;
  }
  return (
    <form className="tm-pick" onSubmit={(e) => { e.preventDefault(); go(); }}>
      <label>As of <input type="datetime-local" value={v} max={toLocalInput(new Date())} onChange={(e) => setV(e.target.value)} aria-label="Past time" /></label>
      <button className="btn xs primary" type="submit">Show</button>
      <button className="btn xs" type="button" onClick={() => setOpen(false)}>Cancel</button>
    </form>
  );
}

const tmQ = (kind: TMKind, key: string, at: string) =>
  queryOptions({ queryKey: ["timemachine", kind, key, at], queryFn: ({ signal }) => api<TimeMachine>(timeMachinePath(kind, key, at), signal), retry: false, staleTime: 300_000 });

const latLines: ChartLine[] = [
  ["write", "Write", "#cf3f1c", 1.5, undefined],
  ["read", "Read", "#4b3a9c", 1.5, undefined],
];
const iopsLines: ChartLine[] = [
  ["write_iops", "Write", "#cf3f1c", 1.5, undefined],
  ["read_iops", "Read", "#4b3a9c", 1.5, undefined],
];

/** How long ago, in words: "3 h 20 min ago", "2 days ago". */
function agoWords(iso: string): string {
  const s = Math.max(0, (Date.now() - Date.parse(iso)) / 1000);
  if (s < 5400) return `${Math.round(s / 60)} min ago`;
  if (s < 172800) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}

/** The unsure window as "between Dec 8 02:30 and 04:30". */
function unsureText(u: string): string {
  const [a, b] = u.split(" – ");
  return `changed between ${fmtDateTime(a)} and ${fmtDateTime(b)}; at this time it may already have been the newer value`;
}

/**
 * The past mode of the VM, host and LUN pages: a banner with the time and "Back to now", what differs from now,
 * the storage path then, latency around then, incidents and maintenance then, and the changes before.
 */
export function TimeMachinePage({ kind, objKey, name }: { kind: TMKind; objKey: string; name: string }) {
  const at = useAsOf();
  const [sp, setSp] = useSearchParams();
  const q = useQuery(tmQ(kind, objKey, at));
  const back = () => { const n = new URLSearchParams(sp); n.delete("at"); setSp(n); };
  const shown = q.data?.At ?? at;
  const banner = (
    <div className="tm-banner" role="status">
      <div>
        <b>Past view: {name} as it was at {fmtDateTime(shown)}</b> <span className="tm-ago">({agoWords(shown)})</span>
        <p>Nothing on this page is live. Values come from the change history SANset keeps; fields it does not keep are said so.</p>
      </div>
      <div className="tm-acts">
        <AsOfButton label="Other time…" />
        <button className="btn xs primary" type="button" onClick={back}>Back to now</button>
      </div>
    </div>
  );
  if (q.isError) return <>{banner}<Failed error={q.error} /></>;
  if (!q.data) return <>{banner}<section className="pn"><div className="pb note">Rebuilding the path as it was…</div></section></>;
  const t = q.data;
  const diff = diffRows(t);
  const main = t.Sections?.[0];
  const lat = t.Latency;
  const latQ = queryOptions({ queryKey: ["latency", "tm", kind, objKey, t.At], queryFn: async (): Promise<Latency> => ({ Range: "4h", Step: "5m", Series: lat?.Series ?? {} }) });
  const mark = [{ ID: 0, At: t.At, Since: t.At, Kind: "tm", Action: "", Object: "", Detail: "", Refs: null }];
  const related = `${kind}:${objKey}`;
  return (
    <div className="tm-page">
      {banner}
      {!t.Kept && <div className="callout crit slim tm-warn"><p>This snapshot keeps no per-object history yet: the path below is today's. Changes before then are listed further down.</p></div>}
      {t.Kept && t.BeforeHistory && (
        <div className="callout crit slim tm-warn"><p>This time is before the oldest kept history ({fmtDateTime(t.HistoryFrom)}). The path below is as it was at {fmtDateTime(t.HistoryFrom)}; anything that changed before that is not known.</p></div>
      )}
      {main && !main.ThenExists && <div className="callout crit slim tm-warn"><p>{main.Title} did not exist in SANset's inventory at this time.</p></div>}

      <section className="pn" aria-labelledby="tm-diff">
        <div className="ph"><h2 id="tm-diff">Then vs now</h2><span className="note">{diff.length ? `${diff.length} differ` : "same as now"}</span></div>
        {diff.length === 0 ? <p className="pb note" style={{ margin: 0 }}>Nothing on its storage path differs from now.</p> : (
          <table className="st-tbl fixed tm-tbl">
            <thead><tr><th style={{ width: "22%" }}>Object</th><th style={{ width: "22%" }}>What</th><th>Then</th><th>Now</th></tr></thead>
            <tbody>
              {diff.map((r, i) => (
                <tr key={i}><td>{r.object}</td><td>{r.field}{r.unsure && <span className="tm-unsure" title={unsureText(r.unsure)}> ≈</span>}</td><td className="tm-then">{r.then}</td><td>{r.now}</td></tr>
              ))}
            </tbody>
          </table>
        )}
        {diff.some((r) => r.unsure) && <p className="pb note" style={{ margin: 0 }}>≈ changed in the window around this time: SANset saw it between two inventory builds and cannot say on which side of this time.</p>}
      </section>

      <section className="pn" aria-labelledby="tm-path">
        <div className="ph"><h2 id="tm-path">Storage path then</h2><span className="note">{(t.Sections ?? []).length} objects</span></div>
        {(t.Sections ?? []).map((s) => <PathSection key={s.Kind + s.Key} s={s} />)}
      </section>

      <section className="pn" aria-labelledby="tm-lat">
        <div className="ph"><h2 id="tm-lat">{lat?.Label ?? "Latency"} around then</h2><span className="note">{lat?.Start ? `${fmtDateTime(lat.Start)} to ${fmtDateTime(lat.End ?? "")}; dashed line: the chosen time` : ""}</span></div>
        <div className="pb">
          {lat?.Error && <p className="note">{lat.Error}</p>}
          {lat?.Note ? <p className="note">{lat.Note}</p> : <LatencyChart vc="" name="" range="4h" query={latQ} lines={latLines} marks={mark} empty="No samples around this time" />}
          {lat?.Series?.write_iops?.length ? <LatencyChart vc="" name="" range="4h" query={latQ} lines={iopsLines} unit="IO/s" marks={mark} /> : null}
        </div>
      </section>

      <section className="pn" aria-labelledby="tm-hurt">
        <div className="ph"><h2 id="tm-hurt">Who was hurting it</h2><span className="note">the 3 h before this time</span></div>
        <div className="pb">
          {t.Diagnosis ? (
            <>
              <p style={{ margin: 0 }}><b>{t.Diagnosis.Title.replace(/in the last/, "in the")}.</b> {t.Diagnosis.Detail}</p>
              {(t.Diagnosis.Suspects ?? []).length > 0 && (
                <ul className="tm-list">
                  {(t.Diagnosis.Suspects ?? []).slice(0, 6).map((s) => <li key={s.Kind + s.Name}>{s.Link ? <Link to={s.Link}>{s.Name}</Link> : s.Name} <span className="note">shares {s.Shared}; IOPS {Math.round(s.Before)} → {Math.round(s.After)}</span></li>)}
                </ul>
              )}
            </>
          ) : <p className="note" style={{ margin: 0 }}>{t.DiagnosisNote ?? "Not read."}</p>}
        </div>
      </section>

      <section className="pn" aria-labelledby="tm-inc">
        <div className="ph"><h2 id="tm-inc">Open at that time</h2></div>
        <div className="pb">
          {t.Incidents.length === 0 ? <p className="note" style={{ margin: 0 }}>No incident on its path was open{t.IncidentsElsewhere ? ` (${t.IncidentsElsewhere} elsewhere)` : ""}.</p> : (
            <ul className="tm-list">
              {t.Incidents.map((i) => <li key={i.ID}><Link to={`/incidents/${encodeURIComponent(i.ID)}`}>{i.Title}</Link> <span className="note">{fmtDateTime(i.Start)}{i.End ? ` to ${fmtDateTime(i.End)}` : ", still open"}</span></li>)}
            </ul>
          )}
          {t.Maintenance.length > 0 ? (
            <ul className="tm-list">
              {t.Maintenance.map((w) => <li key={w.id}>Maintenance window on <b>{w.object}</b> <span className="note">{fmtDateTime(w.from)} to {fmtDateTime(w.to)}{w.reason ? `: ${w.reason}` : ""}</span></li>)}
            </ul>
          ) : <p className="note" style={{ margin: "6px 0 0" }}>No maintenance window covered it.</p>}
        </div>
      </section>

      <section className="pn" aria-labelledby="tm-chg">
        <div className="ph"><h2 id="tm-chg">Changes in the 24 h before</h2>
          <span className="note">{t.ChangesBeforeTotal > t.ChangesBefore.length ? `newest ${t.ChangesBefore.length} of ${t.ChangesBeforeTotal}; ` : ""}{t.ChangesAfter} since then · <Link to={`/history?related=${encodeURIComponent(related)}`}>all changes on its path</Link></span></div>
        {t.ChangesBefore.length ? <ChangeList rows={t.ChangesBefore} compact /> : <p className="pb note" style={{ margin: 0 }}>Nothing changed on its path in the 24 h before.</p>}
      </section>

      {((t.Gaps ?? []).length > 0 || (t.NotKept ?? []).length > 0) && (
        <section className="pn" aria-labelledby="tm-limits">
          <div className="ph"><h2 id="tm-limits">What this view cannot show</h2></div>
          <ul className="pb tm-list" style={{ margin: 0 }}>
            {(t.NotKept ?? []).map((n) => <li key={n}>{n}</li>)}
            {(t.Gaps ?? []).map((g, i) => <li key={i}>{fmtDateTime(g.Since)} to {fmtDateTime(g.Until)}: {g.What}; values may have changed then without showing here.</li>)}
          </ul>
        </section>
      )}
    </div>
  );
}

/** One object of the path then: its fields, changed ones marked, with today's value beside. */
function PathSection({ s }: { s: TMSection }) {
  const link = s.Kind === "lun" ? refLink("lun", s.Key) : refLink(s.Kind, s.Key);
  const fields = (s.Fields ?? []).filter((f) => f.Field !== "exists");
  return (
    <div className="tm-sec">
      <h3><Link to={link}>{s.Title}</Link>{!s.ThenExists && <span className="note"> · did not exist then</span>}{!s.NowExists && <span className="note"> · gone now</span>}</h3>
      {fields.length > 0 && (
        <table className="st-tbl fixed tm-tbl">
          <thead><tr><th style={{ width: "30%" }}>Field</th><th>Then</th><th>Now</th></tr></thead>
          <tbody>
            {fields.map((f) => (
              <tr key={f.Field} className={f.Changed ? "tm-chg" : ""}>
                <td>{fieldLabel(f.Field)}{f.Unsure && <span className="tm-unsure" title={unsureText(f.Unsure)}> ≈</span>}</td>
                <td className="tm-then">{f.Then || "none"}</td>
                <td className={f.Changed ? "" : "note"}>{f.Changed ? f.Now || "none" : "same"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
