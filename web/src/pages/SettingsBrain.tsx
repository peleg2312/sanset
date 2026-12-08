import { useEffect, useState, type ReactNode } from "react";
import { useUnsaved } from "./useUnsaved";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, bytes, fmtDateTime, num, postJSON } from "../api";

// Mirrors config.Brain (internal/config/brain.go) and the views in
// internal/api/brain.go. config.Duration has no JSON methods, so "every"
// arrives as {"Duration": nanoseconds}; it is sent back in the shape it came.
type Every = { Duration: number } | number;
export type BrainServerSetting = { name: string; disabled: boolean; calls_per_minute: number; max_concurrent: number; deny: string[] | null };
export type BrainSetting = {
  gitlab_url: string; project: string; ref: string; plugin: string; docs: string[] | null; token_header: string; ca_file: string;
  insecure_skip_verify: boolean; every: Every; ask: boolean | null; servers: BrainServerSetting[] | null;
};
type Layout = {
  plugin: string; plugin_json: string; mcp_json: string; hooks_json: string; team_json: string;
  skill_dirs: string[] | null; agent_dirs: string[] | null; doc_dirs: string[] | null; notes: string[] | null;
};
type Status = {
  on: boolean; gitlab: string; project: string; ref: string; last_check: string; last_success: string; last_change: string; next_check: string;
  error?: string; calls: number; bytes: number; demo?: boolean;
};
type FileView = { Path: string; Kind: string; Name: string; Description: string; Bytes: number; Off?: boolean };
type Hook = { event: string; matcher?: string; command: string };
type ClientStats = { Calls: number; Errors: number; Refused: number; LastError: string; LastCall: string; PausedUntil: string; RateShare: number; BreakerOpen: boolean };
type ServerView = {
  name: string; type: string; url?: string; description?: string; unusable?: string;
  policy: BrainServerSetting; use: boolean; why?: string; per_minute: number; stats?: ClientStats;
};
export type BrainView = {
  On: boolean; Ask: boolean; Demo: boolean; Status: Status; Fetched: string; FetchError?: string; Token: boolean; TokenWhere: string;
  Bundle?: {
    Project: string; Ref: string; Commit: string; Message: string; Author: string; Plugin: string; Name: string; Version: string; Description: string; TeamTitle: string;
    CommittedAt: string; Layout: Layout; Skipped: number; Bytes: number; Counts: Record<string, number>;
  };
  Skills: FileView[]; Agents: FileView[]; Docs: FileView[]; Hooks: Hook[]; Servers: ServerView[]; Pending: string[]; SelfMCP: boolean;
};
type TestResult = { Checks: { What: string; Detail: string; OK: boolean; Ms: number }[]; Layout?: Layout; Counts?: Record<string, number> };

const MIN = 60e9;
const DEFAULT_MIN = 15;
const evNs = (e: Every | null | undefined) => (typeof e === "number" ? e : e?.Duration ?? 0);
const evOf = (orig: Every, ns: number): Every => (typeof orig === "number" ? ns : { Duration: ns });
const evText = (ns: number) => {
  const m = Math.round(ns / MIN);
  return m >= 60 && m % 60 === 0 ? `${m / 60} h` : `${m} min`;
};
/** Go zero times ("0001-01-01...") mean never. */
const when = (t?: string) => (!t || t.startsWith("0001") ? "never" : fmtDateTime(t));
const isDefault = (x: BrainServerSetting) => !x.disabled && !x.calls_per_minute && !x.max_concurrent && !(x.deny?.length);
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const CAP = 50;

function Field({ label, hint, children, wide, group }: { label: string; hint?: ReactNode; children: ReactNode; wide?: boolean; group?: boolean }) {
  const body = <><span>{label}</span>{children}{hint && <small>{hint}</small>}</>;
  if (group) return <div className={`set-f${wide ? " wide" : ""}`} role="group" aria-label={label}>{body}</div>;
  return <label className={`set-f${wide ? " wide" : ""}`}>{body}</label>;
}

async function putToken(token: string): Promise<{ Note: string }> {
  const r = await fetch("/api/brain/token", { method: "PUT", headers: { "Content-Type": "application/json", Accept: "application/json" }, body: JSON.stringify({ Token: token }) });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try { msg = (await r.json()).Error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(r.status, msg);
  }
  return r.json();
}

export function BrainTab({ v, ro, demo, save, reset }: { v: BrainSetting; ro: boolean; demo: boolean; save: (b: BrainSetting) => Promise<boolean>; reset: ReactNode }) {
  const qc = useQueryClient();
  const bq = useQuery({ queryKey: ["brain"], queryFn: ({ signal }) => api<BrainView>("/api/brain", signal), refetchInterval: 30_000 });
  const b = bq.data;
  const [d, setD] = useState<BrainSetting>(v);
  const [docsText, setDocsText] = useState((v.docs ?? []).join(", "));
  const [busy, setBusy] = useState(false);
  const [token, setToken] = useState("");
  const [tokMsg, setTokMsg] = useState<{ text: string; bad?: boolean } | null>(null);
  const [test, setTest] = useState<{ key: string; r: TestResult } | null>(null);
  const [testErr, setTestErr] = useState("");
  useEffect(() => { setD(v); setDocsText((v.docs ?? []).join(", ")); setTest(null); }, [v]);

  const set = (p: Partial<BrainSetting>) => setD({ ...d, ...p });
  const dirty = !same(d, v);
  useUnsaved("brain", dirty && !ro);
  const key = JSON.stringify([d, token]);
  const discard = () => { setD(v); setDocsText((v.docs ?? []).join(", ")); };
  const txt = (k: "gitlab_url" | "project" | "ref" | "plugin" | "ca_file", ph: string) => (
    <input className="inp sm mono" value={d[k]} placeholder={ph} disabled={ro} onChange={(e) => set({ [k]: e.target.value })} />
  );
  // A project URL pasted whole: split it into the base URL and group/name, as the server does on save.
  const splitURL = () => {
    const m = d.gitlab_url.trim().match(/^(https?:\/\/[^/]+)\/(.+?)(?:\.git)?\/*$/);
    if (m && !d.project.trim()) set({ gitlab_url: m[1], project: m[2] });
  };
  const ns = evNs(d.every);
  const everyOpts = [0, 5, 10, 30, 60].map((m) => m * MIN);
  if (!everyOpts.includes(ns)) everyOpts.push(ns);

  const runTest = async () => {
    setBusy(true); setTestErr(""); setTest(null);
    try {
      const r = await postJSON<TestResult>("/api/brain/test", { brain: d, token: token.trim() });
      setTest({ key, r });
    } catch (e) {
      setTestErr((e as Error).message);
    }
    setBusy(false);
  };
  const saveToken = async () => {
    setBusy(true); setTokMsg(null);
    try {
      const r = await putToken(token.trim());
      setTokMsg({ text: r.Note });
      setToken("");
      qc.invalidateQueries({ queryKey: ["brain"] });
    } catch (e) {
      setTokMsg({ text: (e as Error).message, bad: true });
    }
    setBusy(false);
  };
  const canTest = d.gitlab_url.trim() !== "" && d.project.trim() !== "";
  const tokenFromScreen = demo || !!b?.TokenWhere;
  // When the brain works, the form is rarely needed: fold it to one line. Unsaved edits keep it open.
  const [openForm, setOpenForm] = useState(false);
  const folded = !!b?.On && !openForm && !dirty && !test && !testErr;
  const where = [b?.Status.gitlab || d.gitlab_url, (b?.Status.project || d.project) && `${b?.Status.project || d.project} @ ${b?.Status.ref || d.ref || "main"}`].filter(Boolean).join(" · ");

  return (<>
    {b?.On && <BrainOn part="status" b={b} ro={ro} d={d} setServers={(servers) => set({ servers })} />}
    <section className="pn">
      <div className="ph"><h2>Connection</h2><div className="tools">{reset}{b && <span className={`tag ${b.On ? "ok" : "info"}`}>{b.On ? "on" : "off"}</span>}
        {b?.On && !dirty && <button type="button" className="btn xs" aria-expanded={!folded} onClick={() => { setOpenForm(folded); if (!folded) { setTest(null); setTestErr(""); } }}>{folded ? (ro ? "Show settings" : "Edit") : "Fold"}</button>}</div></div>
      {b && !b.On && <p className="note pad">Off. Enter the brain's GitLab project to give Ask SANset the team's skills, notes and MCP servers.</p>}
      {folded ? (
        <p className="br-fold">
          <span className="mono">{where || "set in config.yaml"}</span>
          <span className="muted">every {ns ? evText(ns) : `${DEFAULT_MIN} min`} · token {b?.Token ? "set" : "not set"} · Ask SANset {d.ask === false ? "does not use it" : "uses it"}{d.insecure_skip_verify ? " · certificate check skipped" : ""}</span>
        </p>
      ) : (<>
      <div className="set-form mdb-form">
        <Field label="GitLab URL" hint="paste the project URL and SANset splits it" wide>
          <input className="inp sm mono" value={d.gitlab_url} placeholder="https://gitlab.corp.local" disabled={ro} onChange={(e) => set({ gitlab_url: e.target.value })} onBlur={splitURL} />
        </Field>
        <Field label="Project" hint="group/name">{txt("project", "storage/brain-san")}</Field>
        <Field label="Branch" hint="default main">{txt("ref", "main")}</Field>
        <Field label="Plugin folder" hint="empty = found by .claude-plugin/plugin.json">{txt("plugin", "paas-brain-san")}</Field>
        <Field label="Notes folders" hint="empty = every Markdown file; e.g. knowledge, rules" wide>
          <textarea className="inp sm mono" rows={1} value={docsText} disabled={ro} placeholder="knowledge, rules"
            onChange={(e) => { setDocsText(e.target.value); set({ docs: e.target.value.split(/[,\n]/).map((x) => x.trim()).filter(Boolean) }); }} />
        </Field>
        <Field label="Token header" group>
          <div className="seg sm">{(["private-token", "bearer"] as const).map((h) => (
            <button key={h} type="button" disabled={ro} aria-pressed={(d.token_header || "private-token") === h} onClick={() => set({ token_header: h === "private-token" ? "" : h })}>{h}</button>))}
          </div>
        </Field>
        <Field label="CA file" hint="empty = system CAs">{txt("ca_file", "/etc/sanset/ca/ca.crt")}</Field>
        <Field label="Check every" hint="5 min minimum" group wide>
          <div className="seg sm">{everyOpts.map((o) => (
            <button key={o} type="button" disabled={ro} aria-pressed={ns === o} onClick={() => set({ every: evOf(d.every, o) })}>{o === 0 ? `Default (${DEFAULT_MIN} min)` : evText(o)}</button>))}
          </div>
        </Field>
        <label className="chk mdb-insecure br-ask">
          <button type="button" className="set-sw" role="switch" aria-checked={d.ask !== false} disabled={ro} onClick={() => set({ ask: d.ask === false ? null : false })}><i /></button>
          Ask SANset uses the brain
        </label>
        {(d.insecure_skip_verify || !ro) && (
          <label className="chk mdb-insecure">
            <button type="button" className="set-sw" role="switch" aria-checked={d.insecure_skip_verify} disabled={ro} onClick={() => set({ insecure_skip_verify: !d.insecure_skip_verify })}><i /></button>
            Skip certificate check{d.insecure_skip_verify && <span className="tag crit">lab only</span>}
          </label>)}
      </div>
      <div className="set-form mdb-form br-tok">
        <Field label="GitLab token" group wide hint="read-only: project access token, Reporter, read_api + read_repository">
          <div className="br-row">
            <span className={`tag ${b?.Token ? "ok" : "info"}`} title={b?.TokenWhere ? `Kept in the ${b.TokenWhere}` : "Set outside SANset (brain.token_file)"}>{b?.Token ? "set" : "not set"}</span>
            {b?.TokenWhere && <span className="muted">{b.TokenWhere}</span>}
            {!ro && <input className="inp sm" type="password" autoComplete="off" aria-label="GitLab token" placeholder={tokenFromScreen ? "new token" : "for the test only"} value={token} onChange={(e) => setToken(e.target.value)} />}
            {!ro && tokenFromScreen && <button type="button" className="btn sm" disabled={busy || !token.trim()} onClick={saveToken}>Save token</button>}
          </div>
        </Field>
        {!tokenFromScreen && b && <p className="note">Here the token is set outside SANset: put it in brain.token_file (the brain Secret). A token typed here is used for the test only.</p>}
        {tokMsg && <p className={tokMsg.bad ? "err" : "note"}>{tokMsg.text}</p>}
      </div>
      {!ro && (
        <div className="mdb-test">
          <button className="btn sm" disabled={busy || !canTest} onClick={runTest}>{busy ? "Testing…" : "Test"}</button>
          <span className="note">{canTest ? "Reads the branch and the repository once with the settings above. Nothing is saved." : "Enter the GitLab URL and the project first."}</span>
        </div>)}
      {testErr && <p className="err mdb-res">{testErr}</p>}
      {test && test.key === key && (
        <div className="fadein" aria-live="polite">
          <ul className="mdb-res br-res">
            {test.r.Checks.map((c, i) => (
              <li key={i} className={c.OK ? "ok" : "bad"}>
                <b className="mdb-mk" aria-hidden="true">{c.OK ? "✓" : "✕"}</b>
                <span className="mdb-w">{c.What}</span>
                <span>{c.Detail}{c.Ms ? <span className="muted"> · {num(c.Ms)} ms</span> : null}</span>
              </li>))}
          </ul>
          {test.r.Counts && <Counts c={test.r.Counts} />}
          {test.r.Layout && <LayoutView l={test.r.Layout} />}
        </div>)}
      {dirty && !ro && (
        <div className="set-bar" role="region" aria-label="Unsaved changes">
          <span>Brain changed</span>
          <button className="btn sm" disabled={busy} onClick={discard}>Discard</button>
          <button className="btn sm primary" disabled={busy} onClick={async () => { setBusy(true); await save(d); setBusy(false); }}>{busy ? "Saving…" : "Save"}</button>
        </div>)}
    </>)}
    </section>

    {bq.isError && <p className="err">The brain status is not available: {(bq.error as Error).message} <button type="button" className="btn xs" onClick={() => void bq.refetch()}>Retry</button></p>}
    {b?.On && <BrainOn part="rest" b={b} ro={ro} d={d} setServers={(servers) => set({ servers })} />}
  </>);
}

// "status" draws the Status card (shown first, above the form: is the brain working?); "rest" draws what it found.
function BrainOn({ b, ro, d, setServers, part }: { b: BrainView; ro: boolean; d: BrainSetting; setServers: (s: BrainServerSetting[]) => void; part: "status" | "rest" }) {
  const qc = useQueryClient();
  const [sync, setSync] = useState<{ text: string; bad?: boolean } | null>(null);
  const [syncing, setSyncing] = useState(false);
  const st = b.Status;
  const bu = b.Bundle;
  const doSync = async () => {
    setSyncing(true); setSync(null);
    try {
      const r = await postJSON<{ Note: string }>("/api/brain/sync", {});
      setSync({ text: r.Note });
      qc.invalidateQueries({ queryKey: ["brain"] });
    } catch (e) {
      setSync({ text: (e as Error).message, bad: true });
    }
    setSyncing(false);
  };
  const counts = { ...(bu?.Counts ?? {}), servers: b.Servers.length, hooks: b.Hooks.length };
  if (part === "status") return (
    <section className="pn">
      <div className="ph">
        <h2>Status{b.Demo && <span className="tag info set-t">demo: sample brain</span>}</h2>
        <div className="tools"><button className="btn xs" disabled={ro || syncing} onClick={doSync}>{syncing ? "Asking…" : "Sync now"}</button></div>
      </div>
      {sync && <p className={`${sync.bad ? "err" : "note"} br-pad`}>{sync.text}</p>}
      {st.error && <p className="err br-pad">{st.error}</p>}
      {b.FetchError && <p className="set-why br-pad">This SANset pod could not read the brain from the collector: {b.FetchError}</p>}
      <dl className="br-facts">
        <div><dt>Last check</dt><dd>{when(st.last_check)}</dd></div>
        <div><dt>Last success</dt><dd>{when(st.last_success)}</dd></div>
        <div><dt>Next check</dt><dd>{when(st.next_check)}</dd></div>
        <div><dt>GitLab use</dt><dd>{num(st.calls)} calls{st.bytes ? `, ${bytes(st.bytes)}` : ""}</dd></div>
      </dl>
      {bu ? (
        <p className="br-commit">
          <span className="mono" title={bu.Commit}>{bu.Commit.slice(0, 8)}</span>
          <b>{bu.Message || "no message"}</b>
          <span className="muted">{bu.Author}{bu.Author ? ", " : ""}{when(bu.CommittedAt)} · {bu.Project} @ {bu.Ref}</span>
        </p>
      ) : <p className="note br-pad">Nothing synced yet.</p>}
    </section>
  );
  return (<>
    {bu && (
      <section className="pn">
        <div className="ph"><h2>What SANset found{bu.Name && <span className="count">{bu.TeamTitle || bu.Name}{bu.Version ? ` ${bu.Version}` : ""}</span>}</h2></div>
        {bu.Description && <p className="note br-pad">{bu.Description}</p>}
        <Counts c={counts} />
        <LayoutView l={bu.Layout} />
        {b.Pending.length > 0 && <p className="br-warn br-pad">Servers still without an address or token: {b.Pending.join(", ")}</p>}
        <p className="note br-pad">{num(bu.Skipped)} files skipped (code, images and the like). {bytes(bu.Bytes) || "0 B"} kept.</p>
      </section>)}

    {bu && <Servers b={b} ro={ro} d={d} setServers={setServers} />}
    {bu && <Files title="Skills" items={b.Skills} empty="No skills." />}
    {bu && b.Agents.length > 0 && <Files title="Agents" items={b.Agents} empty="No agents." />}
    {bu && <Files title="Notes and rules" items={b.Docs} empty="No notes." />}

    {bu && (
      <section className="pn">
        <div className="ph"><h2>Hooks <span className="count">{b.Hooks.length}</span></h2></div>
        <p className="note br-pad">SANset never runs the brain's hooks. It applies the same read-only rule itself: write tools are never offered or called.</p>
        {b.Hooks.length > 0 && (
          <table className="br-tbl">
            <thead><tr><th>Event</th><th>Matcher</th><th>Command</th></tr></thead>
            <tbody>{b.Hooks.map((h, i) => <tr key={i}><td>{h.event}</td><td className="mono">{h.matcher || <span className="muted">any</span>}</td><td className="mono br-cmd">{h.command}</td></tr>)}</tbody>
          </table>)}
      </section>)}

    <SelfMCP on={b.SelfMCP} />
  </>);
}

function Counts({ c }: { c: Record<string, number> }) {
  const items: [string, number][] = [
    ["skills", c.skill ?? 0], ["agents", c.agent ?? 0], ["notes", (c.knowledge ?? 0) + (c.rules ?? 0)], ["MCP servers", c.servers ?? 0], ["hooks", c.hooks ?? 0],
  ];
  return <p className="mdb-sum">{items.map(([k, n]) => <span key={k}><b>{num(n)}</b> {k}</span>)}</p>;
}

function LayoutView({ l }: { l: Layout }) {
  const dirs = (x: string[] | null) => (x?.length ? x.join(", ") : <span className="muted">none</span>);
  const file = (x: string) => (x ? <span className="mono">{x}</span> : <span className="muted">none</span>);
  return (<>
    <table className="set-sys br-lay">
      <tbody>
        <tr><th>Plugin folder</th><td className="mono">{l.plugin || "repository root"}</td></tr>
        <tr><th>plugin.json</th><td>{file(l.plugin_json)}</td></tr>
        <tr><th>.mcp.json</th><td>{file(l.mcp_json)}</td></tr>
        <tr><th>hooks.json</th><td>{file(l.hooks_json)}</td></tr>
        {l.team_json && <tr><th>team.json</th><td>{file(l.team_json)}</td></tr>}
        <tr><th>Skill folders</th><td className="mono">{dirs(l.skill_dirs)}</td></tr>
        <tr><th>Agent folders</th><td className="mono">{dirs(l.agent_dirs)}</td></tr>
        <tr><th>Notes folders</th><td className="mono">{dirs(l.doc_dirs)}</td></tr>
      </tbody>
    </table>
    {(l.notes ?? []).map((n, i) => <p key={i} className="br-warn br-pad">{n}</p>)}
  </>);
}

/** The brain's MCP servers: SANset's decision on each, and its budget. Only values off the default go into the saved list. */
function Servers({ b, ro, d, setServers }: { b: BrainView; ro: boolean; d: BrainSetting; setServers: (s: BrainServerSetting[]) => void }) {
  const list = d.servers ?? [];
  const get = (name: string): BrainServerSetting => list.find((x) => x.name === name) ?? { name, disabled: false, calls_per_minute: 0, max_concurrent: 0, deny: [] };
  const upd = (name: string, p: Partial<BrainServerSetting>) => {
    const next = { ...get(name), ...p };
    const rest = list.filter((x) => x.name !== name);
    setServers(isDefault(next) ? rest : list.some((x) => x.name === name) ? list.map((x) => (x.name === name ? next : x)) : [...rest, next]);
  };
  const numIn = (name: string, k: "calls_per_minute" | "max_concurrent", max: number, ph: number, label: string) => (
    <input className="inp sm br-num" type="number" min={0} max={max} step={1} aria-label={`${label}, ${name}`} placeholder={String(ph)} disabled={ro}
      value={get(name)[k] || ""} onChange={(e) => upd(name, { [k]: Math.max(0, Math.min(max, Math.round(Number(e.target.value) || 0))) })} />
  );
  return (
    <section className="pn">
      <div className="ph"><h2>MCP servers <span className="count">{b.Servers.length}</span></h2></div>
      {b.Servers.length === 0 ? <p className="empty">The brain's .mcp.json lists no servers.</p> : (
        <table className="br-tbl">
          <thead>
            <tr><th style={{ width: 44 }}>On</th><th>Server</th><th>Address</th><th>Used by Ask</th>
              <th className="n" title="Calls a minute for the whole SANset, split over the api pods; empty = 30">Calls/min</th>
              <th className="n" title="Calls at the same time per api pod; empty = 2">At once</th>
              <th className="n" title="This pod's share of the calls a minute">This pod</th><th>Use</th></tr>
          </thead>
          <tbody>
            {b.Servers.map((s) => {
              const p = get(s.name);
              const x = s.stats;
              return (
                <tr key={s.name} className={p.disabled ? "off" : ""}>
                  <td><button className="set-sw" role="switch" aria-checked={!p.disabled} aria-label={`${p.disabled ? "Turn on" : "Turn off"} ${s.name}`} disabled={ro} onClick={() => upd(s.name, { disabled: !p.disabled })}><i /></button></td>
                  <td><b>{s.name}</b>{s.description && <div className="muted br-sub">{s.description}</div>}</td>
                  <td className="mono br-url" title={s.url}>{s.url || <span className="muted">{s.type}</span>}</td>
                  <td>{s.use ? <span className="tag ok">yes</span> : <span className="tag info" title={s.why}>no</span>}{!s.use && s.why && <div className="muted br-sub">{s.why}</div>}</td>
                  <td className="n">{numIn(s.name, "calls_per_minute", 120, s.policy.calls_per_minute || 30, "Calls per minute")}</td>
                  <td className="n">{numIn(s.name, "max_concurrent", 4, s.policy.max_concurrent || 2, "Most at once")}</td>
                  <td className="n">{s.per_minute}/min</td>
                  <td className="br-stats"><div>
                    {x ? (<>
                      <span>{num(x.Calls)} calls</span>
                      {x.Errors > 0 && <span className="tag crit">{num(x.Errors)} errors</span>}
                      {x.Refused > 0 && <span className="tag warn" title="Refused by SANset's budget for this server">{num(x.Refused)} refused</span>}
                      {x.BreakerOpen && <span className="tag crit">paused after errors</span>}
                      {x.LastError && <div className="muted br-sub" title={x.LastError}>last error: {x.LastError}</div>}
                    </>) : <span className="muted">not called</span>}
                  </div></td>
                </tr>);
            })}
          </tbody>
        </table>)}
      <p className="note pad">Server tokens stay on the api pods and are never shown. Only read-only tools are offered to Ask SANset. Empty numbers use the defaults (30 a minute, 2 at once).</p>
    </section>
  );
}

function Files({ title, items, empty }: { title: string; items: FileView[]; empty: string }) {
  const [all, setAll] = useState(false);
  const shown = all ? items : items.slice(0, CAP);
  return (
    <section className="pn">
      <div className="ph"><h2>{title} <span className="count">{items.length}</span></h2></div>
      {items.length === 0 ? <p className="empty">{empty}</p> : (
        <ul className="br-files">
          {shown.map((f) => <FileItem key={f.Path} f={f} />)}
        </ul>)}
      {!all && items.length > CAP && <p className="br-pad"><button className="more" onClick={() => setAll(true)}>Show all {items.length}</button></p>}
    </section>
  );
}

function FileItem({ f }: { f: FileView }) {
  const [open, setOpen] = useState(false);
  const q = useQuery({
    queryKey: ["brain-file", f.Path], enabled: open, staleTime: 60_000,
    queryFn: ({ signal }) => api<{ Path: string; Kind: string; Text: string }>(`/api/brain/file?path=${encodeURIComponent(f.Path)}`, signal),
  });
  return (
    <li>
      <details onToggle={(e) => setOpen((e.target as HTMLDetailsElement).open)}>
        <summary>
          <b>{f.Name || f.Path}</b>
          {f.Off && <span className="tag info set-t" title="The team switched this skill off for the model (disable-model-invocation): only people run it">people only</span>}
          {f.Description && <span className="muted"> {f.Description}</span>}
          {f.Name && <span className="mono br-path">{f.Path}</span>}
        </summary>
        {q.isPending && open && <span className="skel" style={{ height: 60 }} />}
        {q.isError && <p className="err">Could not read this file: {(q.error as Error).message} <button type="button" className="btn xs" onClick={() => void q.refetch()}>Retry</button></p>}
        {q.data && <pre className="br-text">{q.data.Text}</pre>}
      </details>
    </li>
  );
}

function SelfMCP({ on }: { on: boolean }) {
  const snippet = JSON.stringify({
    mcpServers: { sanset: { type: "http", url: `${window.location.origin}/mcp`, headers: { Authorization: "Bearer <token for brain-san>" } } },
  }, null, 2);
  return (
    <section className="pn">
      <div className="ph"><h2>Use SANset from the brain</h2></div>
      {on ? (<div className="br-pad">
        <p className="note">Add this to the brain's .mcp.json. Ask SANset skips it, since its own tools are already there.</p>
        <pre className="mdb-pre">{snippet}</pre>
      </div>) : <p className="note pad">Turn on SANset's MCP server (api.mcp.tokens_file) and add it to the brain's .mcp.json.</p>}
    </section>
  );
}
