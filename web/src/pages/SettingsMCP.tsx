import { useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, copyText, fmtDate, fmtDateTime, num } from "../api";
import { LoadingRows } from "../components/Status";

// Mirrors the views in internal/api/mcp.go (GET /api/mcp).
type Client = { Name: string; Hint: string; Created: string; By: string; Expires: string; Expired: boolean; From: "settings" | "file" };
type Tool = { Name: string; Title: string; Description: string; Group: string };
export type MCPView = {
  On: boolean; Managed: boolean; Where: string; Why: string; CanEdit: boolean; EditWhy: string; Demo: boolean;
  URL: string; Endpoint: string; Clients: Client[] | null;
  Tools: Tool[] | null; Prompts: { Name: string; Title: string; Description: string }[] | null;
  Resources: { URI: string; Title: string; Description: string }[] | null;
  Skills: { Name: string; Description: string; Args: string }[] | null; Agents: { Name: string; Description: string }[] | null;
  Calls?: { Client: string; Calls: number; Last: string }[] | null;
};
type Msg = { text: string; bad?: boolean } | null;

const NAME_RE = /^[A-Za-z0-9._-]{1,40}$/;
const DAYS: [number, string][] = [[0, "Never"], [30, "30 days"], [90, "90 days"], [365, "365 days"]];
const PLUGIN_FILE = "sanset-claude-plugin.zip";
/** Go zero times mean never. */
const isSet = (t?: string) => !!t && !t.startsWith("0001");

async function call(method: string, path: string, body?: unknown): Promise<Response> {
  const r = await fetch(path, {
    method, headers: { Accept: "application/json, application/zip", ...(body !== undefined ? { "Content-Type": "application/json" } : {}) },
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try { const j = await r.json(); msg = j.Error ?? j.error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(r.status, msg);
  }
  return r;
}
const callJSON = async <T,>(method: string, path: string, body?: unknown) => (await call(method, path, body)).json() as Promise<T>;

/** The plugin zip with the URL (and the token, if given) filled in. The token goes in the POST body only. */
async function downloadPlugin(url: string, token?: string, client?: string) {
  const r = await call("POST", "/api/mcp/plugin", { URL: url, ...(token ? { Token: token, Client: client } : {}) });
  const href = URL.createObjectURL(await r.blob());
  const a = document.createElement("a");
  a.href = href; a.download = PLUGIN_FILE;
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(href), 1000);
}

export function MCPTab({ ro, demo }: { ro: boolean; demo: boolean }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["mcp"], queryFn: ({ signal }) => api<MCPView>("/api/mcp", signal), refetchInterval: 60_000 });
  const m = q.data;
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<Msg>(null);

  if (q.isPending) return <section className="pn"><LoadingRows what="the MCP server" rows={3} /></section>;
  if (q.isError || !m) return <p className="err">The MCP server status is not available: {(q.error as Error)?.message} <button type="button" className="btn xs" onClick={() => void q.refetch()}>Retry</button></p>;

  const canEdit = m.CanEdit && !ro;
  const base = m.URL || window.location.origin;
  const endpoint = m.Endpoint || `${base}/mcp`;
  const toggle = async () => {
    setBusy(true); setMsg(null);
    try {
      const v = await callJSON<MCPView>("PUT", "/api/mcp/on", { On: !m.On });
      qc.setQueryData(["mcp"], v);
    } catch (e) { setMsg({ text: (e as Error).message, bad: true }); }
    setBusy(false);
  };

  return (<>
    <section className="pn">
      <div className="ph">
        <h2>MCP server{(m.Demo || demo) && <span className="tag info set-t">demo</span>}</h2>
      </div>
      <div className="mcp-head">
        <label className="mcp-on" title={!m.CanEdit ? m.EditWhy : undefined}>
          <button type="button" className="set-sw" role="switch" aria-checked={m.On} aria-label="MCP server on" disabled={!canEdit || busy} onClick={toggle}><i /></button>
          <b>{m.On ? "On" : "Off"}</b>
        </label>
        <span className="muted">{m.On ? "Claude Code can read SANset with a token." : "Turn on to let Claude Code read SANset."}</span>
        <span className="mcp-url"><span className="mono">{endpoint}</span><Copy text={endpoint} /></span>
      </div>
      {msg && <p className={`${msg.bad ? "err" : "note"} br-pad`}>{msg.text}</p>}
    </section>
    <Clients m={m} canEdit={canEdit} endpoint={endpoint} base={base} />
    <Plugin m={m} base={base} />
    <Gives m={m} />
  </>);
}

function Copy({ text, label = "Copy" }: { text: string; label?: string }) {
  const [done, setDone] = useState<boolean | null>(null);
  return (
    <button type="button" className="btn xs" onClick={async () => { setDone(await copyText(text)); setTimeout(() => setDone(null), 1500); }}>
      {done === null ? label : done ? "Copied" : "Could not copy"}
    </button>
  );
}

function Clients({ m, canEdit, endpoint, base }: { m: MCPView; canEdit: boolean; endpoint: string; base: string }) {
  const qc = useQueryClient();
  const clients = m.Clients ?? [];
  const calls = new Map((m.Calls ?? []).map((c) => [c.Client, c]));
  const [name, setName] = useState("");
  const [days, setDays] = useState(90);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<Msg>(null);
  const [made, setMade] = useState<{ token: string; name: string } | null>(null);
  const nameOK = NAME_RE.test(name);
  const taken = clients.some((c) => c.Name === name);

  const create = async () => {
    setBusy(true); setMsg(null);
    try {
      const r = await callJSON<{ Token: string; Client: Client; Note: string }>("POST", "/api/mcp/tokens", { Name: name, Days: days });
      setMade({ token: r.Token, name: r.Client?.Name || name });
      setName("");
      if (r.Note) setMsg({ text: r.Note });
      qc.invalidateQueries({ queryKey: ["mcp"] });
    } catch (e) { setMsg({ text: (e as Error).message, bad: true }); }
    setBusy(false);
  };
  const revoke = async (n: string) => {
    if (!window.confirm(`Revoke the token of ${n}? Its Claude Code stops working with SANset.`)) return;
    setBusy(true); setMsg(null);
    try {
      const r = await callJSON<{ Note: string }>("DELETE", `/api/mcp/tokens/${encodeURIComponent(n)}`);
      setMsg({ text: r.Note || `${n} revoked.` });
      qc.invalidateQueries({ queryKey: ["mcp"] });
    } catch (e) { setMsg({ text: (e as Error).message, bad: true }); }
    setBusy(false);
  };
  const dl = async (token?: string, client?: string) => {
    setMsg(null);
    try { await downloadPlugin(base, token, client); } catch (e) { setMsg({ text: (e as Error).message, bad: true }); }
  };

  return (
    <section className="pn">
      <div className="ph"><h2>Clients <span className="count">{clients.length}</span></h2>{m.Where && <div className="tools"><span className="muted mcp-where">{m.Where}</span></div>}</div>
      {!m.Managed && <p className="set-why mcp-why">{m.Why ? `${m.Why} ` : ""}Tokens come from the config file (api.mcp.tokens_file).</p>}
      {clients.length === 0 ? <p className="empty">No clients yet.</p> : (
        <table className="br-tbl mcp-tbl">
          <thead><tr><th>Name</th><th>Token</th><th>Created</th><th>Expires</th><th>From</th>{m.Calls && <th className="n">Calls</th>}<th /></tr></thead>
          <tbody>{clients.map((c) => {
            const k = calls.get(c.Name);
            return (
              <tr key={c.Name} className={c.Expired ? "off" : ""}>
                <td><b>{c.Name}</b></td>
                <td className="mono">…{c.Hint}</td>
                <td>{isSet(c.Created) ? fmtDate(c.Created) : <span className="muted">unknown</span>}{c.By && <span className="muted"> · {c.By}</span>}</td>
                <td>{c.Expired ? <span className="mcp-exp">expired</span> : isSet(c.Expires) ? fmtDate(c.Expires) : <span className="muted">never</span>}</td>
                <td>{c.From === "file" ? "config file" : "Settings"}</td>
                {m.Calls && <td className="n" title={k && isSet(k.Last) ? `last ${fmtDateTime(k.Last)}` : undefined}>{k ? num(k.Calls) : 0}</td>}
                <td className="n">{c.From === "settings" && canEdit && <button type="button" className="btn xs danger" disabled={busy} onClick={() => revoke(c.Name)}>Revoke</button>}</td>
              </tr>);
          })}</tbody>
        </table>)}
      {m.Managed && canEdit && (
        <div className="mcp-new">
          <input className={`inp sm${name && !nameOK ? " bad" : ""}`} aria-label="Client name" placeholder="client name, e.g. gilad-laptop" maxLength={40} value={name} onChange={(e) => setName(e.target.value)} />
          <select className="sel inp sm" aria-label="Expires" value={days} onChange={(e) => setDays(Number(e.target.value))}>
            {DAYS.map(([d, l]) => <option key={d} value={d}>{d ? `Expires in ${l}` : "Never expires"}</option>)}
          </select>
          <button type="button" className="btn sm primary" disabled={busy || !nameOK || taken} onClick={create}>{busy ? "Creating…" : "New token"}</button>
          {name && !nameOK && <span className="note">Letters, digits, - _ . only, up to 40.</span>}
          {taken && <span className="note">That name is taken.</span>}
        </div>)}
      {msg && <p className={`${msg.bad ? "err" : "note"} br-pad`}>{msg.text}</p>}
      {made && (
        <div className="mcp-once fadein" role="region" aria-label="New token">
          <div className="mcp-tok"><code className="mono">{made.token}</code><Copy text={made.token} /></div>
          <p className="mcp-warn">Shown once. SANset keeps only a hash.</p>
          <div className="mcp-acts">
            <button type="button" className="btn sm" onClick={() => dl(made.token, made.name)}>Download plugin with this token</button>
            <Copy label="Copy claude mcp add command" text={`claude mcp add --transport http sanset ${endpoint} --header "Authorization: Bearer ${made.token}"`} />
            <button type="button" className="btn sm" onClick={() => setMade(null)}>Done</button>
          </div>
        </div>)}
    </section>
  );
}

function Plugin({ m, base }: { m: MCPView; base: string }) {
  const [err, setErr] = useState("");
  const skills = m.Skills ?? [];
  const agents = m.Agents ?? [];
  return (
    <section className="pn">
      <div className="ph"><h2>Claude Code plugin</h2>
        <div className="tools"><button type="button" className="btn xs" onClick={async () => { setErr(""); try { await downloadPlugin(base); } catch (e) { setErr((e as Error).message); } }}>Download plugin (token from SANSET_MCP_TOKEN)</button></div>
      </div>
      <p className="note br-pad">SANset's MCP server plus skills and agents, as one plugin.</p>
      {err && <p className="err br-pad">{err}</p>}
      <pre className="mdb-pre mcp-pre">{"claude plugin marketplace add ./sanset-claude-plugin\nclaude plugin install sanset@sanset-local"}</pre>
      <p className="note br-pad">For the team brain: copy the sanset/ folder into the brain repo and add it to its marketplace.json (README inside the zip says how).</p>
      <div className="mcp-two">
        <div>
          <h3>Skills <span className="count">{skills.length}</span></h3>
          {skills.length === 0 ? <p className="note">None.</p> : (
            <ul className="mcp-list">{skills.map((s) => (
              <li key={s.Name}><span className="mono">/sanset:{s.Name}{s.Args ? ` ${s.Args}` : ""}</span><span className="muted mcp-d" title={s.Description}>{s.Description}</span></li>))}
            </ul>)}
        </div>
        <div>
          <h3>Agents <span className="count">{agents.length}</span></h3>
          {agents.length === 0 ? <p className="note">None.</p> : (
            <ul className="mcp-list">{agents.map((a) => (
              <li key={a.Name}><span className="mono">{a.Name}</span><span className="muted mcp-d" title={a.Description}>{a.Description}</span></li>))}
            </ul>)}
        </div>
      </div>
    </section>
  );
}

function Gives({ m }: { m: MCPView }) {
  const [f, setF] = useState("");
  const tools = m.Tools ?? [];
  const prompts = m.Prompts ?? [];
  const resources = m.Resources ?? [];
  const groups = useMemo(() => {
    const k = f.trim().toLowerCase();
    const by = new Map<string, Tool[]>();
    for (const t of tools) {
      if (k && !`${t.Name} ${t.Title} ${t.Description} ${t.Group}`.toLowerCase().includes(k)) continue;
      const g = t.Group || "Other";
      by.set(g, [...(by.get(g) ?? []), t]);
    }
    return [...by.entries()];
  }, [tools, f]);
  const plural = (n: number, w: string) => `${num(n)} ${w}${n === 1 ? "" : "s"}`;
  return (
    <section className="pn">
      <div className="ph"><h2>What the MCP gives <span className="count">{plural(tools.length, "tool")}, {plural(prompts.length, "prompt")}, {plural(resources.length, "resource")}</span></h2>
        <div className="tools"><input className="inp sm search" type="search" aria-label="Filter tools" placeholder="Filter tools" value={f} onChange={(e) => setF(e.target.value)} /></div>
      </div>
      <div className="mcp-gives">
        {groups.length === 0 && <p className="note">{tools.length ? "No tool matches." : "No tools."}</p>}
        {groups.map(([g, ts]) => (
          <details key={g} open={!!f.trim()}>
            <summary><b>{g}</b> <span className="count">{ts.length}</span></summary>
            <ul className="mcp-list">{ts.map((t) => (
              <li key={t.Name}><span className="mono">{t.Name}</span><span>{t.Title}</span><span className="muted mcp-d" title={t.Description}>{t.Description}</span></li>))}
            </ul>
          </details>))}
        {prompts.length > 0 && (<>
          <h3>Prompts <span className="count">{prompts.length}</span></h3>
          <ul className="mcp-list">{prompts.map((p) => (
            <li key={p.Name}><span className="mono">/mcp__plugin_sanset_sanset__{p.Name}</span><span>{p.Title}</span><span className="muted mcp-d" title={p.Description}>{p.Description}</span></li>))}
          </ul>
        </>)}
        {resources.length > 0 && (<>
          <h3>Resources <span className="count">{resources.length}</span></h3>
          <ul className="mcp-list">{resources.map((r) => (
            <li key={r.URI}><span className="mono">{r.URI}</span><span>{r.Title}</span><span className="muted mcp-d" title={r.Description}>{r.Description}</span></li>))}
          </ul>
        </>)}
      </div>
    </section>
  );
}
