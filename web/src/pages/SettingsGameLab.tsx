// Settings > Game lab (docs/gamedays.md, "Lab mode"): lab mode on/off and the
// auto-undo time. The lab systems and their lab-only accounts are set in
// config.yaml only (game_lab.systems). Mirrors internal/api/settings_gamelab.go.
import { useEffect, useState, type ReactNode } from "react";
import { useUnsaved } from "./useUnsaved";

export type GameLabSetting = {
  enabled: boolean; auto_undo_minutes: number;
  systems: { name: string; type: string; url: string; username: string; secret: string }[];
  kinds: { kind: string; type: string; title: string }[];
};
const typeText: Record<string, string> = { ontap: "ONTAP", mds: "MDS", vcenter: "vCenter" };

export function GameLabTab({ v, ro, save, reset, Bar }: {
  v: GameLabSetting; ro: boolean; save: (v: { enabled: boolean; auto_undo_minutes: number }) => Promise<boolean>; reset: ReactNode;
  Bar: (p: { dirty: boolean; busy: boolean; onSave: () => void; onDiscard: () => void; what: string }) => ReactNode;
}) {
  const [on, setOn] = useState(v.enabled);
  const [mins, setMins] = useState(String(v.auto_undo_minutes));
  const [busy, setBusy] = useState(false);
  useEffect(() => { setOn(v.enabled); setMins(String(v.auto_undo_minutes)); }, [v.enabled, v.auto_undo_minutes]);
  const n = Number(mins);
  const bad = !Number.isInteger(n) || n < 5 || n > 240;
  const dirty = on !== v.enabled || n !== v.auto_undo_minutes;
  useUnsaved("gamelab", dirty);
  const none = v.systems.length === 0;
  return (
    <>
      <section className="pn">
        <div className="ph"><h2>Lab mode</h2><div className="tools">{reset}</div></div>
        <p className="note pad">Lets a lab game day make its change on a lab system itself: the player sees the exact calls, types the system's name to confirm, and SANset undoes it with one click or by itself when the time is up. Only the systems below, only the game's own changes. Everything else in SANset stays read-only.</p>
        <div className="pad set-gl">
          <label className="set-gl-on"><input type="checkbox" checked={on} disabled={ro || (none && !on)} onChange={(e) => setOn(e.target.checked)} /> <b>Lab mode on</b></label>
          <label>Undo by itself after <input className={`inp sm${bad ? " bad" : ""}`} style={{ width: 80 }} inputMode="numeric" value={mins} disabled={ro} onChange={(e) => setMins(e.target.value)} aria-label="Auto-undo minutes" /> minutes <span className="note">(5 to 240)</span></label>
          {none && <p className="note warn">No lab systems yet: add them in config.yaml under game_lab.systems (each with its own lab-only account), then switch lab mode on.</p>}
        </div>
      </section>
      <section className="pn">
        <div className="ph"><h2>Lab systems <span className="count">{v.systems.length}</span></h2></div>
        {none ? <p className="empty">None. Set in config.yaml (game_lab.systems); never a production system.</p> : (
          <table className="set-own">
            <thead><tr><th>Name</th><th>Type</th><th>Address</th><th>Lab account</th><th>Password from</th></tr></thead>
            <tbody>{v.systems.map((s) => <tr key={s.name}><td className="mono">{s.name}</td><td>{typeText[s.type] ?? s.type}</td><td className="mono">{s.url}</td><td className="mono">{s.username}</td><td className="note">{s.secret}</td></tr>)}</tbody>
          </table>
        )}
      </section>
      <section className="pn">
        <div className="ph"><h2>What a game may change</h2></div>
        <ul className="pad set-gl-kinds">{v.kinds.map((k) => <li key={k.kind}><span className="chip">{typeText[k.type] ?? k.type}</span> {k.title}</li>)}</ul>
        <p className="note pad">ESXi changes go through vCenter only, never the host. Nothing outside this list can run.</p>
      </section>
      {!ro && <Bar dirty={dirty && !bad} busy={busy} what="Lab mode changed" onDiscard={() => { setOn(v.enabled); setMins(String(v.auto_undo_minutes)); }} onSave={() => { setBusy(true); void save({ enabled: on, auto_undo_minutes: n }).finally(() => setBusy(false)); }} />}
    </>
  );
}
