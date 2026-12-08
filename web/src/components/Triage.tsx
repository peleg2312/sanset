import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, num, postTriage, type TriageReq, type TriageResp, type TriageState } from "../api";
import { tomorrowDate } from "../format";

// Findings lifecycle (docs/triage.md): who is on it, snoozed, in maintenance.
// Shared by Setup checks, Home and Sources.

const day = (iso?: string) => (iso ? new Date(iso).toLocaleDateString(undefined, { day: "numeric", month: "short" }) : "");

/** Chips that say what people said about an item. */
export function TriageBadges({ st }: { st?: TriageState }) {
  if (!st) return null;
  return (
    <span className="tri-badges">
      {st.Maint && <span className="chip tri-maint" title={`${st.Maint.object}: ${day(st.Maint.from)} to ${new Date(st.Maint.to).toLocaleString()}${st.Maint.reason ? ` · ${st.Maint.reason}` : ""}${st.Maint.by ? ` · set by ${st.Maint.by}` : ""}`}>in maintenance</span>}
      {st.Snoozed && <span className="chip" title={st.Note || undefined}>snoozed to {day(st.SnoozeUntil)}</span>}
      {st.Ack && <span className="chip tri-ack" title={`${st.AckAt ? new Date(st.AckAt).toLocaleString() : ""}${st.Note ? ` · ${st.Note}` : ""}`}>ack {st.AckBy}</span>}
      {st.Assignee && <span className="chip" title="Assigned to">→ {st.Assignee}</span>}
      {st.Note && !st.Ack && !st.Snoozed && <span className="chip" title={st.Note}>note</span>}
    </span>
  );
}

/** Ack, assign and snooze buttons for one item (key as the API names it). */
export function TriageActions({ k, st, canEdit, onError }: { k: string; st?: TriageState; canEdit: boolean; onError?: (msg: string) => void }) {
  const qc = useQueryClient();
  const [ask, setAsk] = useState<"" | "ack" | "assign" | "snooze">("");
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  if (!canEdit) return null;
  const send = async (req: TriageReq) => {
    setBusy(true);
    try {
      await postTriage({ ...req, key: k });
      setAsk("");
      setText("");
      // Every answer that shows triage state.
      await Promise.all(["checks", "findings", "estate", "triage", "brief", "sources"].map((q) => qc.invalidateQueries({ queryKey: [q] })));
    } catch (e) {
      onError?.(e instanceof Error ? e.message : String(e));
    }
    setBusy(false);
  };
  if (ask) {
    const label = { ack: "Acknowledge", assign: "Assign", snooze: "Snooze" }[ask];
    return (
      <form className="ck-ask" onSubmit={(e) => {
        e.preventDefault();
        if (ask === "ack") send({ action: "ack", note: text.trim() });
        else if (ask === "assign") send({ action: "assign", assignee: text.trim() });
        else if (text) send({ action: "snooze", until: text });
      }}>
        {ask === "snooze"
          ? <input className="inp" type="date" autoFocus aria-label="Snooze until" value={text} min={tomorrowDate()} onChange={(e) => setText(e.target.value)} />
          : <input className="inp" autoFocus aria-label={ask === "ack" ? "Note" : "Person or team"} placeholder={ask === "ack" ? "Note (optional)" : "Person or team"} value={text} onChange={(e) => setText(e.target.value)} />}
        <button type="submit" className="btn xs primary" disabled={busy || (ask === "snooze" && !text)}>{label}</button>
        <button type="button" className="btn xs" onClick={() => setAsk("")}>Cancel</button>
      </form>
    );
  }
  return (
    <span className="tri-acts">
      {st?.Ack
        ? <button type="button" className="btn xs" disabled={busy} onClick={() => send({ action: "unack" })} title="Take the acknowledgement back">Unack</button>
        : <button type="button" className="btn xs" disabled={busy} onClick={() => setAsk("ack")} title="Say someone is on it (who and when are recorded)">Ack…</button>}
      {st?.Assignee
        ? <button type="button" className="btn xs" disabled={busy} onClick={() => send({ action: "assign", assignee: "" })} title={`Assigned to ${st.Assignee}`}>Unassign</button>
        : <button type="button" className="btn xs" disabled={busy} onClick={() => setAsk("assign")} title="Give it to a person or team">Assign…</button>}
      {st?.SnoozeUntil
        ? <button type="button" className="btn xs" disabled={busy} onClick={() => send({ action: "unsnooze" })}>Wake</button>
        : <button type="button" className="btn xs" disabled={busy} onClick={() => setAsk("snooze")} title="Hide it until a date: it does not count on Home, Health or the brief until then">Snooze…</button>}
    </span>
  );
}

const local = (d: Date) => new Date(d.getTime() - d.getTimezoneOffset() * 6e4).toISOString().slice(0, 16);
const toUTC = (v: string) => (v ? new Date(v).toISOString() : "");

/** Maintenance windows (findings and root causes on these objects do not count while on) and the audit trail. */
export function MaintPanel() {
  const qc = useQueryClient();
  const t = useQuery({ queryKey: ["triage"], queryFn: ({ signal }) => api<TriageResp>("/api/triage", signal), retry: false });
  const [obj, setObj] = useState("");
  const [from, setFrom] = useState(() => local(new Date()));
  const [to, setTo] = useState(() => local(new Date(Date.now() + 4 * 36e5)));
  const [reason, setReason] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  if (!t.data) return null;
  const ws = t.data.windows.filter((w) => w.state !== "ended");
  const now = ws.filter((w) => w.state === "active").length;
  const send = async (req: TriageReq) => {
    setBusy(true);
    setErr("");
    try {
      await postTriage(req);
      await Promise.all(["checks", "findings", "estate", "triage", "brief"].map((q) => qc.invalidateQueries({ queryKey: [q] })));
      setObj("");
      setReason("");
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
    setBusy(false);
  };
  return (
    <details className="pn tri-maint-pn" open={now > 0 || undefined}>
      <summary className="ph"><h2>Maintenance windows</h2><span className="note">{ws.length ? `${num(now)} on now, ${num(ws.length - now)} planned` : "none set"} · findings and Home problems on these objects do not count while on</span></summary>
      {ws.length > 0 && (
        <table className="st-tbl">
          <thead><tr><th>Object</th><th>From</th><th>To</th><th>Why</th><th>Set by</th><th /></tr></thead>
          <tbody>
            {ws.map((w) => (
              <tr key={w.id}>
                <td><b>{w.object}</b> {w.state === "active" && <span className="tag info">on now</span>}</td>
                <td>{new Date(w.from).toLocaleString()}</td><td>{new Date(w.to).toLocaleString()}</td>
                <td>{w.reason}</td><td>{w.by}</td>
                <td>{t.data!.can_edit && <button type="button" className="btn xs" disabled={busy} onClick={() => send({ action: "unwindow", id: w.id })}>Remove</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {t.data.can_edit ? (
        <form className="tri-add" onSubmit={(e) => { e.preventDefault(); send({ action: "window", object: obj.trim(), from: toUTC(from), to: toUTC(to), reason: reason.trim() }); }}>
          <input className="inp" placeholder="Array, switch, host or name (* any)" aria-label="Object" value={obj} onChange={(e) => setObj(e.target.value)} />
          <input className="inp" type="datetime-local" aria-label="From" value={from} onChange={(e) => setFrom(e.target.value)} />
          <input className="inp" type="datetime-local" aria-label="To" value={to} onChange={(e) => setTo(e.target.value)} />
          <input className="inp" placeholder="Why (change number)" aria-label="Why" value={reason} onChange={(e) => setReason(e.target.value)} />
          <button type="submit" className="btn xs primary" disabled={busy || !obj.trim()}>Add window</button>
        </form>
      ) : t.data.why ? <p className="note">{t.data.why}</p> : null}
      {err && <div className="note crit" role="alert">{err}</div>}
      {t.data.audit.length > 0 && (
        <details className="tri-audit">
          <summary className="note">Recent changes ({num(t.data.audit.length)})</summary>
          <ul>
            {t.data.audit.slice(0, 25).map((a, i) => <li key={i}><span className="note">{new Date(a.at).toLocaleString()} · {a.user}</span> {a.what} <span className="note">{a.key}</span></li>)}
          </ul>
        </details>
      )}
    </details>
  );
}
