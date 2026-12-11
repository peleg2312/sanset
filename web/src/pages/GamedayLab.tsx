import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, postJSON, enc, errorText, fmtTime } from "../api";
import { ErrLine } from "../components/Status";

// Lab mode (docs/gamedays.md, "Lab mode"): SANset makes the game's change on a
// listed lab system, after the person reads the exact calls and types the
// system's name. Undo is one click and runs by itself when the timer ends.

type Preview = { target: string; calls: string[]; undo: string[] };
type LabStep = { step: number; say: string; kind: string; title: string; system: string; type: string; listed: boolean; preview?: Preview; err?: string; applied: boolean };
type LabChange = {
  step: number; action: { kind: string; system: string; params: Record<string, string> }; before: Record<string, string>;
  at: string; by: string; err?: string; undone?: string; undo_by?: string; back?: boolean; diff?: string; undo_err?: string;
};
export type LabRun = { changes: LabChange[]; undo_at?: string };
type LabView = { enabled: boolean; auto_undo_minutes: number; why?: string; steps: LabStep[]; run?: LabRun; open: number };

const typeText: Record<string, string> = { ontap: "ONTAP", mds: "MDS", vcenter: "vCenter" };

function left(at?: string) {
  if (!at) return "";
  const s = Math.max(0, Math.round((Date.parse(at) - Date.now()) / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

function changeState(c: LabChange): { k: string; t: string } {
  if (c.err) return { k: "bad", t: `Failed: ${c.err}` };
  if (!c.undone) return { k: "on", t: "Changed now" };
  if (c.undo_err) return { k: "bad", t: `Undo failed: ${c.undo_err}` };
  if (c.back === false) return { k: "bad", t: `Not back yet: ${c.diff || "differs"}` };
  return { k: "ok", t: `Undone ${fmtTime(new Date(c.undone))}, checked: back as before` };
}

/** The lab mode panel of a lab game: apply steps, undo, the timer. */
export function LabMode({ id, over }: { id: string; over: boolean }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["gameday-lab", id], queryFn: ({ signal }) => api<LabView>(`/api/gameday/runs/${enc(id)}/lab`, signal), refetchInterval: 15_000 });
  const [pick, setPick] = useState<LabStep | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [, tick] = useState(0);
  useEffect(() => { const t = setInterval(() => tick((n) => n + 1), 1000); return () => clearInterval(t); }, []);
  if (!q.data) return null;
  const v = q.data;
  const changes = v.run?.changes ?? [];
  if (over && !changes.length) return null;
  if (!v.steps.length && !changes.length && !v.enabled) return null;
  const post = async (path: string, body: unknown) => {
    setBusy(true);
    setErr("");
    try {
      const nv = await postJSON<LabView>(`/api/gameday/runs/${enc(id)}/lab/${path}`, body);
      qc.setQueryData(["gameday-lab", id], nv);
      setPick(null);
    } catch (e) {
      setErr(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="pn gd-pad gd-labm">
      <div className="gd-h2row">
        <h2>Lab mode{v.enabled ? "" : " (off)"}</h2>
        {v.open > 0 && v.run?.undo_at && <span className="gd-undoclock" aria-label="auto-undo in">Auto-undo in <b>{left(v.run.undo_at)}</b></span>}
      </div>
      {v.why && !over && <p className="muted gd-small">{v.why}{!v.enabled && " Run the Do steps by hand."}</p>}
      {!over && v.steps.length > 0 && (
        <ol className="gd-labsteps">
          {v.steps.map((s) => (
            <li key={s.step}>
              <div>
                <b>{s.title}</b> <span className="chip">{typeText[s.type] ?? s.type} {s.system}</span>
                <div className="muted gd-small">{s.say}</div>
                {s.err && <div className="gd-small gd-warnline">{s.err}</div>}
              </div>
              {s.applied ? <span className="gd-pill partly">Applied</span>
                : <button type="button" className="btn sm" disabled={!v.enabled || !s.listed || !!s.err || busy} onClick={() => { setErr(""); setPick(s); }}>Apply…</button>}
            </li>
          ))}
        </ol>
      )}
      {changes.length > 0 && (
        <ul className="gd-changes">
          {changes.map((c, i) => {
            const st = changeState(c);
            return (
              <li key={i} className={st.k}>
                <span className="gd-chdot" aria-hidden="true" />
                <span><b>{c.action.kind}</b> on {c.action.system} · {fmtTime(new Date(c.at))} by {c.by}<br /><span className="gd-small">{st.t}</span></span>
              </li>
            );
          })}
        </ul>
      )}
      {err && !pick && <ErrLine>{err}</ErrLine>}
      {v.open > 0 && <button type="button" className="btn danger sm" disabled={busy} onClick={() => void post("rollback", {})}>{busy ? "Undoing…" : "Undo all now"}</button>}
      {pick?.preview && createPortal(<Confirm s={pick} busy={busy} err={err} minutes={v.auto_undo_minutes} onClose={() => setPick(null)} onApply={(confirm) => void post("apply", { step: pick.step, confirm })} />, document.body)}
    </section>
  );
}

function Confirm({ s, busy, err, minutes, onClose, onApply }: { s: LabStep; busy: boolean; err: string; minutes: number; onClose: () => void; onApply: (confirm: string) => void }) {
  const [typed, setTyped] = useState("");
  const p = s.preview!;
  useEffect(() => {
    const k = (e: KeyboardEvent) => { if (e.key === "Escape") onClose(); };
    window.addEventListener("keydown", k);
    return () => window.removeEventListener("keydown", k);
  }, [onClose]);
  return (
    <>
      <div className="gd-scrim" onClick={onClose} aria-hidden="true" />
      <div className="gd-modal" role="dialog" aria-modal="true" aria-label={`Apply: ${s.title}`}>
        <h2>{s.title}</h2>
        <p className="gd-target">{p.target}</p>
        <h3>SANset will run</h3>
        <pre className="gd-calls">{p.calls.join("\n")}</pre>
        <h3>Undo (one click, or by itself after {minutes} min)</h3>
        <pre className="gd-calls">{p.undo.join("\n")}</pre>
        <label className="gd-lbl" htmlFor="gd-confirm">Type <b className="mono">{s.system}</b> to confirm</label>
        <input id="gd-confirm" className="inp" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} autoFocus />
        {err && <ErrLine>{err}</ErrLine>}
        <div className="gd-mbtns">
          <button type="button" className="btn sm" onClick={onClose}>Cancel</button>
          <button type="button" className="btn danger sm" disabled={busy || typed !== s.system} onClick={() => onApply(typed)}>{busy ? "Applying…" : `Apply on ${s.system}`}</button>
        </div>
      </div>
    </>
  );
}
