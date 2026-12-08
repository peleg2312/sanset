import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ErrLine } from "../components/Status";
import { api, ApiError, enc, fmtDateTime, fmtTime, type FollowReport, type FollowStep, type PlanGap, type PlanList, type PlanRow, type QuietResp } from "../api";
import { ChangeList } from "../components/ChangeList";

// Follow-up verdicts reuse the check's colours: done green, partly amber, not done red, no trace grey.
const tone: Record<FollowStep["Verdict"], string> = { done: "safe", partly: "check", "not done": "stop", "no trace": "unknown", "not checked": "unknown" };
const worstTone: Record<string, string> = { ok: "safe", partly: "check", "not done": "stop", regression: "stop" };
const statusText: Record<PlanRow["Status"], string> = { scheduled: "Scheduled", "in window": "In window", ended: "Ended" };

/** "Dec 9 22:00-02:00". */
export function windowText(from: string, to: string) {
  const a = new Date(from), b = new Date(to);
  return `${fmtDateTime(a)}-${b.getTime() - a.getTime() < 86400e3 ? fmtTime(b) : fmtDateTime(b)}`;
}

/** What the plan is missing between its steps (SANset checks, never the model alone). */
export function Gaps({ gaps }: { gaps: PlanGap[] | null | undefined }) {
  if (!gaps) return null;
  return (
    <div className="plan-gaps">
      <h3>What the plan is missing</h3>
      {gaps.length === 0 ? <p className="note">Nothing missing: waits between fabrics, rollback, PowerFlex rebuilds, other tickets and single paths look fine.</p> : (
        <ul>{gaps.map((g, i) => <li key={i}><b className={`plan-v plan-v-${g.Severity}`}>{g.Severity === "stop" ? "Stop" : "Check"}</b> {g.Text}</li>)}</ul>
      )}
    </div>
  );
}

/** The quietest windows of the next 7 days for what the plan touches. */
export function Quiet({ q }: { q: QuietResp | undefined }) {
  if (!q) return null;
  const w = q.Windows ?? [];
  return (
    <div className="plan-quiet">
      {w.length > 0 ? (
        <p><b>Quietest:</b> {w.map((x, i) => <span key={x.Start}>{i ? ", " : ""}<b>{x.Label}</b> (load {x.LoadPct}% of peak)</span>)}</p>
      ) : <p className="note">No quiet window suggested.</p>}
      <p className="note">{q.Note ? q.Note + " " : ""}{(q.Objects?.length ?? 0) > 0 && `From ${q.Basis} of ${q.Objects!.slice(0, 4).join(", ")}${q.Objects!.length > 4 ? ` and ${q.Objects!.length - 4} more` : ""}.`}</p>
    </div>
  );
}

function Report({ id, onGone }: { id: string; onGone: () => void }) {
  const qc = useQueryClient();
  const r = useQuery({ queryKey: ["plan", id], queryFn: ({ signal }) => api<FollowReport>(`/api/plans/${enc(id)}`, signal), retry: false });
  const del = useMutation({
    mutationFn: async () => {
      const res = await fetch(`/api/plans/${enc(id)}`, { method: "DELETE" });
      if (!res.ok) throw new ApiError(res.status, (await res.json().catch(() => ({}))).Error ?? `HTTP ${res.status}`);
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["plans"] }); onGone(); },
  });
  if (r.isPending) return <span className="skel skel-pn" style={{ height: 200 }} aria-hidden="true" />;
  if (r.isError) return <ErrLine onRetry={() => void r.refetch()}>Could not follow up: {r.error.message}</ErrLine>;
  const d = r.data;
  return (
    <section className="pn plan-out" aria-live="polite">
      <div className="ph">
        <h2>{d.Plan.Ticket} · {windowText(d.Plan.From, d.Plan.To)}</h2>
        <div className="tools">
          <span className="note">Saved by {d.Plan.By} · {(d.Ms / 1000).toFixed(1)} s</span>
          <button type="button" className="btn sm" disabled={del.isPending} onClick={() => { if (confirm(`Delete the saved plan ${d.Plan.Ticket}?`)) del.mutate(); }}>Delete</button>
        </div>
      </div>
      <div className="pb">
        {d.Note && <p className="note">{d.Note}</p>}
        <div className="plan-sum"><p><b className={`plan-v plan-v-${worstTone[d.Worst] ?? "unknown"}`}>{d.Summary}</b></p></div>
        <table className="plan-tbl">
          <thead><tr><th>Step</th><th>Result</th><th>What SANset found</th></tr></thead>
          <tbody>
            {(d.Steps ?? []).map((s) => (
              <tr key={s.N} className={s.Verdict === "not done" ? "plan-stop" : undefined}>
                <td className="plan-step">{s.N}. {s.Text}</td>
                <td><b className={`plan-v plan-v-${tone[s.Verdict]}`}>{s.Verdict === "done" ? "Done" : s.Verdict === "partly" ? "Partly" : s.Verdict === "not done" ? "Not done" : s.Verdict === "no trace" ? "No trace" : "Not checked"}</b></td>
                <td>{s.Detail}{(s.Changes?.length ?? 0) > 0 && <details className="plan-vms"><summary>{s.Changes!.length} matching changes</summary><ChangeList rows={s.Changes!} compact /></details>}</td>
              </tr>
            ))}
          </tbody>
        </table>
        {d.Status !== "scheduled" && <>
        <h3 className="plan-h3">Unplanned changes in the window ({d.UnplannedTotal})</h3>
        {d.Unplanned.length > 0 ? <ChangeList rows={d.Unplanned} /> : <p className="note">None on the same objects, fabrics or arrays.</p>}
        <h3 className="plan-h3">Regressions ({d.Regressions.length})</h3>
        {d.Regressions.length > 0 ? <ul className="plan-reg">{d.Regressions.map((x, i) => <li key={i}><b>{x.What}</b>: {x.Detail}</li>)}</ul>
          : <p className="note">No problem appeared on these objects{d.Latency?.length ? ", and latency is in line with before" : ""}.</p>}
        {(d.Latency?.length ?? 0) > 0 && (
          <table className="plan-luns"><thead><tr><th>Storage group</th><th>Write ms before</th><th>After</th></tr></thead>
            <tbody>{d.Latency!.map((l) => <tr key={l.Object}><td>{l.Object}</td><td>{l.Before.toFixed(2)}</td><td className={l.Off ? "pv-in_use" : undefined}>{l.After.toFixed(2)}</td></tr>)}</tbody></table>
        )}
        </>}
        <Gaps gaps={d.Gaps ?? []} />
        <Quiet q={d.Quiet} />
        <details className="plan-vms"><summary>The plan as saved</summary><pre className="plan-text">{d.Plan.Text}</pre></details>
      </div>
    </section>
  );
}

/** Follow up: saved plans and, after their window, what really happened. */
export function FollowUp({ open, setOpen }: { open: string; setOpen: (id: string) => void }) {
  const l = useQuery({ queryKey: ["plans"], queryFn: ({ signal }) => api<PlanList>("/api/plans", signal) });
  const [shown, setShown] = useState(20);
  if (l.isPending) return <span className="skel skel-pn" style={{ height: 160 }} aria-hidden="true" />;
  if (l.isError) return <ErrLine onRetry={() => void l.refetch()}>Could not read the saved plans: {l.error.message}</ErrLine>;
  const rows = l.data.Plans;
  return (
    <>
      <section className="pn">
        <div className="ph"><h2>Saved plans</h2><div className="tools">{l.data.Where && <span className="note">Saved in {l.data.Where}</span>}</div></div>
        <div className="pb">
          {l.data.Off && <p className="note">{l.data.Off}</p>}
          {rows.length === 0 ? <p className="note">No saved plan yet. Check a plan, then save it with its ticket and window.</p> : (
            <table className="plan-tbl plan-list">
              <thead><tr><th>Ticket</th><th>Window</th><th>Status</th><th>Result</th><th>By</th></tr></thead>
              <tbody>
                {rows.slice(0, shown).map((p) => (
                  <tr key={p.ID} className={open === p.ID ? "sel" : undefined}>
                    <td><button type="button" className="more" onClick={() => setOpen(open === p.ID ? "" : p.ID)}>{p.Ticket}</button></td>
                    <td>{windowText(p.From, p.To)}</td>
                    <td>{statusText[p.Status]}</td>
                    <td>{p.Result ? <span className={`plan-v-${worstTone[p.Worst ?? ""] ?? "unknown"}`}>{p.Result}</span> : <span className="note">{p.Status === "ended" ? "Open to follow up" : "After the window"}</span>}</td>
                    <td>{p.By}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {rows.length > shown && <button type="button" className="more" onClick={() => setShown(shown + 50)}>Show more</button>}
        </div>
      </section>
      {open && <Report key={open} id={open} onGone={() => setOpen("")} />}
    </>
  );
}
