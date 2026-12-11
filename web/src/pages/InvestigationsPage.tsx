import "./storage.css";
import { setTime } from "../zerotime";
import "./incidents.css";
import "./investigations.css";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, lists, fmtDateTime, fmtTime, num, postJSON, qs, serialsShort, type IncidentsResp, type InvEvidence, type InvHypothesis, type InvList, type InvStatus, type Investigation } from "../api";
import { ErrLine, Failed, Loading, LoadingRows } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { Sev } from "../components/Sev";
import { InvestigateButton } from "../components/InvestigateButton";
import { CopyTicket } from "../components/CopyTicket";
import { ArrayLink } from "../components/ArrayLink";
import { blast, Elem, sev } from "./IncidentsPage";

const statusText: Record<InvStatus, string> = { supported: "supported", ruled_out: "ruled out", unknown: "unknown" };
const statusTag: Record<InvStatus, string> = { supported: "crit", ruled_out: "ok", unknown: "info" };
const areaText: Record<string, string> = { array: "Array", fabric: "Fabric", host: "Host", workload: "Workload", change: "Change", other: "Other" };
const running = (s: string) => s === "queued" || s === "running";

function StateTag({ s }: { s: string }) {
  const cls = s === "done" ? "ok" : s === "failed" ? "crit" : "warn";
  return <span className={`tag ${cls}`}>{s}</span>;
}

/** Where an evidence link goes: in-app pages as links, the rest as text. */
function EvLink({ e }: { e: InvEvidence }) {
  if (!e.Link) return <>{e.Title}</>;
  return <Link to={e.Link}>{e.Title}</Link>;
}

const example = "Payroll users say the app is slow since Tuesday, worst at 02:00. VMs payroll-db01, payroll-app02.";

/** No investigation yet: offer the biggest open incidents, one click each, so the first one is easy to start. */
function FirstOne() {
  const q = useQuery({
    queryKey: ["incidents", "inv-first"],
    queryFn: ({ signal }) => api<IncidentsResp>(`/api/incidents${qs({ state: "open", sort: "impact", limit: 25 })}`, signal),
    retry: false,
  });
  // Critical first, then biggest: a stale source with a big blast radius is not where to start at 3 am.
  const rows = [...(q.data?.Incidents ?? [])].sort((a, b) => Number(b.Severity === "crit") - Number(a.Severity === "crit") || b.VMs - a.VMs).slice(0, 5);
  return (
    <>
      <div className="ph"><h2>No investigation yet</h2>{q.data && q.data.Open > 0 && <span className="note">Start with an open incident, critical and biggest first</span>}</div>
      {q.isPending ? <LoadingRows what="open incidents" rows={5} /> : q.isError ? <ErrLine onRetry={() => void q.refetch()}>Could not read the open incidents: {(q.error as Error).message}</ErrLine> : rows.length === 0 ? (
        <div className="empty">Nothing is open right now. Paste a complaint above, or press Investigate on a VM, LUN or incident page.</div>
      ) : (
        <ul className="inv-first">
          {rows.map((r) => (
            <li key={r.ID}>
              <Sev s={sev(r.Severity)} compact />
              <span className="inv-first-t">
                <Link to={`/incidents/${r.ID}`}><b>{serialsShort(r.Title)}</b></Link>
                <span className="sub"><Elem el={r.Element} quiet /> · {blast(r)}</span>
              </span>
              <InvestigateButton req={{ Incident: r.ID }} />
            </li>
          ))}
        </ul>
      )}
      {rows.length > 0 && <div className="st-foot"><span>Or paste a complaint above, or press Investigate on a VM or LUN page.</span>{q.data!.Open > rows.length && <Link to="/incidents?state=open">All {num(q.data!.Open)} open incidents</Link>}</div>}
    </>
  );
}

// Investigations: start one from a ticket, and the saved ones, newest first.
export function InvestigationsPage() {
  const nav = useNavigate();
  const [text, setText] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const q = useQuery({
    queryKey: ["investigations"], queryFn: ({ signal }) => api<InvList>("/api/investigations", signal).then((d) => lists(d, "Rows")),
    refetchInterval: (qq) => (qq.state.data?.Rows.some((r) => running(r.State)) ? 3000 : 60_000),
  });
  if (q.isPending) return <Loading what="investigations" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const start = () => {
    if (!text.trim()) return;
    setBusy(true);
    setErr("");
    postJSON<{ ID: string }>("/api/investigations", { Text: text })
      .then((r) => nav(`/investigations/${r.ID}`))
      .catch((e: Error) => setErr(e.message))
      .finally(() => setBusy(false));
  };
  return (
    <div className="fz inc inv">
      <div className="st-head">
        <div><h1>Investigations<small>{d.Model ? "with the model" : "SANset's rules only"}</small></h1><Purpose /></div>
      </div>
      {!d.Configured && <p className="note warn">Investigations are off (api.investigations.disabled).</p>}
      <section className="pn">
        <div className="ph"><h2>Investigate a complaint</h2><span className="note">Paste the ticket as written: names and times are read from it</span></div>
        <div className="pb">
          <form onSubmit={(e) => { e.preventDefault(); start(); }}>
            <textarea className="plan-in inv-in" rows={3} value={text} onChange={(e) => setText(e.target.value)} placeholder={example} maxLength={4000} />
            <div className="inv-go">
              <button type="submit" className="btn primary" disabled={busy || !text.trim() || !d.Configured}>{busy ? "Starting…" : "Investigate"}</button>
              {err && <ErrLine inline onRetry={busy ? undefined : start}>Could not start: {err}</ErrLine>}
              <span className="note">Also from an incident, a VM or a LUN page, and from Ask ("investigate …").</span>
            </div>
          </form>
        </div>
      </section>
      <section className="pn">
        {d.Rows.length === 0 ? <FirstOne /> : (
          <div className="scroll">
            <table className="fixed cg-tbl inv-tbl">
              <thead><tr><th>State</th><th>Asked</th><th>Leading cause</th><th>Started</th><th className="n">Tested</th></tr></thead>
              <tbody>
                {d.Rows.map((r) => (
                  <tr key={r.ID}>
                    <td><StateTag s={r.State} /></td>
                    <td className="inc-t"><Link to={`/investigations/${r.ID}`}><b>{r.Title}</b></Link><span className="sub">{r.ID}{r.By ? ` · ${r.By}` : ""}</span></td>
                    <td>{r.LeadingCause ?? "…"}{r.Confidence && <span className="note"> · {r.Confidence}</span>}</td>
                    <td className="inc-when">{fmtDateTime(r.Created)}</td>
                    <td className="n">{num(r.Supported)} supported, {num(r.RuledOut)} out{r.Flagged ? <span className="note"> · {num(r.Flagged)} removed</span> : null}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {d.Rows.length > 0 && <div className="st-foot"><span title={d.Where ? `Kept in ${d.Where}` : undefined}>{num(d.Rows.length)} investigation{d.Rows.length === 1 ? "" : "s"}{d.DailyAt ? ` · top open incidents investigated daily at ${d.DailyAt}` : ""}</span></div>}
      </section>
      <details className="how" style={{ margin: "4px 2px" }}>
        <summary>How an investigation works</summary>
        <ul className="fz-expl">
          <li><b>Evidence</b> (SANset's code): the objects named, the time window, their paths, the diagnosis, who is hurting them, what changed, overlapping incidents, odd ones out and ONTAP events.</li>
          <li><b>Hypotheses</b>: array, fabric, host, workload, change. SANset's rules mark each. With a model set up, it tests each one with SANset's read-only tools (at most 12 calls).</li>
          <li><b>Guardrail</b>: a sentence whose numbers or names are in no evidence is removed and listed. Nothing is ever changed: next steps are advice.</li>
        </ul>
      </details>
    </div>
  );
}

function Tree({ hyps, evIds, parent = "" }: { hyps: InvHypothesis[]; evIds: Set<string>; parent?: string }) {
  const kids = hyps.filter((h) => (h.Parent ?? "") === parent);
  if (kids.length === 0) return null;
  return (
    <ul className={parent ? "inv-tree sub" : "inv-tree"}>
      {kids.map((h) => (
        <li key={h.ID}>
          <div className="inv-h">
            <span className={`tag ${statusTag[h.Status]}`}>{statusText[h.Status]}</span>
            <b>{h.Title}</b>
            {!parent && <span className="note"> {areaText[h.Area] ?? h.Area}</span>}
            {(h.Evidence ?? []).map((id) => evIds.has(id) ? <a key={id} className="chip" href={`#ev-${id}`}>{id}</a> : <span key={id} className="chip">{id}</span>)}
          </div>
          {h.Why && <p className="sub">{h.Why}</p>}
          <Tree hyps={hyps} evIds={evIds} parent={h.ID} />
        </li>
      ))}
    </ul>
  );
}

function EvidenceRow({ e }: { e: InvEvidence }) {
  return (
    <tr id={`ev-${e.ID}`}>
      <td className="inv-id">{e.ID}</td>
      <td>
        <EvLink e={e} />
        {e.Tool && <span className="sub"><code>{e.Tool}</code>{e.Ms ? ` · ${e.Ms} ms` : ""}</span>}
      </td>
      <td>
        {e.Error ? <span className="err">No answer: {e.Error}</span> : (e.Lines ?? []).length > 0 ? (
          <ul className="inv-lines">{e.Lines!.map((l, i) => <li key={i}>{l}</li>)}</ul>
        ) : null}
        {e.Text && e.Text !== (e.Lines ?? []).join("") && (
          <details className="inv-raw"><summary>Answer as read</summary><pre>{e.Text}</pre></details>
        )}
      </td>
    </tr>
  );
}

// One investigation: leading cause, hypotheses, evidence, unknowns, next steps.
export function InvestigationPage() {
  const { id = "" } = useParams();
  const q = useQuery({
    queryKey: ["investigation", id], queryFn: ({ signal }) => api<Investigation>(`/api/investigations/${encodeURIComponent(id)}`, signal),
    refetchInterval: (qq) => (!qq.state.data || running(qq.state.data.State) ? 2000 : false),
  });
  if (q.isPending) return <Loading what="the investigation" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const hyps = d.Hypotheses ?? [];
  const ev = d.Evidence ?? [];
  const evIds = new Set(ev.filter((e) => !e.Error).map((e) => e.ID));
  const model = hyps.filter((h) => h.By === "model");
  const rules = hyps.filter((h) => h.By !== "model");
  const w = d.Window;
  return (
    <div className="fz inc inv">
      <div className="st-head">
        <div>
          <h1>{d.Title}<small>{d.ID}</small></h1>
          <p className="purpose">
            <Link to="/investigations">Investigations</Link> · <StateTag s={d.State} />
            {/* Not worked out yet while queued: Go's zero time ("Jan 1 00:00 to Jan 1 00:00"). */}
            {setTime(w?.From) && <> · {fmtDateTime(w.From)} to {fmtDateTime(w.To)}{w.Focus ? `, worst ${fmtTime(w.Focus)}` : ""}{w.Guessed ? " (no time given: last 3 h)" : ""}</>}
            {d.Request.By && <> · by {d.Request.By}</>}
            {" · "}{d.Model ? `model ${d.Model}, ${num(d.Calls ?? 0)} tool calls` : "SANset's rules only"}
          </p>
        </div>
        {!running(d.State) && <div className="st-act"><CopyTicket kind="investigation" id={d.ID} /></div>}
      </div>
      {running(d.State) && (
        <section className="pn">
          <div className="ph"><h2>Running</h2><span className="note" role="status">{d.Progress?.[d.Progress.length - 1]}</span></div>
          <ol className="inv-prog">{(d.Progress ?? []).map((p, i) => <li key={i}>{p}</li>)}</ol>
        </section>
      )}
      {d.Error && <div className="err" role="alert">This investigation stopped: {d.Error} <InvestigateButton req={d.Request} label="Run again" title="Start a new investigation of the same request" /></div>}
      {d.ModelErr && <p className="note warn">The model part did not finish ({d.ModelErr}): this page shows SANset's own evidence and rules.</p>}
      {d.LeadingCause && (
        <section className="pn inv-lead">
          <div className="ph"><h2>Leading cause</h2>{d.Confidence && <span className={`tag ${d.Confidence === "high" ? "crit" : d.Confidence === "medium" ? "warn" : "info"}`}>{d.Confidence} confidence</span>}</div>
          <div className="pb">
            <p className="inv-cause">{d.LeadingCause}</p>
            {d.Summary && <p className="sub">{d.Summary}</p>}
            {(d.Objects ?? []).length > 0 && (
              <p className="sub">Looked at: {d.Objects!.map((o, i) => <span key={i}>{i ? ", " : ""}{o.Kind === "vm" && o.VC ? <Link to={`/vms/${encodeURIComponent(o.VC)}/${encodeURIComponent(o.Name)}`}>{o.Name}</Link> : o.Link ? <Link to={o.Link}>{o.Name}</Link> : /^(array|ontap|pfsystem)$/.test(o.Kind) ? <ArrayLink name={o.Name} /> : o.Name}</span>)}
                {(d.Incidents ?? []).length > 0 && <> · incidents {d.Incidents!.map((x, i) => <span key={x}>{i ? ", " : ""}<Link to={`/incidents/${x}`}>{x}</Link></span>)}</>}
              </p>
            )}
          </div>
        </section>
      )}
      {hyps.length > 0 && (
        <section className="pn">
          <div className="ph"><h2>Hypotheses</h2><span className="note">{model.length ? "Tested by the model; SANset's rules below" : "Marked by SANset's rules"}</span></div>
          <div className="pb">
            <Tree hyps={model.length ? model : rules} evIds={evIds} />
            {model.length > 0 && rules.length > 0 && (
              <details className="inv-raw"><summary>SANset's rules on the same evidence</summary><Tree hyps={rules} evIds={evIds} /></details>
            )}
          </div>
        </section>
      )}
      <div className="inc-grid">
        {(d.Unknowns ?? []).length > 0 && (
          <section className="pn">
            <div className="ph"><h2>What SANset cannot see</h2></div>
            <ul className="inv-list">{d.Unknowns!.map((u, i) => <li key={i}>{u}</li>)}</ul>
          </section>
        )}
        {(d.NextSteps ?? []).length > 0 && (
          <section className="pn">
            <div className="ph"><h2>Next steps</h2><span className="note">Advice: nothing was changed</span></div>
            <ul className="inv-list">{d.NextSteps!.map((u, i) => <li key={i}>{u}</li>)}</ul>
          </section>
        )}
      </div>
      <section className="pn">
        <div className="ph"><h2>Evidence<span className="count">{num(ev.length)}</span></h2><span className="note">P: read by SANset first · T: tools the model called</span></div>
        <div className="scroll">
          <table className="inv-ev">
            <colgroup><col style={{ width: 48 }} /><col style={{ width: "30%" }} /><col /></colgroup>
            <thead><tr><th>Id</th><th>What</th><th>Shows</th></tr></thead>
            <tbody>{ev.map((e) => <EvidenceRow key={e.ID} e={e} />)}</tbody>
          </table>
        </div>
      </section>
      {(d.Flagged ?? []).length > 0 && (
        <details className="how" style={{ margin: "4px 2px" }}>
          <summary>Removed by the guardrail ({num(d.Flagged!.length)}): numbers or names in no evidence</summary>
          <ul className="fz-expl">
            {d.Flagged!.map((f, i) => (
              <li key={i}><span className="note">{f.Where}: </span>{f.Sentence}
                {[...(f.Numbers ?? []), ...(f.Names ?? []), ...(f.Refs ?? [])].length > 0 && <span className="note"> (not found: {[...(f.Numbers ?? []), ...(f.Names ?? []), ...(f.Refs ?? [])].join(", ")})</span>}
              </li>
            ))}
          </ul>
        </details>
      )}
    </div>
  );
}
