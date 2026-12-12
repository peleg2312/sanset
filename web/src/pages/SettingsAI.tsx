import { Fragment, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, ApiError, fmtDateTime, num, type AIActivity } from "../api";
import { GuardNote, Marked } from "../components/Guard";
import { LoadingRows } from "../components/Status";
import { aiDutyQuery } from "../components/AIDuty";

/** Mirrors internal/api/aiaudit.go AIFeatures. */
export const AI_FEATURES: { key: string; label: string }[] = [
  { key: "ask", label: "Ask SANset answers" },
  { key: "ask_tables", label: "Ask lists and charts" },
  { key: "change_plan", label: "Check a change: read the plan" },
  { key: "alert_drafts", label: "Alert drafts from a sentence" },
  { key: "incident_titles", label: "Incident titles" },
];
const label = (k: string) => AI_FEATURES.find((f) => f.key === k)?.label ?? k;

/** Settings > AI activity: every model call of this API replica, newest first, with tokens and the guard's result. */
export function AIActivityTab() {
  const [feature, setFeature] = useState("");
  const [open, setOpen] = useState<number | null>(null);
  const q = useQuery({
    queryKey: ["ai-activity", feature],
    queryFn: ({ signal }) => api<AIActivity>(`/api/ai/activity?limit=200${feature ? `&feature=${feature}` : ""}`, signal),
    refetchInterval: (x) => (x.state.error instanceof ApiError && x.state.error.status === 403 ? false : 30_000),
    retry: (n, e) => !(e instanceof ApiError && e.status === 403) && n < 2,
  });
  // Not an admin (or no sign-in yet): asking again does not help.
  if (q.isError && q.error instanceof ApiError && q.error.status === 403)
    return <section className="pn"><p className="note pad">Only SANset admins see AI activity. Sign in as an admin (with no sign-in set up, there is no admin yet).</p></section>;
  if (q.isError) return <section className="pn"><p className="err pad">AI activity is not available: {q.error.message} <button type="button" className="btn xs" onClick={() => void q.refetch()}>Retry</button></p></section>;
  const d = q.data;
  return (
    <section className="pn">
      <div className="ph">
        <h2>AI activity<span className="count">{d ? (d.On ? d.Model : d.Model ? "AI off" : "no model") : "…"}</span></h2>
        <div className="tools">
          <select className="sel sm" value={feature} onChange={(e) => setFeature(e.target.value)} aria-label="Feature">
            <option value="">All features</option>
            {AI_FEATURES.map((f) => <option key={f.key} value={f.key}>{f.label}</option>)}
          </select>
        </div>
      </div>
      {d && Object.keys(d.Totals).length > 0 && (
        <div className="set-ai-tot">
          {Object.entries(d.Totals).map(([k, t]) => (
            <span key={k} className="note"><b>{label(k)}</b> {t.Runs} runs · {num(t.TokensIn)} in / {num(t.TokensOut)} out tokens · {t.AvgMs} ms avg
              {t.Errors > 0 && <> · <span className="warn">{t.Errors} failed</span></>}
              {t.Unsupported > 0 && <> · <span className="warn">{t.Unsupported} not found in the data</span></>}</span>
          ))}
        </div>
      )}
      {!d ? <LoadingRows what="AI activity" rows={3} /> : d.Runs.length === 0 ? <p className="empty">{!d.Model ? <>No model is set, so nothing calls one. Set it in <Link to="/settings?tab=ai">AI gateway</Link>.</>
          : !d.On ? <>AI is off, so nothing calls the model. Turn it on in <Link to="/settings?tab=ai">AI gateway</Link>.</>
          : feature ? <>No {label(feature)} runs on this replica yet. <button type="button" className="linkish" onClick={() => setFeature("")}>All features</button></>
          : "No AI runs on this replica yet."}</p> : (
        <table className="st-tbl fixed st-1l">
          <colgroup><col style={{ width: 120 }} /><col style={{ width: 150 }} /><col style={{ width: 110 }} /><col /><col style={{ width: 70 }} /><col style={{ width: 110 }} /><col style={{ width: 80 }} /><col style={{ width: 70 }} /></colgroup>
          <thead><tr><th>When</th><th>Feature</th><th>User</th><th>Input</th><th className="n">Tools</th><th className="n">Tokens in/out</th><th className="n">Time</th><th>Guard</th></tr></thead>
          <tbody>
            {d.Runs.map((r) => {
              const miss = r.Guard?.Unsupported?.length ?? 0;
              return (
                <Fragment key={r.ID}>
                  <tr onClick={() => setOpen(open === r.ID ? null : r.ID)} style={{ cursor: "pointer" }} aria-expanded={open === r.ID}>
                    <td>{fmtDateTime(r.At)}</td>
                    <td>{label(r.Feature)}</td>
                    <td>{r.User}</td>
                    <td title={r.Input}>{r.Input}</td>
                    <td className="n">{r.Tools.length}</td>
                    <td className="n">{num(r.TokensIn)} / {num(r.TokensOut)}</td>
                    <td className="n">{(r.Ms / 1000).toFixed(1)} s</td>
                    <td>{r.Error ? <span className="tag warn" title={r.Error}>failed</span> : miss ? <span className="tag warn">{miss} not found</span> : r.Guard ? <span className="tag ok">ok</span> : <span className="note">–</span>}</td>
                  </tr>
                  {open === r.ID && (
                    <tr><td colSpan={8} className="set-ai-run">
                      <p className="note">Model <b>{r.Model}</b> · {r.Calls} model calls{r.Tools.length > 0 && <> · tools: <code>{r.Tools.join(", ")}</code></>}{r.Fallback && " · SANset answered itself"}{r.Error && <> · {r.Error}</>}</p>
                      {r.Output && <p className="set-ai-out"><Marked text={r.Output} guard={r.Guard} /></p>}
                      <GuardNote guard={r.Guard} />
                      {r.Replay && <Link className="btn xs" to={r.Replay}>Ask again on today's data</Link>}
                    </td></tr>
                  )}
                </Fragment>
              );
            })}
          </tbody>
        </table>
      )}
      <p className="note pad">Kept in memory on this API replica ({d?.Replica || "this pod"}), last 300 runs. Counters for Grafana: sanset_ai_runs_total, sanset_ai_tokens_total, sanset_ai_unsupported_total.</p>
    </section>
  );
}

type DutyDraft = {
  tokens_per_day?: number; denied_tools?: string[] | null;
  background?: { off: boolean; model: string; tokens_per_day: number; investigate: string; per_hour: number; hours: string } | null;
};
const bgDefault = { off: false, model: "", tokens_per_day: 0, investigate: "crit", per_hour: 3, hours: "" };

/** Settings > AI gateway, "AI on duty": the background AI, daily caps and what the model may look at (docs/ai-duty.md). */
export function AIDutyFields({ draft, ro, set }: { draft: DutyDraft; ro: boolean; set: (x: DutyDraft) => void }) {
  const duty = useQuery(aiDutyQuery);
  const bg = { ...bgDefault, ...(draft.background ?? {}) };
  const setBg = (x: Partial<typeof bg>) => set({ background: { ...bg, ...x } });
  const denied = draft.denied_tools ?? [];
  const d = duty.data;
  const intOr = (v: string, dflt: number) => (v.trim() === "" ? dflt : Math.max(-1, Math.round(Number(v)) || 0));
  return (
    <div className="set-aid">
      <h3>AI on duty</h3>
      {d && (
        <div className="set-aid-use note" role="status">
          <span>Today on this pod: <b>{num(d.TokensToday)}</b> tokens{d.TokensPerDay > 0 && <> of {num(d.TokensPerDay)} <meter min={0} max={d.TokensPerDay} value={d.TokensToday} /></>}</span>
          <span>Background: <b>{num(d.BgToday)}</b>{d.BgPerDay > 0 && <> of {num(d.BgPerDay)}</>}</span>
          <span>{d.BackgroundOn ? `Background runs on ${d.BackgroundModel}` : `Background paused: ${d.Why}`}</span>
        </div>
      )}
      <div className="set-form">
        <Fieldish label="Background AI" hint="investigates new incidents and writes incident titles with nobody asking">
          <div className="seg sm">{[false, true].map((v) => <button key={String(v)} type="button" disabled={ro} aria-pressed={bg.off === v} onClick={() => setBg({ off: v })}>{v ? "off" : "on"}</button>)}</div>
        </Fieldish>
        {!bg.off && <>
          <Fieldish label="Investigate new incidents" hint="the investigation is ready before anyone opens the incident">
            <div className="seg sm">{[["crit", "critical"], ["warn", "warning and up"], ["off", "off"]].map(([k, l]) => <button key={k} type="button" disabled={ro} aria-pressed={(bg.investigate || "crit") === k} onClick={() => setBg({ investigate: k })}>{l}</button>)}</div>
          </Fieldish>
          <Fieldish label="At most an hour" hint="auto investigations (default 3)">
            <input className="inp sm num" type="number" min={0} max={30} disabled={ro} value={bg.per_hour || ""} placeholder="3" onChange={(e) => setBg({ per_hour: intOr(e.target.value, 0) })} />
          </Fieldish>
          <Fieldish label="Background model" hint="e.g. a faster, cheaper model on the same gateway; empty = the main model">
            <input className="inp sm" disabled={ro} value={bg.model} placeholder="(main model)" onChange={(e) => setBg({ model: e.target.value })} />
          </Fieldish>
          <Fieldish label="Background tokens a day" hint="default 400,000; -1 = no cap">
            <input className="inp sm num" type="number" min={-1} disabled={ro} value={bg.tokens_per_day || ""} placeholder="400000" onChange={(e) => setBg({ tokens_per_day: intOr(e.target.value, 0) })} />
          </Fieldish>
          <Fieldish label="Background hours" hint="HH:MM-HH:MM site time, e.g. 07:00-19:00; empty = always">
            <input className="inp sm" disabled={ro} value={bg.hours} placeholder="always" onChange={(e) => setBg({ hours: e.target.value })} />
          </Fieldish>
        </>}
        <Fieldish label="All AI tokens a day" hint="per API pod, every feature; past it SANset answers itself until tomorrow; empty = no cap">
          <input className="inp sm num" type="number" min={0} disabled={ro} value={draft.tokens_per_day || ""} placeholder="no cap" onChange={(e) => set({ tokens_per_day: Math.max(0, intOr(e.target.value, 0)) })} />
        </Fieldish>
      </div>
      <fieldset className="set-ai-feat" disabled={ro}>
        <legend className="note">What the AI may look at (unticked: the model never gets that tool)</legend>
        {(d?.Groups ?? []).map((g) => {
          const on = !denied.includes(g.Key);
          return <label key={g.Key} className="chk" title={g.Tools.join(", ")}><input type="checkbox" checked={on}
            onChange={() => set({ denied_tools: on ? [...denied, g.Key].sort() : denied.filter((x) => x !== g.Key) })} /> {g.Label}</label>;
        })}
      </fieldset>
    </div>
  );
}

function Fieldish({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return <label className="set-f"><span className="set-l">{label}</span>{children}{hint && <small className="note">{hint}</small>}</label>;
}
