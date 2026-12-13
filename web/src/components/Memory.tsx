import "../pages/incidents.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, fmtDateTime, num, postJSON, qs } from "../api";

// Incident memory (internal/api/memory.go, docs/memory.md): "Seen before" by
// structure, the Close out form, engineers' notes on objects, runbook drafts.
// Everything people write here stays in SANset; nothing goes to GitLab or a source.

export type MemRecord = {
  ID: string; Kind: string; Title: string; Element: string; Start: string; End?: string; Minutes: number;
  Affected: { VMs: number; Hosts: number; PVs: number };
  Confirmed?: "yes" | "no" | "other"; Cause?: string; Fix?: string; Notes?: string; Links?: string[]; ClosedBy?: string; ClosedAt?: string;
  Score?: number; Shared?: string[]; SameObject?: boolean;
};
export type MemNote = { ID: string; Object: string; Text: string; Links?: string[]; By: string; At: string };
export type Similar = { Record?: MemRecord; Matches: MemRecord[]; SeenBefore?: { Text: string; Times: number }; Notes: MemNote[] };
export type NotesResp = { Notes: MemNote[]; Total: number; User: string; Admin: boolean };
export type RunbookRow = { Key: string; Title: string; Fix: string; Causes: string[]; Records: string[]; File: string };
export type RunbookResp = RunbookRow & { Markdown: string; By: string; Note?: string };

const day = (s: string) => s.slice(0, 10);
const confirmText: Record<string, string> = { yes: "cause confirmed", no: "cause not confirmed", other: "other cause" };

/** "Seen before" for an incident or a VM diagnosis: past incidents built the same way, and what fixed them. */
export function SeenBefore({ incident, vm, dcase, compact }: { incident?: string; vm?: string; dcase?: string; compact?: boolean }) {
  const q = useQuery({
    queryKey: ["mem-similar", incident, vm, dcase], staleTime: 60_000, retry: false,
    queryFn: ({ signal }) => api<Similar>(`/api/memory/similar${qs({ incident, vm, case: dcase, limit: 5 })}`, signal),
  });
  const [open, setOpen] = useState(false);
  if (!q.isSuccess || !q.data.SeenBefore) return null;
  const d = q.data;
  return (
    <section className={`pn mem-seen${compact ? " compact" : ""}`} aria-label="Seen before">
      <div className="ph">
        <h2>{d.SeenBefore!.Text.replace(/ \([^)]*\)$/, "")}</h2>
        <button type="button" className="btn xs" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide" : `${d.Matches.length} past`}</button>
      </div>
      <p className="note mem-why">Matched by structure (cause, path, objects, metric shape, time of day), not by text.</p>
      {open && (
        <ul className="mem-list">
          {d.Matches.map((m) => (
            <li key={m.ID}>
              <span className="mem-score" title="similarity 0 to 1">{m.Score?.toFixed(2)}</span>
              <span>
                <Link to={`/incidents/${m.ID}`}><b>{m.Title}</b></Link> <span className="note">{day(m.Start)} · {m.Minutes} min · {m.ID}</span>
                {m.Fix && <span className="sub">Fix: {m.Fix}</span>}
                <span className="sub">{m.Confirmed ? confirmText[m.Confirmed] : "not closed out"}{m.Links?.length ? ` · ${m.Links.join(", ")}` : ""}{m.Shared?.length ? ` · ${m.Shared.slice(0, 3).join(", ")}` : ""}</span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

/** Close out a closed incident: was the cause right, what fixed it. Small and optional. */
export function CloseOut({ id }: { id: string }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["mem-similar", id, undefined, undefined], queryFn: ({ signal }) => api<Similar>(`/api/memory/similar${qs({ incident: id, limit: 5 })}`, signal), retry: false });
  const rec = q.data?.Record;
  const [edit, setEdit] = useState(false);
  const [f, setF] = useState({ Confirmed: "", Cause: "", Fix: "", Notes: "", Links: "" });
  const save = useMutation({
    mutationFn: () => postJSON<MemRecord>(`/api/incidents/${encodeURIComponent(id)}/closeout`, { ...f, Links: f.Links.split(/[\s,]+/).filter(Boolean) }),
    onSuccess: () => { setEdit(false); qc.invalidateQueries({ queryKey: ["mem-similar"] }); qc.invalidateQueries({ queryKey: ["mem-overview"] }); },
  });
  if (q.isError && (q.error as ApiError).status === 503) return null; // memory off
  const start = () => {
    setF({ Confirmed: rec?.Confirmed ?? "", Cause: rec?.Cause ?? "", Fix: rec?.Fix ?? "", Notes: rec?.Notes ?? "", Links: (rec?.Links ?? []).join(" ") });
    setEdit(true);
  };
  const done = rec && (rec.Confirmed || rec.Fix || rec.Notes);
  return (
    <section className="pn mem-close" aria-label="Close out">
      <div className="ph">
        <h2>Close out</h2>
        <span className="note">{done ? `by ${rec!.ClosedBy} ${rec!.ClosedAt ? fmtDateTime(rec!.ClosedAt) : ""}` : "optional: helps the next one"}</span>
        {!edit && <button type="button" className="btn xs" onClick={start}>{done ? "Edit" : "Close out"}</button>}
      </div>
      {!edit && done && (
        <div className="pb mem-done">
          <p><b>{confirmText[rec!.Confirmed ?? ""] ?? "Cause not said"}</b>{rec!.Cause ? `: ${rec!.Cause}` : ""}</p>
          {rec!.Fix && <p>Fix: {rec!.Fix}</p>}
          {rec!.Notes && <p className="sub">{rec!.Notes}</p>}
          {rec!.Links?.length ? <p className="sub">{rec!.Links.join(", ")}</p> : null}
        </div>
      )}
      {edit && (
        <form className="pb mem-form" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
          <div className="seg sm" role="group" aria-label="Was SANset's cause right?">
            <span className="note">SANset's cause right?</span>
            {(["yes", "no", "other"] as const).map((v) => (
              <button key={v} type="button" aria-pressed={f.Confirmed === v} onClick={() => setF({ ...f, Confirmed: f.Confirmed === v ? "" : v })}>{v === "other" ? "Other" : v === "yes" ? "Yes" : "No"}</button>
            ))}
          </div>
          {(f.Confirmed === "no" || f.Confirmed === "other") && <input className="inp" placeholder="What the cause was" value={f.Cause} maxLength={2000} onChange={(e) => setF({ ...f, Cause: e.target.value })} />}
          <input className="inp" placeholder="What fixed it" value={f.Fix} maxLength={2000} onChange={(e) => setF({ ...f, Fix: e.target.value })} />
          <textarea className="inp" rows={2} placeholder="Notes" value={f.Notes} maxLength={2000} onChange={(e) => setF({ ...f, Notes: e.target.value })} />
          <input className="inp" placeholder="Ticket or change, e.g. INC0042 CHG-311" value={f.Links} onChange={(e) => setF({ ...f, Links: e.target.value })} />
          <span className="mem-act">
            <button type="submit" className="btn sm primary" disabled={save.isPending}>Save</button>
            <button type="button" className="btn sm" onClick={() => setEdit(false)}>Cancel</button>
            {save.isError && <span className="note warn">{(save.error as Error).message}</span>}
          </span>
        </form>
      )}
    </section>
  );
}

/** Engineers' notes on one object, and "Add note". Notes go to Ask and investigations as context. */
/** The team's notes on one object. With `adding`/`setAdding` the page holds the "Add note" button (by its
 *  other header actions) and the panel shows only while a note exists or one is being written. */
export function ObjectNotes({ object, label, adding: addingP, setAdding: setAddingP }: { object: string; label?: string; adding?: boolean; setAdding?: (v: boolean) => void }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["mem-notes", object], queryFn: ({ signal }) => api<NotesResp>(`/api/memory/notes${qs({ object })}`, signal), retry: false, staleTime: 30_000 });
  const [text, setText] = useState("");
  const [addingS, setAddingS] = useState(false);
  const quiet = setAddingP !== undefined;
  const adding = addingP ?? addingS;
  const setAdding = setAddingP ?? setAddingS;
  const refresh = () => { qc.invalidateQueries({ queryKey: ["mem-notes"] }); qc.invalidateQueries({ queryKey: ["mem-similar"] }); };
  const add = useMutation({
    mutationFn: () => postJSON<MemNote>("/api/memory/notes", { Object: object, Text: text }),
    onSuccess: () => { setText(""); setAdding(false); refresh(); },
  });
  const del = useMutation({
    mutationFn: async (id: string) => {
      const r = await fetch(`/api/memory/notes/${encodeURIComponent(id)}`, { method: "DELETE", headers: { Accept: "application/json" } });
      if (!r.ok) throw new ApiError(r.status, (await r.json().catch(() => ({}))).Error ?? `HTTP ${r.status}`);
    },
    onSuccess: refresh,
  });
  if (!q.isSuccess) return null; // memory off or not reachable: draw nothing
  const d = q.data;
  if (quiet && !adding && d.Notes.length === 0) return null;
  // No notes and not adding: one line, not an empty panel.
  const none = !adding && d.Notes.length === 0;
  return (
    <section className={`pn mem-notes${none ? " mem-none" : ""}`} aria-label="Notes">
      <div className="ph">
        <h2>Notes{d.Total ? <span className="count">{d.Total}</span> : null}</h2>
        <span className="note">{none ? `none yet${label ? ` on ${label}` : ""}; Ask uses the team's notes` : `the team's own notes${label ? ` on ${label}` : ""}; Ask uses them`}</span>
        {!adding && <button type="button" className="btn xs" onClick={() => setAdding(true)}>Add note</button>}
      </div>
      {adding && (
        <form className="pb mem-form" onSubmit={(e) => { e.preventDefault(); if (text.trim()) add.mutate(); }}>
          <textarea className="inp" rows={2} autoFocus placeholder="What the next engineer should know (owner, quirk, history)" value={text} maxLength={2000} onChange={(e) => setText(e.target.value)} />
          <span className="mem-act">
            <button type="submit" className="btn sm primary" disabled={add.isPending || !text.trim()}>Save</button>
            <button type="button" className="btn sm" onClick={() => { setAdding(false); setText(""); }}>Cancel</button>
            {add.isError && <span className="note warn">{(add.error as Error).message}</span>}
          </span>
        </form>
      )}
      {d.Notes.length > 0 && (
        <ul className="mem-list">
          {d.Notes.map((n) => (
            <li key={n.ID}>
              <span className="mem-txt">{n.Text}<span className="sub">{n.By} · {fmtDateTime(n.At)}</span></span>
              {(d.Admin || n.By.toLowerCase() === d.User.toLowerCase()) && (
                <button type="button" className="btn xs" disabled={del.isPending} onClick={() => del.mutate(n.ID)} aria-label="Delete note">Delete</button>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function download(name: string, text: string) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([text], { type: "text/markdown" }));
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}

function Draft({ rb, model }: { rb: RunbookRow; model: boolean }) {
  const [by, setBy] = useState<"" | "model">("");
  const q = useQuery({
    queryKey: ["mem-runbook", rb.Key, by], staleTime: 300_000, retry: false,
    queryFn: ({ signal }) => api<RunbookResp>(`/api/memory/runbooks/${encodeURIComponent(rb.Key)}${qs({ draft: by })}`, signal),
  });
  return (
    <div className="pb mem-draft">
      <span className="mem-act">
        {model && <button type="button" className="btn xs" disabled={by === "model" || q.isFetching} onClick={() => setBy("model")}>Draft with the model</button>}
        <button type="button" className="btn xs primary" disabled={!q.data} onClick={() => q.data && download(rb.File, q.data.Markdown)}>Download .md</button>
        <span className="note">{q.isFetching ? "drafting…" : q.data ? (q.data.By === "template" ? "SANset's template from the records" : `written by ${q.data.By} from the records only`) : ""}</span>
      </span>
      {q.data?.Note && <p className="note">{q.data.Note}</p>}
      {q.isError && <p className="note warn">{(q.error as Error).message}</p>}
      {q.data && <pre className="tn-code mem-md">{q.data.Markdown}</pre>}
      <p className="note">A draft: review it, then commit it to the team brain's <code>knowledge/runbooks/</code> yourselves. SANset never writes to GitLab.</p>
    </div>
  );
}

/** Runbook drafts: 2+ confirmed incidents with one cause and one fix. */
export function RunbookDrafts() {
  const q = useQuery({ queryKey: ["mem-overview"], queryFn: ({ signal }) => api<{ Runbooks: RunbookRow[]; Model: boolean; Records: number; Closed: number; Where: string }>("/api/memory", signal), retry: false, staleTime: 60_000 });
  const [open, setOpen] = useState("");
  if (!q.isSuccess) return null;
  const d = q.data;
  return (
    <section className={`pn mem-rb${(d.Runbooks ?? []).length === 0 ? " mem-none" : ""}`} aria-label="Runbook drafts">
      <div className="ph">
        <h2>Runbook drafts{(d.Runbooks ?? []).length ? <span className="count">{(d.Runbooks ?? []).length}</span> : null}</h2>
        {(d.Runbooks ?? []).length === 0 && <span className="note">none yet: one appears when two closed-out incidents share a cause and a fix</span>}
        <span className="note" title={`Kept in ${d.Where}`}>{d.Records ? `${num(d.Closed)} of ${num(d.Records)} past incidents closed out` : "no past incidents yet"}</span>
      </div>
      {(d.Runbooks ?? []).length === 0 ? null : (
        <ul className="mem-list">
          {(d.Runbooks ?? []).map((rb) => (
            <li key={rb.Key} className="mem-rbi">
              <button type="button" className="tn-sum" aria-expanded={open === rb.Key} onClick={() => setOpen(open === rb.Key ? "" : rb.Key)}>
                <span className="tag info">{rb.Records.length} incidents</span><b>{rb.Title}</b><span className="tn-chev" aria-hidden="true">{open === rb.Key ? "▾" : "▸"}</span>
              </button>
              {open === rb.Key && <Draft rb={rb} model={d.Model} />}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
