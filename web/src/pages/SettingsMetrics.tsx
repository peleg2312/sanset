import { useEffect, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, ApiError, bytes, num } from "../api";

// Mirrors config.MetricsDB and internal/api/settings_metrics.go.
export type MetricsDB = {
  mode: "" | "builtin" | "external";
  replicas: number; retention: string; dedup: string; min_free_disk: string; disk_size: string; storage_class: string;
  write_urls: string[]; read_url: string; username: string; password_key: string; bearer_token_key: string; ca_file: string; insecure_skip_verify: boolean;
  release: string; namespace: string;
};
export type MetricsView = { deployed: MetricsDB; plan: MetricsDB | null; applied: boolean; values: string; command: string };
type Check = { what: string; url: string; ok: boolean; status: number; ms: number; detail: string };
type Copy = { name: string; data_bytes: number | null; free_bytes: number | null; series: number | null; rows_per_s: number | null };

const BUILTIN: Partial<MetricsDB> = { replicas: 2, retention: "1y", dedup: "1m", min_free_disk: "60GB", disk_size: "300Gi" };
const EMPTY: MetricsDB = {
  mode: "builtin", replicas: 2, retention: "1y", dedup: "1m", min_free_disk: "60GB", disk_size: "300Gi", storage_class: "",
  write_urls: [], read_url: "", username: "", password_key: "", bearer_token_key: "", ca_file: "", insecure_skip_verify: false, release: "", namespace: "",
};

function startFrom(v: MetricsView): MetricsDB {
  const d = v.plan ?? v.deployed;
  const m = { ...EMPTY, ...d, write_urls: [...(d.write_urls ?? [])] };
  if (!m.mode) {
    // Not set by the chart yet: start from the chart's built-in defaults, not empty boxes.
    m.mode = "builtin";
    for (const [k, x] of Object.entries(BUILTIN)) if (!m[k as keyof MetricsDB]) Object.assign(m, { [k]: x });
  }
  return m;
}

/** Only the fields that matter for the chosen mode, as the server keeps them. */
function strip(m: MetricsDB): Partial<MetricsDB> {
  if (m.mode === "builtin") {
    const { mode, replicas, retention, dedup, min_free_disk, disk_size, storage_class } = m;
    return { mode, replicas, retention, dedup, min_free_disk, disk_size, storage_class };
  }
  const { mode, write_urls, read_url, username, password_key, bearer_token_key, ca_file, insecure_skip_verify } = m;
  return { mode, write_urls: write_urls.map((u) => u.trim()).filter(Boolean), read_url: read_url.trim().replace(/\/+$/, ""), username, password_key, bearer_token_key, ca_file, insecure_skip_verify };
}

/** "2 × 300Gi = 600Gi": the disk the plan asks for in all, when the size parses. */
function footprint(m: MetricsDB): string {
  const r = /^(\d+(?:\.\d+)?)\s*([KMGTP]i?B?|B)?$/i.exec(m.disk_size.trim());
  if (!r) return `${m.replicas} × ${m.disk_size || "?"} disk`;
  const n = Number(r[1]) * m.replicas;
  return `${m.replicas} × ${m.disk_size} = ${Number.isInteger(n) ? n : n.toFixed(1)}${r[2] ?? ""} disk`;
}

function Field({ label, hint, children, wide, group }: { label: string; hint?: ReactNode; children: ReactNode; wide?: boolean; group?: boolean }) {
  const body = <><span>{label}</span>{children}{hint && <small>{hint}</small>}</>;
  // A group of buttons is not one labelled control: name the group instead.
  if (group) return <div className={`set-f${wide ? " wide" : ""}`} role="group" aria-label={label}>{body}</div>;
  return <label className={`set-f${wide ? " wide" : ""}`}>{body}</label>;
}

function copyText(t: string, done: () => void) {
  navigator.clipboard?.writeText(t).then(done, done);
}

export function MetricsTab({ v, ro, demo, save, reset }: { v: MetricsView; ro: boolean; demo: boolean; save: (m: Partial<MetricsDB>) => Promise<boolean>; reset: ReactNode }) {
  const [m, setM] = useState<MetricsDB>(() => startFrom(v));
  const [auth, setAuth] = useState<"none" | "basic" | "bearer">(() => (startFrom(v).bearer_token_key ? "bearer" : startFrom(v).username ? "basic" : "none"));
  const [secret, setSecret] = useState("");
  const [busy, setBusy] = useState(false);
  const [checks, setChecks] = useState<{ checks: Check[]; notes: string[] } | null>(null);
  const [testErr, setTestErr] = useState("");
  const [copied, setCopied] = useState("");
  useEffect(() => { setM(startFrom(v)); }, [v]);
  const saved = startFrom(v);
  const withAuth = (x: MetricsDB): MetricsDB => ({
    ...x,
    username: auth === "basic" ? x.username : "",
    password_key: auth === "basic" ? x.password_key : "",
    bearer_token_key: auth === "bearer" ? x.bearer_token_key : "",
  });
  const dirty = JSON.stringify(strip(withAuth(m))) !== JSON.stringify(strip(saved));
  const set = (p: Partial<MetricsDB>) => { setM({ ...m, ...p }); setChecks(null); };
  const dep = v.deployed;

  const test = async () => {
    setBusy(true); setTestErr(""); setChecks(null);
    try {
      const r = await fetch("/api/settings/metrics/test", {
        method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({ plan: strip(withAuth(m)), password: auth === "basic" ? secret : "", token: auth === "bearer" ? secret : "" }),
      });
      const j = await r.json();
      if (!r.ok) throw new ApiError(r.status, j.Error ?? `HTTP ${r.status}`);
      setChecks(j);
    } catch (e) {
      setTestErr((e as Error).message);
    }
    setBusy(false);
  };
  const doSave = async () => {
    setBusy(true);
    await save(strip(withAuth(m)));
    setBusy(false);
  };

  return (
    <>
      {dep.mode && <Running dep={dep} applied={v.applied} hasPlan={!!v.plan} />}

      <section className="pn">
        <div className="ph">
          <h2>{dep.mode ? "Plan a change" : "Metrics database"}</h2>
          <div className="tools">{reset}{(dep.mode || v.plan) && <span className="note" title="Changes which pods run and vmagent's flags">Applies with helm upgrade</span>}</div>
        </div>
        {/* Nothing set by the chart: one line here, not a near-empty panel of its own. */}
        {!dep.mode && (
          <p className="mdb-now">
            <span className="tag info">Now</span>
            {/* One span, so the flex gap does not split the sentence from its full stop. */}
            <span>Not set by the Helm chart{demo ? " in this demo" : ""}. SANset reads metrics from {dep.read_url ? <span className="mono">{dep.read_url}</span> : <b className="crit">nowhere</b>}.</span>
          </p>
        )}
        <div className="mdb-mode">
          <div className="seg" role="radiogroup" aria-label="Where metrics are kept">
            <button role="radio" aria-pressed={m.mode === "builtin"} aria-checked={m.mode === "builtin"} disabled={ro} onClick={() => set({ mode: "builtin", ...(m.retention ? {} : BUILTIN) })}>Built-in</button>
            <button role="radio" aria-pressed={m.mode === "external"} aria-checked={m.mode === "external"} disabled={ro} onClick={() => set({ mode: "external", write_urls: m.write_urls.length ? m.write_urls : [""] })}>External</button>
          </div>
          <span className="note">{m.mode === "builtin"
            ? "VictoriaMetrics on the SANset nodes, one copy per node; vmagent writes to each."
            : "Your own VictoriaMetrics; vmagent queues on disk and writes to each URL."}</span>
        </div>

        {m.mode === "builtin" ? (<>
          <div key="b" className="set-form mdb-form mdb-b fadein">
            <Field label="Copies" hint="each on its own node" group><div className="seg sm">{[1, 2, 3].map((n) => <button key={n} type="button" disabled={ro} aria-pressed={m.replicas === n} onClick={() => set({ replicas: n })}>{n}</button>)}</div>
            </Field>
            <Field label="Keep data for" hint="e.g. 1y, 180d, 26w">
              <input className="inp sm" value={m.retention} disabled={ro} onChange={(e) => set({ retention: e.target.value.trim() })} />
            </Field>
            <Field label="Disk per copy" hint="volume size, e.g. 300Gi">
              <input className="inp sm" value={m.disk_size} disabled={ro} onChange={(e) => set({ disk_size: e.target.value.trim() })} />
            </Field>
            <Field label="Min free disk" hint="writes pause below it">
              <input className="inp sm" value={m.min_free_disk} disabled={ro} onChange={(e) => set({ min_free_disk: e.target.value.trim() })} />
            </Field>
            <Field label="Dedup" hint="same as the scrape interval">
              <input className="inp sm" value={m.dedup} disabled={ro} onChange={(e) => set({ dedup: e.target.value.trim() })} />
            </Field>
          </div>
          <p className="mdb-sum" aria-live="polite">
            <span className="muted">In all</span>
            <b>{footprint(m)}</b>
            <span>{m.replicas === 1 ? "no second copy if a node fails" : `${m.replicas} nodes each hold all the data`}</span>
            <span>keeps {m.retention || "?"}</span>
          </p>
        </>) : (
          <div key="x" className="set-form mdb-form fadein">
            <Field label="Write URLs" hint="remote write, one per copy you keep, e.g. https://vm01.corp.local:8428/api/v1/write" wide>
              <div className="mdb-urls">
                {m.write_urls.map((u, i) => (
                  <span key={i} className="mdb-url">
                    <input className="inp sm mono" value={u} disabled={ro} placeholder="https://vm01.corp.local:8428/api/v1/write" aria-label={`Write URL ${i + 1}`}
                      onChange={(e) => set({ write_urls: m.write_urls.map((x, j) => (j === i ? e.target.value : x)) })} />
                    {!ro && m.write_urls.length > 1 && <button type="button" className="btn xs" aria-label="Remove URL" onClick={() => set({ write_urls: m.write_urls.filter((_, j) => j !== i) })}>✕</button>}
                  </span>
                ))}
                {!ro && <button type="button" className="more" onClick={() => set({ write_urls: [...m.write_urls, ""] })}>+ Another copy</button>}
              </div>
            </Field>
            <Field label="Read URL" hint="Prometheus query API base, no path" wide>
              <input className="inp sm mono" value={m.read_url} disabled={ro} placeholder="https://vm01.corp.local:8428" onChange={(e) => set({ read_url: e.target.value })} />
            </Field>
            <Field label="Sign-in" wide group><div className="seg sm">
                {([["none", "None"], ["basic", "Username and password"], ["bearer", "Bearer token"]] as const).map(([k, l]) => (
                  <button key={k} type="button" disabled={ro} aria-pressed={auth === k} onClick={() => { setAuth(k); setSecret(""); setChecks(null); }}>{l}</button>
                ))}
              </div>
            </Field>
            {auth === "basic" && <Field label="Username"><input className="inp sm" value={m.username} disabled={ro} onChange={(e) => set({ username: e.target.value.trim() })} /></Field>}
            {auth !== "none" && (
              <Field label={auth === "basic" ? "Password: Secret key" : "Token: Secret key"} hint="key in the SANset credentials Secret">
                <input className="inp sm mono" value={auth === "basic" ? m.password_key : m.bearer_token_key} disabled={ro} placeholder={auth === "basic" ? "vm-password" : "vm-token"}
                  onChange={(e) => set(auth === "basic" ? { password_key: e.target.value.trim() } : { bearer_token_key: e.target.value.trim() })} />
              </Field>
            )}
            {auth !== "none" && !ro && (
              <Field label={auth === "basic" ? "Password, for the test only" : "Token, for the test only"} hint="not saved; leave empty if the key is already in the Secret">
                <input className="inp sm" type="password" autoComplete="off" value={secret} onChange={(e) => { setSecret(e.target.value); setChecks(null); }} />
              </Field>
            )}
            <Field label="CA file" hint="file name in the CA Secret, e.g. ca.crt; empty = system CAs">
              <input className="inp sm mono" value={m.ca_file} disabled={ro} placeholder="ca.crt" onChange={(e) => set({ ca_file: e.target.value.trim() })} />
            </Field>
            <label className="chk mdb-insecure">
              <button type="button" className="set-sw" role="switch" aria-checked={m.insecure_skip_verify} disabled={ro} onClick={() => set({ insecure_skip_verify: !m.insecure_skip_verify })}><i /></button>
              Skip certificate check
              {m.insecure_skip_verify ? <span className="tag crit">anyone on the path can read and change the metrics: lab only</span> : <span className="muted">off: certificates are checked</span>}
            </label>
          </div>
        )}

        {m.mode === "external" && !ro && (
          <div className="mdb-test">
            <button className="btn sm" disabled={busy || m.write_urls.every((u) => !u.trim()) || !m.read_url.trim()} onClick={test}>{busy && !checks ? "Testing…" : "Test connection"}</button>
            <span className="note">From this api pod: an empty write to each URL (stores nothing) and one query.</span>
          </div>
        )}
        {testErr && <p className="err mdb-res">{testErr}</p>}
        {checks && (
          <ul className="mdb-res fadein" aria-live="polite">
            {checks.checks.map((c, i) => (
              <li key={i} className={c.ok ? "ok" : c.detail.startsWith("not tested") ? "" : "bad"}>
                <b className="mdb-mk" aria-hidden="true">{c.ok ? "✓" : c.detail.startsWith("not tested") ? "–" : "✕"}</b>
                <span className="mdb-w">{c.what === "write" ? "Write" : "Read"}</span>
                <span className="mono mdb-u">{c.url}</span>
                <span>{c.detail}{c.ms ? <span className="muted"> · {c.ms} ms</span> : null}</span>
              </li>
            ))}
            {checks.notes.map((n, i) => <li key={`n${i}`} className="note">{n}</li>)}
          </ul>
        )}
        {dirty && !ro && (
          <div className="set-bar" role="region" aria-label="Unsaved changes">
            <span>Metrics database changed</span>
            <button className="btn sm" disabled={busy} onClick={() => { setM(saved); setChecks(null); }}>Discard</button>
            <button className="btn sm primary" disabled={busy} onClick={doSave}>{busy ? "Saving…" : "Save plan"}</button>
          </div>
        )}
      </section>

      {v.plan && !v.applied && <Apply v={v} copied={copied} setCopied={setCopied} />}
      {/* Nothing planned yet: show the three steps up front, so the screen says where this goes. */}
      {!v.plan && !dep.mode && (
        <section className="pn" aria-labelledby="mdb-how">
          <div className="ph"><h2 id="mdb-how">How a plan applies</h2></div>
          <ol className="mdb-how">
            <li><b>Save the plan</b><span>Nothing changes yet. SANset keeps it here.</span></li>
            <li><b>Copy the Helm values</b><span>This page shows them as <span className="mono">metrics-db.yaml</span>.</span></li>
            <li><b>Run helm upgrade</b><span>Pods restart one at a time; vmagent keeps its disk queue, so no samples are lost.</span></li>
          </ol>
        </section>
      )}
    </>
  );
}

function Running({ dep, applied, hasPlan }: { dep: MetricsDB; applied: boolean; hasPlan: boolean }) {
  const stats = useQuery({
    queryKey: ["metrics-db-stats"], enabled: dep.mode === "builtin", refetchInterval: 60_000,
    queryFn: ({ signal }) => api<{ copies: Copy[]; error?: string; sample?: boolean }>("/api/settings/metrics/stats", signal),
  });
  const auth = dep.bearer_token_key ? `bearer token (Secret key ${dep.bearer_token_key})` : dep.username ? `${dep.username}, password in Secret key ${dep.password_key || "?"}` : "none";
  return (
    <section className="pn">
      <div className="ph">
        <h2>Running now</h2>
        <div className="tools">
          {hasPlan && (applied ? <span className="tag ok">Your plan is running</span> : <span className="tag warn">A saved plan waits for helm upgrade</span>)}
        </div>
      </div>
      {dep.mode === "builtin" && (
        <>
          <p className="mdb-facts">
            <b>Built-in VictoriaMetrics</b><span>{dep.replicas} cop{dep.replicas === 1 ? "y" : "ies"}</span><span>keeps {dep.retention}</span>
            {dep.disk_size && <span>{dep.disk_size} disk each</span>}{dep.min_free_disk && <span>stops writes under {dep.min_free_disk} free</span>}{dep.dedup && <span>dedup {dep.dedup}</span>}
          </p>
          <div className="mdb-copies">
            {stats.isPending && <span className="skel" style={{ height: 44 }} />}
            {stats.data?.copies.map((c) => {
              const used = c.data_bytes ?? 0, free = c.free_bytes ?? 0, tot = used + free;
              const pct = tot ? (used / tot) * 100 : 0;
              return (
                <div key={c.name} className="mdb-copy fadein">
                  <span className="mono">{c.name}</span>
                  <span className="mdb-bar" title={`${pct.toFixed(0)}% of the volume`}><i className={pct > 85 ? "crit" : pct > 70 ? "warn" : ""} style={{ width: `${Math.max(2, pct)}%` }} /></span>
                  <span><b>{c.data_bytes != null ? bytes(c.data_bytes) : "?"}</b> used, {c.free_bytes != null ? bytes(c.free_bytes) : "?"} free</span>
                  <span className="muted">{c.series != null ? `${num(Math.round(c.series))} series` : ""}{c.rows_per_s != null ? ` · ${num(Math.round(c.rows_per_s))} samples/s` : ""}</span>
                </div>
              );
            })}
            {stats.data && stats.data.copies.length === 0 && <p className="note">No disk figures yet{stats.data.error ? `: ${stats.data.error}` : ": vmagent has not scraped VictoriaMetrics yet."}</p>}
            {stats.data?.sample && <p className="note">Demo: sample figures.</p>}
          </div>
        </>
      )}
      {dep.mode === "external" && (
        <table className="set-sys">
          <tbody>
            <tr><th scope="row">External</th><td>Write to</td><td className="mono">{dep.write_urls.join(", ")}</td></tr>
            <tr><th /><td>Read from</td><td className="mono">{dep.read_url}</td></tr>
            <tr><th /><td>Sign-in</td><td>{auth}</td></tr>
            <tr><th /><td>Certificates</td><td>{dep.insecure_skip_verify ? <span className="tag crit">not checked</span> : dep.ca_file ? `checked with ${dep.ca_file}` : "checked with system CAs"}</td></tr>
          </tbody>
        </table>
      )}
    </section>
  );
}

function Apply({ v, copied, setCopied }: { v: MetricsView; copied: string; setCopied: (s: string) => void }) {
  const toExt = v.plan?.mode === "external" && v.deployed.mode === "builtin";
  const toBuiltin = v.plan?.mode === "builtin" && v.deployed.mode === "external";
  return (
    <section className="pn mdb-apply fadein">
      <div className="ph"><h2>Apply the plan</h2><span className="tag warn">needs helm upgrade</span></div>
      <div className="pb">
        <p className="mdb-p">This changes which pods run and vmagent's settings, so it applies with a Helm upgrade. Pods restart one at a time; vmagent keeps its disk queue, so no samples are lost.</p>
        <ol className="mdb-steps">
          <li>
            Save these values as <span className="mono">metrics-db.yaml</span>
            <button className="btn xs" onClick={() => copyText(v.values, () => { setCopied("v"); setTimeout(() => setCopied(""), 1500); })}>{copied === "v" ? "Copied" : "Copy"}</button>
            <pre className="mdb-pre">{v.values}</pre>
          </li>
          {v.plan?.mode === "external" && (v.plan.password_key || v.plan.bearer_token_key) && (
            <li>Put the {v.plan.password_key ? "password" : "token"} in the SANset credentials Secret under the key <span className="mono">{v.plan.password_key || v.plan.bearer_token_key}</span>{v.plan.ca_file && <>, and the CA as <span className="mono">{v.plan.ca_file}</span> in the CA Secret</>}.</li>
          )}
          <li>
            Run it from the bundle folder
            <button className="btn xs" onClick={() => copyText(v.command, () => { setCopied("c"); setTimeout(() => setCopied(""), 1500); })}>{copied === "c" ? "Copied" : "Copy"}</button>
            <pre className="mdb-pre">{v.command}</pre>
          </li>
        </ol>
        {toExt && <p className="note">Old data stays on the built-in volumes and is not copied. Delete their volumes later if you no longer need them.</p>}
        {toBuiltin && <p className="note">The built-in database starts empty; history stays in your external VictoriaMetrics.</p>}
        <p className="note">After the upgrade this page shows "Your plan is running".</p>
      </div>
    </section>
  );
}
