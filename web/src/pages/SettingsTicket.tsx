// Settings > Tickets (docs/tickets.md): the title and body templates of "Copy as ticket", with
// {placeholders}, so the text fits the site's ticket system, and the address links start with.
// Mirrors internal/api/settings_ticket.go. SANset calls no ticket system.
import { useEffect, useState, type ReactNode } from "react";
import { useUnsaved } from "./useUnsaved";

export type TicketSetting = {
  title: string; template: string; base_url: string;
  default_title: string; default_template: string; placeholders: string[];
};
type TicketSave = { title: string; template: string; base_url: string };

export function TicketTab({ v, ro, save, reset, Bar }: {
  v: TicketSetting; ro: boolean; save: (v: TicketSave) => Promise<boolean>; reset: ReactNode;
  Bar: (p: { dirty: boolean; busy: boolean; onSave: () => void; onDiscard: () => void; what: string }) => ReactNode;
}) {
  const start = () => ({ title: v.title || v.default_title, template: v.template || v.default_template, base_url: v.base_url });
  const [f, setF] = useState(start);
  const [busy, setBusy] = useState(false);
  const discard = () => setF(start());
  useEffect(discard, [v]); // eslint-disable-line react-hooks/exhaustive-deps
  const cur = start();
  const dirty = f.title !== cur.title || f.template !== cur.template || f.base_url !== cur.base_url;
  useUnsaved("ticket", dirty);
  const badURL = f.base_url.trim() !== "" && !/^https?:\/\/[^/\s]+/.test(f.base_url.trim());
  return (
    <>
      <section className="pn">
        <div className="ph"><h2>Ticket template</h2><div className="tools">{reset}</div></div>
        <p className="note pad">"Copy as ticket" on incidents, setup checks, the VM page and investigations makes a title and a plain-text body from these templates, to paste into your ticket system. SANset sends nothing anywhere.</p>
        <div className="pad set-tk">
          <label>Title <input className="inp" value={f.title} disabled={ro} onChange={(e) => setF({ ...f, title: e.target.value })} aria-label="Ticket title template" /></label>
          <label>Body <textarea className="inp set-tk-body" rows={18} value={f.template} disabled={ro} onChange={(e) => setF({ ...f, template: e.target.value })} aria-label="Ticket body template" /></label>
          <p className="note">Placeholders: {v.placeholders.map((p) => <code key={p}>{`{${p}}`}</code>).reduce<ReactNode[]>((a, c, i) => (i ? [...a, " ", c] : [c]), [])}. Lists (where, evidence, next, links) are one "- " line each.</p>
          <label>Links start with <input className={`inp${badURL ? " bad" : ""}`} placeholder="the address in the browser" value={f.base_url} disabled={ro} onChange={(e) => setF({ ...f, base_url: e.target.value })} aria-label="Base URL for links" /></label>
          {badURL && <p className="note warn">Use https://host or http://host.</p>}
          {!ro && <p><button type="button" className="btn xs" onClick={() => setF({ ...f, title: v.default_title, template: v.default_template })}>Use SANset's wording</button></p>}
        </div>
      </section>
      {!ro && <Bar dirty={dirty && !badURL} busy={busy} what="Ticket template changed" onDiscard={discard}
        onSave={async () => { setBusy(true); await save({ title: f.title, template: f.template, base_url: f.base_url.trim() }); setBusy(false); }} />}
    </>
  );
}
