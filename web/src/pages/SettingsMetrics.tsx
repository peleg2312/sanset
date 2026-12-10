import { useEffect, useState, type ReactNode } from "react";
import { useUnsaved } from "./useUnsaved";
import { useQuery } from "@tanstack/react-query";
import { api, ApiError, bytes, num } from "../api";

// Mirrors config.MetricsLive and internal/api/settings_metrics.go. Applies
// live: no URL = built-in VictoriaMetrics. Never a Prometheus option.
type Auth = { username: string; password_key: string; bearer_token_key: string; ca_file: string; insecure_skip_verify: boolean };
export type Live = Auth & { url: string; write_url?: string; harvest: Auth & { exporters: string[]; url: string; same_db?: boolean } };
export type MetricsView = { live: Live; saved: boolean; in_use: string; harvest: string; replicas?: string };
type Check = { what: string; url: string; ok: boolean; status: number; ms: number; detail: string; warning?: string };
export type Copy = { name: string; data_bytes: number | null; free_bytes: number | null; series: number | null; rows_per_s: number | null };
type HMode = "db" | "exporters" | "url";

const NOAUTH: Auth = { username: "", password_key: "", bearer_token_key: "", ca_file: "", insecure_skip_verify: false };
// Default: Harvest's own database, never where SANset writes, unless same_db says Harvest writes there.
const hmode = (l: Live): HMode => (l.harvest.exporters?.length ? "exporters" : l.harvest.same_db && !l.harvest.url ? "db" : "url");

function clean(l: Live, hm: HMode, exp: string): Live {
  const url = l.url.trim().replace(/\/+$/, "");
  const hurl = hm === "url" ? l.harvest.url.trim().replace(/\/+$/, "") : "";
  return {
    ...(url ? l : NOAUTH), url, write_url: url ? (l.write_url ?? "").trim().replace(/\/+$/, "") : "",
    harvest: {
      ...(hurl ? l.harvest : NOAUTH), url: hurl,
      exporters: hm === "exporters" ? [...new Set(exp.split(/[\s,]+/).map((x) => x.replace(/^http:\/\//, "")).filter(Boolean))] : [],
      same_db: hm === "db",
    },
  };
}

function Field({ label, hint, children, wide }: { label: string; hint?: ReactNode; children: ReactNode; wide?: boolean }) {
  return <label className={`set-f${wide ? " wide" : ""}`}><span>{label}</span>{children}{hint && <small>{hint}</small>}</label>;
}

/** Sign-in for one URL: Secret key names only; a typed secret is for the test. */
function AuthFields({ a, set, ro, secret, setSecret, id }: { a: Auth; set: (p: Partial<Auth>) => void; ro: boolean; secret: string; setSecret: (s: string) => void; id: string }) {
  const kind = a.bearer_token_key !== "" ? "bearer" : a.username !== "" || a.password_key !== "" ? "basic" : "none";
  const [k, setK] = useState<"none" | "basic" | "bearer">(kind);
  const pick = (x: typeof k) => { setK(x); setSecret(""); set({ username: "", password_key: "", bearer_token_key: "" }); };
  return (<>
    <div className="set-f wide" role="group" aria-label={`Sign-in ${id}`}><span>Sign-in</span><div className="seg sm">
      {([["none", "None"], ["basic", "Password"], ["bearer", "Token"]] as const).map(([x, l]) => (
        <button key={x} type="button" disabled={ro} aria-pressed={k === x} onClick={() => pick(x)}>{l}</button>))}
    </div></div>
    {k === "basic" && <Field label="Username"><input className="inp sm" value={a.username} disabled={ro} onChange={(e) => set({ username: e.target.value.trim() })} /></Field>}
    {k !== "none" && (
      <Field label="Secret key" hint="key in the SANset credentials Secret">
        <input className="inp sm mono" value={k === "basic" ? a.password_key : a.bearer_token_key} disabled={ro} placeholder={k === "basic" ? "vm-password" : "vm-token"}
          onChange={(e) => set(k === "basic" ? { password_key: e.target.value.trim() } : { bearer_token_key: e.target.value.trim() })} />
      </Field>)}
    {k !== "none" && !ro && (
      <Field label="For the test only" hint="not saved">
        <input className="inp sm" type="password" autoComplete="off" value={secret} onChange={(e) => setSecret(e.target.value)} />
      </Field>)}
    <Field label="CA file" hint="e.g. ca.crt; empty = system CAs">
      <input className="inp sm mono" value={a.ca_file} disabled={ro} placeholder="ca.crt" onChange={(e) => set({ ca_file: e.target.value.trim() })} />
    </Field>
    {(a.insecure_skip_verify || !ro) && (
      <label className="chk mdb-insecure">
        <button type="button" className="set-sw" role="switch" aria-checked={a.insecure_skip_verify} disabled={ro} onClick={() => set({ insecure_skip_verify: !a.insecure_skip_verify })}><i /></button>
        Skip certificate check{a.insecure_skip_verify && <span className="tag crit">lab only</span>}
      </label>)}
  </>);
}

export function MetricsTab({ v, ro, demo, save, reset }: { v: MetricsView; ro: boolean; demo: boolean; save: (m: Live) => Promise<boolean>; reset: ReactNode }) {
  const [l, setL] = useState<Live>(v.live);
  const [hm, setHm] = useState<HMode>(hmode(v.live));
  const [exp, setExp] = useState((v.live.harvest.exporters ?? []).join("\n"));
  const [sec, setSec] = useState({ vm: "", h: "" });
  const [busy, setBusy] = useState(false);
  const [res, setRes] = useState<{ key: string; checks: Check[]; notes: string[] } | null>(null);
  const [testErr, setTestErr] = useState("");
  const [ack, setAck] = useState(false);
  useEffect(() => { setL(v.live); setHm(hmode(v.live)); setExp((v.live.harvest.exporters ?? []).join("\n")); setRes(null); setAck(false); }, [v]);

  const form = clean(l, hm, exp);
  const key = JSON.stringify(form);
  const dirty = key !== JSON.stringify(clean(v.live, hmode(v.live), (v.live.harvest.exporters ?? []).join("\n")));
  useUnsaved("metrics", dirty && !ro);
  const needsTest = !!(form.url || form.harvest.url || form.harvest.exporters.length);
  const warnings = res?.key === key ? res.checks.filter((c) => c.warning) : [];
  const passed = !needsTest || (res?.key === key && res.checks.every((c) => c.ok || (demo && c.detail.startsWith("not tested"))) && (warnings.length === 0 || ack));
  const set = (p: Partial<Live>) => setL({ ...l, ...p });
  const setH = (p: Partial<Live["harvest"]>) => setL({ ...l, harvest: { ...l.harvest, ...p } });

  const test = async () => {
    setBusy(true); setTestErr(""); setRes(null); setAck(false);
    try {
      const r = await fetch("/api/settings/metrics/test", {
        method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({ live: form, password: form.password_key ? sec.vm : "", token: form.bearer_token_key ? sec.vm : "",
          harvest_password: form.harvest.password_key ? sec.h : "", harvest_token: form.harvest.bearer_token_key ? sec.h : "" }),
      });
      const j = await r.json();
      if (!r.ok) throw new ApiError(r.status, j.Error ?? `HTTP ${r.status}`);
      setRes({ key, ...j });
    } catch (e) {
      setTestErr((e as Error).message);
    }
    setBusy(false);
  };

  return (<>
    <section className="pn">
      <div className="ph"><h2>Metrics database</h2><div className="tools">{reset}<span className="note">Applies live</span></div></div>
      <p className="mdb-now"><span className="tag info">In use</span><span>{v.in_use}. {v.harvest}.{v.replicas ? ` Replicas: ${v.replicas}.` : ""}</span></p>
      <div className="set-form mdb-form">
        <Field label="External VictoriaMetrics" hint="base URL; empty = built-in on the 3 nodes. Built-in keeps a copy." wide>
          <input className="inp sm mono" value={l.url} disabled={ro} placeholder="http://vm01.corp.local:8428" onChange={(e) => set({ url: e.target.value })} />
        </Field>
        {form.url && (
          <Field label="Write URL (optional)" hint="only if vminsert is on another host or port" wide>
            <input className="inp sm mono" value={l.write_url ?? ""} disabled={ro} placeholder="http://vminsert.corp.local:8480" onChange={(e) => set({ write_url: e.target.value })} />
          </Field>
        )}
        {form.url && <AuthFields id="metrics" a={l} set={(p) => set(p)} ro={ro} secret={sec.vm} setSecret={(s) => setSec({ ...sec, vm: s })} />}
      </div>
    </section>

    <section className="pn">
      <div className="ph"><h2>Harvest</h2></div>
      <div className="set-form mdb-form">
        <div className="set-f wide" role="group" aria-label="Harvest from"><span>From</span><div className="seg sm">
          {([["url", "Harvest's database"], ["exporters", "Exporters"], ["db", "SANset's database"]] as const).map(([x, t]) => (
            <button key={x} type="button" disabled={ro} aria-pressed={hm === x} onClick={() => setHm(x)}>{t}</button>))}
        </div><small>{hm === "db" ? "Only if Harvest writes into SANset's own database (the chart's own pollers)." : hm === "exporters" ? "SANset scrapes them every minute (GET only)." : "Default. Where your Harvest already writes. SANset reads it, never writes."}</small></div>
        {hm === "exporters" && (
          <Field label="Exporters" hint="host:port, one per line" wide>
            <textarea className="inp sm mono" rows={3} value={exp} disabled={ro} placeholder="harvest01.corp.local:12990" onChange={(e) => setExp(e.target.value)} />
          </Field>)}
        {hm === "url" && (<>
          <Field label="Query URL" hint="Prometheus or VictoriaMetrics base URL" wide>
            <input className="inp sm mono" value={l.harvest.url} disabled={ro} placeholder="http://harvest-vm.corp.local:8428" onChange={(e) => setH({ url: e.target.value })} />
          </Field>
          {!form.harvest.url && <p className="note">Not set yet: NetApp pages stay empty until you enter it.</p>}
          {form.harvest.url && <AuthFields id="harvest" a={l.harvest} set={(p) => setH(p)} ro={ro} secret={sec.h} setSecret={(s) => setSec({ ...sec, h: s })} />}
        </>)}
      </div>
    </section>

    {!ro && needsTest && (
      <div className="mdb-test">
        <button className="btn sm" disabled={busy} onClick={test}>{busy ? "Testing…" : "Test connection"}</button>
        <span className="note">Must pass before save.</span>
      </div>)}
    {testErr && <p className="err mdb-res">{testErr}</p>}
    {res && res.key === key && (
      <ul className="mdb-res fadein" aria-live="polite">
        {res.checks.map((c, i) => (
          <li key={i} className={c.ok ? "ok" : c.detail.startsWith("not tested") ? "" : "bad"}>
            <b className="mdb-mk" aria-hidden="true">{c.ok ? "✓" : c.detail.startsWith("not tested") ? "–" : "✕"}</b>
            <span className="mdb-w">{c.what === "write" ? "Write" : c.what === "read" ? "Read" : "Harvest"}</span>
            <span className="mono mdb-u">{c.url}</span>
            <span>{c.detail}{c.ms ? <span className="muted"> · {c.ms} ms</span> : null}</span>
          </li>))}
        {warnings.map((c, i) => <li key={`w${i}`} className="warn"><b className="mdb-mk" aria-hidden="true">!</b><span>{c.warning}</span></li>)}
        {res.notes.map((n, i) => <li key={`n${i}`} className="note">{n}</li>)}
        {warnings.length > 0 && !ro && (
          <li className="warn"><label><input type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} /> I read the warning{warnings.length > 1 ? "s" : ""}. Save anyway.</label></li>)}
      </ul>)}
    {dirty && !ro && (
      <div className="set-bar" role="region" aria-label="Unsaved changes">
        <span>{passed ? "Metrics changed" : warnings.length && !ack ? "Confirm the warning first" : "Test connection first"}</span>
        <button className="btn sm" disabled={busy} onClick={() => { setL(v.live); setHm(hmode(v.live)); setExp((v.live.harvest.exporters ?? []).join("\n")); setRes(null); }}>Discard</button>
        <button className="btn sm primary" disabled={busy || !passed} onClick={async () => { setBusy(true); await save(form); setBusy(false); }}>{busy ? "Saving…" : "Save"}</button>
      </div>)}

    {!v.live.url && <Builtin />}
  </>);
}

/** Disk use per built-in copy. */
function Builtin() {
  const stats = useQuery({
    queryKey: ["metrics-db-stats"], refetchInterval: 60_000,
    queryFn: ({ signal }) => api<{ copies: Copy[]; error?: string; sample?: boolean }>("/api/settings/metrics/stats", signal),
  });
  return (
    <section className="pn">
      <div className="ph"><h2>Built-in copies</h2></div>
      <div className="mdb-copies">
        {stats.isPending && <span className="skel" style={{ height: 44 }} />}
        {stats.data?.copies.map((c) => {
          const used = c.data_bytes ?? 0, free = c.free_bytes ?? 0, tot = used + free;
          const pct = tot ? (used / tot) * 100 : 0;
          return (
            <div key={c.name} className="mdb-copy fadein">
              <span className="mono">{c.name}</span>
              <span className="mdb-bar" title={`${pct.toFixed(0)}% of the volume`}><i className={pct > 85 ? "crit" : pct > 70 ? "warn" : ""} style={{ transform: `scaleX(${Math.max(2, Math.min(100, pct)) / 100})` }} /></span>
              <span><b>{c.data_bytes != null ? bytes(c.data_bytes) : "?"}</b> used, {c.free_bytes != null ? bytes(c.free_bytes) : "?"} free</span>
              <span className="muted">{c.series != null ? `${num(Math.round(c.series))} series` : ""}{c.rows_per_s != null ? ` · ${num(Math.round(c.rows_per_s))} samples/s` : ""}</span>
            </div>);
        })}
        {stats.data && stats.data.copies.length === 0 && <p className="note">No disk figures yet{stats.data.error ? `: ${stats.data.error}` : "."}</p>}
        {stats.data?.sample && <p className="note">Demo: sample figures.</p>}
        <p className="note">Copies and retention: Helm values.</p>
      </div>
    </section>);
}
