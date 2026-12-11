// "Copy as ticket" (docs/tickets.md): an incident, check, finding, VM verdict or investigation as a
// ticket for the site's ticket system. Title and plain-text body come from the site's template
// (Settings > Tickets); JSON has a stable schema. Copied or downloaded here: SANset calls no ticket system.
import "./ticket.css";
import { useEffect, useRef, useState } from "react";
import { api, copyText, qs, type Ticket, type TicketKind } from "../api";
import { ErrLine } from "./Status";

function download(name: string, text: string, type: string) {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 60_000);
}

const fileName = (t: Ticket) => `sanset-${t.Kind}-${t.ID.replace(/[^\w.-]+/g, "_").slice(0, 80)}`;

export function CopyTicket({ kind, id, object, label = "Copy as ticket" }: { kind: TicketKind; id: string; object?: string; label?: string }) {
  const [open, setOpen] = useState(false);
  const [t, setT] = useState<Ticket | null>(null);
  const [err, setErr] = useState("");
  const [done, setDone] = useState("");
  const box = useRef<HTMLDivElement>(null);
  const load = () => {
    setErr("");
    api<Ticket>(`/api/ticket${qs({ kind, id, object })}`).then(setT).catch((e: Error) => setErr(e.message));
  };
  useEffect(() => {
    if (!open) return;
    load();
    const away = (e: MouseEvent) => { if (box.current && !box.current.contains(e.target as Node)) setOpen(false); };
    const esc = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    document.addEventListener("mousedown", away);
    document.addEventListener("keydown", esc);
    return () => { document.removeEventListener("mousedown", away); document.removeEventListener("keydown", esc); };
  }, [open, kind, id, object]); // eslint-disable-line react-hooks/exhaustive-deps
  const said = (what: string) => { setDone(what); setTimeout(() => setDone(""), 1600); };
  const text = t ? `${t.Title}\n\n${t.Body}` : "";
  const json = t ? JSON.stringify(t, null, 2) : "";
  return (
    <span className="tk" ref={box}>
      <button type="button" className="btn xs" aria-expanded={open} onClick={() => setOpen(!open)}
        title="A title and body for your ticket system (what, where, since when, evidence, links back here, next step). Nothing is sent anywhere.">
        {label}
      </button>
      {open && (
        <div className="tk-pop" role="dialog" aria-label="Ticket">
          {err ? <ErrLine onRetry={load}>Could not make the ticket: {err}</ErrLine> : !t ? <p className="note">Making the ticket…</p> : (
            <>
              <input className="inp tk-title" readOnly value={t.Title} aria-label="Ticket title" onFocus={(e) => e.target.select()} />
              <textarea className="inp tk-body" readOnly value={t.Body} aria-label="Ticket body" rows={14} />
              <div className="tk-acts">
                <button type="button" className="btn xs primary" onClick={() => copyText(text).then((ok) => said(ok ? "Copied title and body" : "Could not copy: select the text"))}>Copy text</button>
                <button type="button" className="btn xs" onClick={() => copyText(t.Body).then((ok) => said(ok ? "Copied body" : "Could not copy"))}>Copy body</button>
                <button type="button" className="btn xs" onClick={() => copyText(json).then((ok) => said(ok ? "Copied JSON" : "Could not copy"))} title={`JSON, schema ${t.Schema}`}>Copy JSON</button>
                <button type="button" className="btn xs" onClick={() => download(`${fileName(t)}.txt`, text, "text/plain")}>Download .txt</button>
                <button type="button" className="btn xs" onClick={() => download(`${fileName(t)}.json`, json, "application/json")}>Download .json</button>
                <span className="note" role="status">{done}</span>
              </div>
              <p className="note">The wording comes from Settings, Tickets. SANset sends it nowhere.</p>
            </>
          )}
        </div>
      )}
    </span>
  );
}
