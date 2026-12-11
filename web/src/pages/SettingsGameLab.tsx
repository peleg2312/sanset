// Settings > Game lab (docs/gamedays.md, "Lab mode"): lab mode on/off, the
// auto-undo time, and the lab systems with their lab-only accounts. Passwords
// are keys of the credentials Secret (a file under the secrets folder), as for
// sources; a password typed for the test is used once and never saved.
// Mirrors internal/api/settings_gamelab.go.
import { useEffect, useState, type ReactNode } from "react";
import { postJSON, errorText } from "../api";
import { Select } from "../components/Select";
import { useUnsaved } from "./useUnsaved";

export type LabSystem = {
  name: string; type: string; url: string; username: string;
  password_file: string; password_env: string; ca_file: string; tls_server_name: string; insecure_skip_verify: boolean;
};
export type GameLabSetting = {
  enabled: boolean; auto_undo_minutes: number; systems: LabSystem[];
  kinds: { kind: string; type: string; title: string }[];
  secrets_dir: string; sources: { name: string; url: string; username: string }[];
};
type GameLabSave = { enabled: boolean; auto_undo_minutes: number; systems: LabSystem[] };

const typeText: Record<string, string> = { ontap: "ONTAP", mds: "MDS", vcenter: "vCenter" };
const typeHint: Record<string, string> = {
  ontap: "The cluster name as SANset shows it. ONTAP 9.12+, REST.",
  mds: "The switch name as SANset shows it. NX-API on (feature nxapi), NX-OS 8.x-9.4.",
  vcenter: "The vCenter name as SANset shows it. ESXi changes go through vCenter only.",
};
const blank = (): LabSystem => ({ name: "", type: "ontap", url: "https://", username: "", password_file: "", password_env: "", ca_file: "", tls_server_name: "", insecure_skip_verify: false });

function hostOf(u: string) {
  try { return new URL(u).hostname.toLowerCase(); } catch { return ""; }
}

export function GameLabTab({ v, ro, save, reset, Bar }: {
  v: GameLabSetting; ro: boolean; save: (v: GameLabSave) => Promise<boolean>; reset: ReactNode;
  Bar: (p: { dirty: boolean; busy: boolean; onSave: () => void; onDiscard: () => void; what: string }) => ReactNode;
}) {
  const [on, setOn] = useState(v.enabled);
  const [mins, setMins] = useState(String(v.auto_undo_minutes));
  const [sys, setSys] = useState<LabSystem[]>(v.systems);
  const [edit, setEdit] = useState<number | null>(null); // index; sys.length = a new one
  const [busy, setBusy] = useState(false);
  const discard = () => { setOn(v.enabled); setMins(String(v.auto_undo_minutes)); setSys(v.systems); setEdit(null); };
  useEffect(discard, [v]); // eslint-disable-line react-hooks/exhaustive-deps
  const n = Number(mins);
  const bad = !Number.isInteger(n) || n < 5 || n > 240;
  const dirty = on !== v.enabled || n !== v.auto_undo_minutes || JSON.stringify(sys) !== JSON.stringify(v.systems);
  useUnsaved("gamelab", dirty);
  const none = sys.length === 0;
  const put = (i: number, l: LabSystem) => { const c = [...sys]; c[i] = l; setSys(c); setEdit(null); };
  return (
    <>
      <section className="pn">
        <div className="ph"><h2>Lab mode</h2><div className="tools">{reset}</div></div>
        <p className="note pad">Lets a lab game day make its change on a lab system itself: the player sees the exact calls, types the system's name to confirm, and SANset undoes it with one click or by itself when the time is up. Only the systems below, only the game's own changes. Everything else in SANset stays read-only.</p>
        <div className="pad set-gl">
          <label className="set-gl-on"><input type="checkbox" checked={on} disabled={ro || (none && !on)} onChange={(e) => setOn(e.target.checked)} /> <b>Lab mode on</b></label>
          <label>Undo by itself after <input className={`inp sm${bad ? " bad" : ""}`} style={{ width: 80 }} inputMode="numeric" value={mins} disabled={ro} onChange={(e) => setMins(e.target.value)} aria-label="Auto-undo minutes" /> minutes <span className="note">(5 to 240)</span></label>
          {none && <p className="note warn">Add a lab system below first.</p>}
        </div>
      </section>
      <section className="pn">
        <div className="ph">
          <h2>Lab systems <span className="count">{sys.length}</span></h2>
          {!ro && edit === null && <div className="tools"><button type="button" className="btn sm" onClick={() => setEdit(sys.length)}>Add lab system</button></div>}
        </div>
        <p className="note pad">Test gear only, each with its own lab account: never a production system, never a source's account. The password is a key of the credentials Secret, under {v.secrets_dir}.</p>
        {sys.length > 0 && (
          <table className="set-own">
            <thead><tr><th>Name</th><th>Type</th><th>Address</th><th>Lab account</th><th>Password from</th><th /></tr></thead>
            <tbody>{sys.map((s, i) => (
              <tr key={i}>
                <td className="mono">{s.name}</td><td>{typeText[s.type] ?? s.type}</td><td className="mono">{s.url}</td><td className="mono">{s.username}</td>
                <td className="note mono">{s.password_file || (s.password_env && `variable ${s.password_env}`)}</td>
                <td className="set-gl-act">{!ro && edit === null && <>
                  <button type="button" className="btn xs" onClick={() => setEdit(i)}>Edit</button>
                  <button type="button" className="btn xs" onClick={() => setSys(sys.filter((_, j) => j !== i))}>Remove</button>
                </>}</td>
              </tr>
            ))}</tbody>
          </table>
        )}
        {edit !== null && <Editor init={sys[edit] ?? blank()} isNew={edit === sys.length} v={v} others={sys.filter((_, j) => j !== edit)} onCancel={() => setEdit(null)} onDone={(l) => put(edit, l)} />}
      </section>
      <section className="pn">
        <div className="ph"><h2>What a game may change</h2></div>
        <ul className="pad set-gl-kinds">{v.kinds.map((k) => <li key={k.kind}><span className="chip">{typeText[k.type] ?? k.type}</span> {k.title}</li>)}</ul>
        <p className="note pad">ESXi changes go through vCenter only, never the host. Nothing outside this list can run.</p>
      </section>
      {!ro && <Bar dirty={dirty && !bad && edit === null} busy={busy} what="Game lab changed" onDiscard={discard}
        onSave={() => { setBusy(true); void save({ enabled: on && sys.length > 0, auto_undo_minutes: n, systems: sys }).finally(() => setBusy(false)); }} />}
    </>
  );
}

function Editor({ init, isNew, v, others, onCancel, onDone }: { init: LabSystem; isNew: boolean; v: GameLabSetting; others: LabSystem[]; onCancel: () => void; onDone: (l: LabSystem) => void }) {
  const [l, setL] = useState<LabSystem>(init);
  const [pw, setPw] = useState("");
  const [test, setTest] = useState<{ ok: boolean; detail: string } | null>(null);
  const [testing, setTesting] = useState(false);
  const set = (p: Partial<LabSystem>) => { setL({ ...l, ...p }); setTest(null); };
  const suggested = `${v.secrets_dir}/${l.name || "<name>"}-password`;
  const src = v.sources.find((s) => hostOf(s.url) !== "" && hostOf(s.url) === hostOf(l.url) && s.username.trim().toLowerCase() === l.username.trim().toLowerCase());
  const dup = others.some((o) => o.name === l.name.trim());
  const ok = /^[A-Za-z0-9_.-]{1,128}$/.test(l.name.trim()) && /^https:\/\/[^/]+\/?$/.test(l.url.trim()) && l.username.trim() !== "" && (l.password_file.trim() !== "" || l.password_env !== "") && !src && !dup;
  const run = async () => {
    setTesting(true);
    setTest(null);
    try {
      setTest(await postJSON<{ ok: boolean; detail: string }>("/api/settings/game_lab/test", { system: l, password: pw }));
    } catch (e) {
      setTest({ ok: false, detail: errorText(e) });
    } finally {
      setTesting(false);
    }
  };
  return (
    <div className="pad set-gl-ed">
      <h3>{isNew ? "New lab system" : `Edit ${init.name}`}</h3>
      <div className="set-gl-grid">
        <label>Type<Select size="sm" label="Type" value={l.type} onChange={(t) => set({ type: t })} options={Object.keys(typeText).map((k) => ({ value: k, label: typeText[k] }))} /></label>
        <label>Name<input className={`inp sm${dup ? " bad" : ""}`} value={l.name} onChange={(e) => set({ name: e.target.value })} placeholder="lab-ntap-01" spellCheck={false} /></label>
        <label>Address<input className="inp sm" value={l.url} onChange={(e) => set({ url: e.target.value })} placeholder="https://lab-ntap-01.corp.local" spellCheck={false} /></label>
        <label>Lab account<input className={`inp sm${src ? " bad" : ""}`} value={l.username} onChange={(e) => set({ username: e.target.value })} placeholder="sanset-lab" spellCheck={false} autoComplete="off" /></label>
        <label>Password file (Secret key)<input className="inp sm" value={l.password_file} onChange={(e) => set({ password_file: e.target.value, password_env: "" })} placeholder={suggested} spellCheck={false} /></label>
        <label>CA file<input className="inp sm" value={l.ca_file} onChange={(e) => set({ ca_file: e.target.value })} placeholder="optional, e.g. /etc/sanset/ca/lab-ca.pem" spellCheck={false} /></label>
      </div>
      <p className="note">{typeHint[l.type]}</p>
      {!l.password_file && !l.password_env && <p className="note"><button type="button" className="linkish" onClick={() => set({ password_file: suggested })}>Use {suggested}</button> (add that key to the credentials Secret)</p>}
      {l.password_env && <p className="note">Password from variable {l.password_env} (set in config.yaml).</p>}
      <label className="set-gl-on"><input type="checkbox" checked={l.insecure_skip_verify} onChange={(e) => set({ insecure_skip_verify: e.target.checked })} /> Skip the certificate check (lab only)</label>
      {src && <p className="note warn">This is source {src.name}'s account on the same host. Lab mode needs its own lab-only account.</p>}
      {dup && <p className="note warn">Another lab system has this name.</p>}
      <div className="set-gl-test">
        <input className="inp sm" type="password" value={pw} onChange={(e) => { setPw(e.target.value); setTest(null); }} placeholder="Password for the test only (not saved)" autoComplete="new-password" aria-label="Password for the test only" />
        <button type="button" className="btn sm" disabled={testing || !ok} onClick={() => void run()}>{testing ? "Testing…" : "Test connection"}</button>
      </div>
      {test && <p className={`note ${test.ok ? "set-gl-ok" : "warn"}`}>{test.ok ? "Works: " : "Failed: "}{test.detail}</p>}
      <p className="note">The test only reads: it signs in and asks what the system is.</p>
      <div className="set-gl-btns">
        <button type="button" className="btn sm" onClick={onCancel}>Cancel</button>
        <button type="button" className="btn primary sm" disabled={!ok} onClick={() => onDone({ ...l, name: l.name.trim(), url: l.url.trim().replace(/\/$/, ""), username: l.username.trim(), password_file: l.password_file.trim() })}>{isNew ? "Add" : "Done"}</button>
      </div>
    </div>
  );
}
