import { GameLabTab, type GameLabSetting } from "./SettingsGameLab";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { urlScheme, withScheme } from "./sourceurl";
import { createPortal } from "react-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { api, lists, ApiError, fmtDateTime, fmtTime, type Sources, type SourceStatus } from "../api";
import { Failed } from "../components/Status";
import { useUrlState } from "../components/urlState";
import { MetricsTab, type MetricsView } from "./SettingsMetrics";
import { UpgradeSection } from "./SettingsUpgrade";
import { BrainTab, type BrainSetting } from "./SettingsBrain";
import { AIActivityTab, AI_FEATURES } from "./SettingsAI";
import { SitesTab, type SiteSetting } from "./SettingsSites";
import { NetAppTab, type NetAppExclude } from "./SettingsNetApp";
import "./settings.css";
import { Purpose } from "../components/Purpose";
import { anyDirty, backStep, leavesInApp, LEAVE_TEXT, okToLeave, onDirtyChange } from "./unsaved";
import { useUnsaved } from "./useUnsaved";
import { srcState } from "../srcstate";
import { intervalText, lastSuccessText, SOURCE_TYPES, sourcesQ, statusByName } from "../sourceview";

// Mirrors internal/api/settings.go.
type SourceSetting = {
  name: string; type: string; url: string; username: string; password_file: string; password_env: string; auth_source: string;
  ca_file: string; insecure: boolean; disabled: boolean; interval: string; max_sessions: number; max_calls_per_second: number;
  fabric: string; zones: boolean | null; arrays: string[]; device_metrics?: boolean; ucs_mode: string;
  token_file?: string; token_env?: string; token_header?: string; esx_path?: string; vms_path?: string; ds_path?: string;
  was?: string; // the name when loaded: a rename keeps what only config.yaml sets
  site?: string; // its data center (Sites tab)
  oauth_url?: string; oauth_ca_file?: string; // OpenShift with a username: OAuth server and its CA
  ontap_prefer?: string; // ontap-rest: "harvest" when Harvest's copy of the cluster wins (default: this direct read)
  perf_source?: string; perf_source_arrays?: Record<string, string>; // unisphere: poll | telemetry | auto, and per array (docs/powermax-telemetry.md)
};
type OwnerRule = { Match: string; On: string; Owner: string };
type GoldenRule = { name: string; match: string; fabric?: string };
type Thresholds = Record<ThKey, number>;
type AISetting = { base_url: string; model: string; key_header: string; insecure_skip_verify?: boolean; off?: boolean; disabled_features?: string[] | null };
type Change = { at: string; user: string; what: string };
type AuthSetting = { ldap_urls: string[]; domain: string; group: string; admin_group: string; groups: string[]; admin_groups: string[]; netbios_domain: string; base_dn: string; start_tls: boolean; ca_file: string; insecure_skip_verify: boolean; allow_plain_ldap: boolean };
type AuthView = AuthSetting & { on: boolean; can_edit: boolean; why?: string };
export type Settings = {
  can_edit: boolean; why?: string; edit_until?: number; demo: boolean; where: string; version: string; changed: string[];
  sources: SourceSetting[]; sites?: SiteSetting[]; owners: OwnerRule[]; thresholds: Thresholds; defaults: Thresholds; ai: AISetting; ai_key: boolean;
  fixed: { group: string; name: string; value: string }[]; history: Change[]; error?: string; metrics: MetricsView;
  auth: AuthView; brain: BrainSetting; expiries: Expiry[]; golden: GoldenRule[]; golden_defaults: GoldenRule[];
  netapp_exclude?: NetAppExclude[];
  game_lab?: GameLabSetting;
};
type Expiry = { name: string; kind?: string; ends: string; note?: string };
type Section = "sources" | "sites" | "thresholds" | "owners" | "golden" | "ai" | "metrics" | "auth" | "brain" | "expiries" | "netapp_exclude" | "game_lab";
type ThKey = "slow_ms" | "slow_ratio" | "port_warn" | "port_bad" | "txwait_warn" | "txwait_bad" | "fe_busy_warn" | "fe_busy_bad"
  | "dir_busy_warn" | "dir_busy_bad" | "queue_warn" | "queue_bad" | "io_limit_warn" | "io_limit_bad" | "iops_jump"
  | "anomaly_z" | "learn_days" | "surge_tb" | "surge_pct" | "pvc_full_pct" | "pvc_empty_pct" | "pvc_empty_gib";

const defaultEvery: Record<string, string> = { openshift: "1h", ucs: "24h", kuparashit: "1h" };
// config.yaml says "5m" or "24h"; the table says "5 min" and "24 h", as on the Sources page.
const every = (v: string) => v.replace(/^(\d+)m$/, "$1 min").replace(/^(\d+)h$/, "$1 h").replace(/^(\d+)s$/, "$1 s");
const TYPES = SOURCE_TYPES;
// Short names for chips and buttons; the full names show in the table.
const SHORT: Record<string, string> = { aria: "Aria", unisphere: "Unisphere", mds: "MDS", powerflex: "PowerFlex", openshift: "OpenShift", ucs: "UCS", kuparashit: "kuparashit", vast: "VAST" };
SHORT["ontap-rest"] = "NetApp";
SHORT.vcenter = "vCenter";
// Each tab's line under the page title says what that tab is for.
const TABS: { id: string; label: string; purpose: string }[] = [
  { id: "sources", label: "Sources", purpose: "Which vCenters, arrays and switches SANset reads, and how often." },
  { id: "sites", label: "Sites", purpose: "Your data centers: their names, which vCenters, arrays and switches are at each, and each source's site." },
  { id: "netapp", label: "NetApp", purpose: "Which NetApp clusters and SVMs from Harvest SANset watches, and which it leaves out." },
  { id: "gamelab", label: "Game lab", purpose: "Whether lab game days may change lab systems themselves, and when they undo." },
  { id: "thresholds", label: "Thresholds", purpose: "When SANset calls a VM, port or director slow or busy." },
  { id: "owners", label: "Owners", purpose: "Who owns each storage group or pool on the Capacity page." },
  { id: "dates", label: "End dates", purpose: "Licences and support contracts to warn about before they end." },
  { id: "golden", label: "Golden rules", purpose: "Switch config sections that every MDS switch (or every switch of one fabric) must have alike." },
  { id: "metrics", label: "Metrics", purpose: "Built-in or external VictoriaMetrics, and where Harvest comes from. Applies live." },
  { id: "ai", label: "AI gateway", purpose: "The on-site model behind Ask SANset and Check a change, and which features may use it." },
  { id: "aiactivity", label: "AI activity", purpose: "Every model call: who asked, tokens, tools, and values not found in the data." },
  { id: "brain", label: "Brain", purpose: "The storage team's Claude Code brain in GitLab: skills, notes and MCP servers for Ask SANset." },
  { id: "signin", label: "Sign-in", purpose: "Who may sign in with Active Directory, and who may change settings." },
  { id: "system", label: "System", purpose: "The installed version and its upgrades, and what is set at install in config.yaml." },
  { id: "history", label: "History", purpose: "The last 30 changes made on this screen, and by whom." },
];
// AI gateway, AI activity and Brain sit under one "AI" tab (sub-tabs), so the tab row fits on one line at 1180.
// Their old ?tab= values still open them.
const AI_SUB = ["ai", "aiactivity", "brain"];
const TOP: { id: string; label: string; purpose: string }[] = TABS.filter((t) => !AI_SUB.includes(t.id) || t.id === "ai")
  .map((t) => (t.id === "ai" ? { id: "ai", label: "AI", purpose: "The on-site model, every model call, and the storage team's brain for Ask SANset." } : t));

async function send(method: "PUT" | "DELETE", section: Section, version: string, value?: unknown): Promise<Settings> {
  const url = method === "DELETE" ? `/api/settings/${section}?version=${encodeURIComponent(version)}` : `/api/settings/${section}`;
  const r = await fetch(url, {
    method, headers: { Accept: "application/json", ...(method === "PUT" ? { "Content-Type": "application/json" } : {}) },
    body: method === "PUT" ? JSON.stringify({ version, value }) : undefined,
  });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try { msg = (await r.json()).Error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(r.status, msg);
  }
  return r.json();
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

export function SettingsPage() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["settings"], queryFn: ({ signal }) => api<Settings>("/api/settings", signal).then((d) => lists(d, "changed")), staleTime: 0 });
  const [{ tab }, setUrl] = useUrlState({ tab: "sources", sq: "", stype: "" });
  const [toast, setToast] = useState<{ text: string; bad?: boolean } | null>(null);
  useLeaveGuard();
  // edit_until: when admin rights end (0 now: they last the whole session). Kept so an older server still works.
  const until = q.data?.edit_until ?? 0;
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!until) return;
    const t = setInterval(() => setNow(Date.now()), 15_000);
    const end = setTimeout(() => qc.invalidateQueries({ queryKey: ["settings"] }), Math.max(0, until - Date.now()) + 1000);
    return () => { clearInterval(t); clearTimeout(end); };
  }, [until, qc]);
  useEffect(() => {
    if (!toast) return;
    const t = setTimeout(() => setToast(null), toast.bad ? 6000 : 3200);
    return () => clearTimeout(t);
  }, [toast]);

  if (q.isPending) return <div className="set"><h1>Settings</h1><span className="skel" style={{ height: 240 }} /></div>;
  if (q.isError) return <Failed error={q.error} onRetry={() => void q.refetch()} />;
  const s = q.data;

  const save = async (section: Section, value: unknown, reset = false) => {
    try {
      const next = await send(reset ? "DELETE" : "PUT", section, s.version, value);
      qc.setQueryData(["settings"], next);
      ["sources", "estate", "capacity", "breakdown", "vms", "luns", "capgroups", "sites", "site-objects", "netapp-found", ...(section === "brain" ? ["brain", "ai"] : [])].forEach((k) => qc.invalidateQueries({ queryKey: [k] }));
      setToast({ text: section === "auth" && !s.demo ? "Saved. Sign-in is on now." : s.demo ? "Saved for this tab. The demo keeps it until you reload." : reset ? "Back to config.yaml." : "Saved. Every SANset pod uses it within a minute." });
      return true;
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) qc.invalidateQueries({ queryKey: ["settings"] });
      setToast({ text: (e as Error).message, bad: true });
      return false;
    }
  };
  const ro = !s.can_edit;
  const changed = (sec: Section) => s.changed.includes(sec);
  const resetLink = (sec: Section) => changed(sec) && !ro && <ResetLink onReset={() => save(sec, undefined, true)} />;

  return (
    <div className="set">
      <div className="set-head">
        <div>
          <h1>Settings</h1>
          <Purpose text={TABS.find((t) => t.id === tab)?.purpose} />
        </div>
        {(ro || s.demo) && <span className={`set-mode${ro ? " ro" : ""}`} title={s.where}>{ro ? "View only" : "Demo: changes stay in this tab"}</span>}
        {!ro && until > 0 && <span className={`set-mode${until - now < 3 * 60_000 ? " soon" : ""}`} title="Settings rights last 15 minutes after sign-in. Then sign out and in again.">You can save until {fmtTime(new Date(until))}</span>}
      </div>
      {!s.auth.on && !s.demo && <p className="set-why fadein">Anyone can use SANset until sign-in is set.{tab !== "signin" && <> <button type="button" className="linkish" onClick={() => { if (okToLeave((m) => window.confirm(m))) setUrl({ tab: "signin", sq: "", stype: "" }); }}>Set up sign-in</button></>}</p>}
      {ro && s.why && (s.auth.on || s.demo) && <p className="set-why fadein">{s.why}</p>}
      {s.error && <p className="err">The saved settings do not validate, so config.yaml is in use: {s.error}</p>}
      <nav className="tabs" role="tablist" aria-label="Settings">
        {TOP.map((t) => {
          const on = t.id === "ai" ? AI_SUB.includes(tab) : tab === t.id;
          const dot = t.id === "ai" ? changed("ai") || changed("brain")
            : ["sources", "sites", "thresholds", "owners", "golden", "metrics", "signin"].includes(t.id) && changed((t.id === "signin" ? "auth" : t.id) as Section);
          return (
            <button key={t.id} role="tab" title={t.purpose} aria-selected={on} onClick={() => { if (!on && okToLeave((m) => window.confirm(m))) setUrl({ tab: t.id, sq: "", stype: "" }); }}>
              {t.label}
              {dot && <i className="set-dot" title="Changed here, not in config.yaml" />}
            </button>);
        })}
      </nav>
      {AI_SUB.includes(tab) && (
        <div className="seg sm set-sub" role="tablist" aria-label="AI">
          {TABS.filter((t) => AI_SUB.includes(t.id)).map((t) => (
            <button key={t.id} type="button" role="tab" title={t.purpose} aria-selected={tab === t.id} aria-pressed={tab === t.id} onClick={() => { if (t.id !== tab && okToLeave((m) => window.confirm(m))) setUrl({ tab: t.id, sq: "", stype: "" }); }}>
              {t.label}
              {(t.id === "ai" || t.id === "brain") && changed(t.id) && <i className="set-dot" title="Changed here, not in config.yaml" />}
            </button>))}
        </div>)}
      <div key={tab} className="set-body fadein">
        {tab === "sources" && <SourcesTab s={s} ro={ro} save={(v) => save("sources", v)} reset={resetLink("sources")} />}
        {tab === "sites" && <SitesTab sites={s.sites ?? []} sources={s.sources} ro={ro} save={(v) => save("sites", v)} reset={resetLink("sites")} Bar={SaveBar} />}
        {tab === "gamelab" && s.game_lab && <GameLabTab v={s.game_lab} ro={ro} save={(v) => save("game_lab", v)} reset={resetLink("game_lab")} Bar={SaveBar} />}
        {tab === "netapp" && <NetAppTab exclude={s.netapp_exclude ?? []} ro={ro} save={(v) => save("netapp_exclude", v)} reset={resetLink("netapp_exclude")} Bar={SaveBar} />}
        {tab === "thresholds" && <ThresholdsTab s={s} ro={ro} save={(v) => save("thresholds", v)} reset={resetLink("thresholds")} />}
        {tab === "owners" && <OwnersTab s={s} ro={ro} save={(v) => save("owners", v)} reset={resetLink("owners")} />}
        {tab === "dates" && <DatesTab s={s} ro={ro} save={(v) => save("expiries", v)} reset={resetLink("expiries")} />}
        {tab === "golden" && <GoldenTab s={s} ro={ro} save={(v) => save("golden", v)} reset={resetLink("golden")} />}
        {tab === "metrics" && <MetricsTab v={s.metrics} ro={ro} demo={s.demo} save={(v) => save("metrics", v)} reset={resetLink("metrics")} />}
        {tab === "ai" && <AITab s={s} ro={ro} save={(v) => save("ai", v)} reset={resetLink("ai")} />}
        {tab === "aiactivity" && <AIActivityTab />}
        {tab === "brain" && <BrainTab v={s.brain} ro={ro} demo={s.demo} save={(v) => save("brain", v)} reset={resetLink("brain")} />}
        {tab === "signin" && <SignInTab s={s} save={(v) => save("auth", v)} />}
        {tab === "system" && <SystemTab s={s} />}
        {tab === "history" && <HistoryTab s={s} />}
      </div>
      {toast && createPortal(<div className={`toast${toast.bad ? " crit" : ""}`} role="status">{toast.text}</div>, document.body)}
    </div>
  );
}

/** Asks before unsaved edits are dropped: links to other pages, Back, reload and closing the window. */
function useLeaveGuard() {
  const nav = useNavigate();
  const loc = useLocation();
  // Where Settings is now; read in the popstate handler before the router has drawn the page Back went to.
  const here = useRef(loc.pathname + loc.search);
  useEffect(() => { here.current = loc.pathname + loc.search; }, [loc.pathname, loc.search]);
  const guarded = useRef(false);
  useEffect(() => {
    const arm = () => {
      if (!anyDirty() || guarded.current) return;
      guarded.current = true;
      nav(here.current); // the same address again: Back first lands here
    };
    const off = onDirtyChange(arm);
    const onPop = () => {
      const step = backStep(guarded.current, (m) => window.confirm(m));
      guarded.current = false;
      if (step === "leave") window.history.back();
      else if (step === "stay") arm();
    };
    window.addEventListener("popstate", onPop);
    arm();
    return () => { off(); window.removeEventListener("popstate", onPop); };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    const onClick = (ev: MouseEvent) => {
      const a = (ev.target as Element | null)?.closest?.("a[href]");
      if (!a || !anyDirty()) return;
      if (!leavesInApp(a.getAttribute("href"), a.getAttribute("target"), location.origin, location.href, ev)) return;
      if (!okToLeave((m) => window.confirm(m))) { ev.preventDefault(); ev.stopPropagation(); }
    };
    const onUnload = (ev: BeforeUnloadEvent) => {
      if (!anyDirty()) return;
      ev.preventDefault();
      ev.returnValue = LEAVE_TEXT; // Chrome 109 and Firefox ESR need returnValue set
    };
    window.addEventListener("click", onClick, true); // before the router's own handler
    window.addEventListener("beforeunload", onUnload);
    return () => { window.removeEventListener("click", onClick, true); window.removeEventListener("beforeunload", onUnload); };
  }, []);
}

/** Two clicks: drop this screen's changes to a section and use config.yaml again. */
function ResetLink({ onReset }: { onReset: () => void }) {
  const [sure, setSure] = useState(false);
  if (!sure) return <button className="more" title="Drop the changes made here" onClick={() => setSure(true)}>Back to config.yaml</button>;
  return (
    <span className="fadein set-sure">Use config.yaml again? <button className="btn xs danger" onClick={() => { setSure(false); onReset(); }}>Yes</button> <button className="btn xs" onClick={() => setSure(false)}>No</button></span>
  );
}

/** The bar that slides up while a tab has unsaved changes. */
function SaveBar({ dirty, busy, onSave, onDiscard, what }: { dirty: boolean; busy: boolean; onSave: () => void; onDiscard: () => void; what: string }) {
  if (!dirty) return null;
  return (
    <div className="set-bar" role="region" aria-label="Unsaved changes">
      <span>{what}</span>
      <button className="btn sm" onClick={onDiscard} disabled={busy}>Discard</button>
      <button className="btn sm primary" onClick={onSave} disabled={busy}>{busy ? "Saving…" : "Save"}</button>
    </div>
  );
}

function useDraft<T>(server: T, id: string) {
  const [draft, setDraft] = useState<T>(server);
  const [busy, setBusy] = useState(false);
  useEffect(() => setDraft(server), [server]);
  const dirty = !same(draft, server);
  useUnsaved(id, dirty);
  const run = async (save: (v: T) => Promise<boolean>) => {
    setBusy(true);
    const ok = await save(draft);
    setBusy(false);
    return ok;
  };
  return { draft, setDraft, dirty, busy, run, discard: () => setDraft(server) };
}

// ---------- Sources ----------

const blank = (type: string): SourceSetting => ({
  name: "", type, url: "https://", username: "", password_file: "/etc/sanset/secrets/", password_env: "", auth_source: "", ca_file: "",
  insecure: false, disabled: false, interval: "", max_sessions: 0, max_calls_per_second: 0, fabric: type === "mds" ? "A" : "", zones: null, arrays: [], ucs_mode: type === "ucs" ? "central" : "",
  ...(type === "kuparashit" ? { password_file: "", token_file: "/etc/sanset/secrets/", token_env: "", token_header: "", esx_path: "", vms_path: "", ds_path: "" } : {}),
});

/** What is missing or wrong in a source before it can be saved, by field. */
function sourceProblems(x: SourceSetting, all: SourceSetting[]): Partial<Record<keyof SourceSetting, string>> {
  const p: Partial<Record<keyof SourceSetting, string>> = {};
  const name = x.name.trim();
  if (!name) p.name = "Give it a name";
  else if (all.filter((o) => o.name.trim().toLowerCase() === name.toLowerCase()).length > 1) p.name = "Another source has this name";
  if (!/^https?:\/\/[^/\s]+\/?$/i.test(x.url.trim())) p.url = "https:// (or http://) and the host name";
  if (!x.username.trim() && (x.type !== "openshift") && x.type !== "kuparashit" && x.type !== "vast") p.username = "The read-only account is needed";
  const secret = x.type === "kuparashit" ? (x.token_env ? "" : x.token_file ?? "") : (x.password_env ? "" : x.password_file);
  if (secret.endsWith("/")) p[x.type === "kuparashit" ? "token_file" : "password_file"] = "Add the key name after /";
  return p;
}

function SourcesTab({ s, ro, save, reset }: { s: Settings; ro: boolean; save: (v: SourceSetting[]) => Promise<boolean>; reset: ReactNode }) {
  const d = useDraft(s.sources, "sources");
  const [open, setOpen] = useState<number | null>(null);
  // Filters live in the URL, so Back and a shared link keep them.
  const [{ stype: type, sq: q }, setF] = useUrlState({ stype: "all", sq: "" });
  const setType = (t: string) => setF({ stype: t });
  const setQ = (v: string) => setF({ sq: v });
  const [adding, setAdding] = useState(false);
  // Live status, so a failing source stands out while you edit it (same query as the Sources page).
  const st = useQuery(sourcesQ);
  const status = statusByName(st.data);
  // Calls per minute come from the collectors' own metrics: no column of dashes before any source reports them.
  const used = (st.data?.Sources ?? []).some((x) => x.CallsPerMinute != null);
  const cols = used ? 9 : 8;
  const add = (t: string) => {
    d.setDraft([blank(t), ...d.draft]);
    setF({ stype: "all", sq: "" }); setOpen(0); setAdding(false);
  };
  const rows = d.draft.map((x, i) => ({ x, i })).filter(({ x }) => (type === "all" || x.type === type) && (!q || x.name.toLowerCase().includes(q.toLowerCase()) || x.url.includes(q)));
  const counts = useMemo(() => {
    const c: Record<string, number> = {};
    d.draft.forEach((x) => { c[x.type] = (c[x.type] ?? 0) + 1; });
    return c;
  }, [d.draft]);
  const upd = (i: number, p: Partial<SourceSetting>) => d.setDraft(d.draft.map((x, j) => (j === i ? { ...x, ...p } : x)));
  // By the name each row had when loaded (was), so a rename is one change, not one added and one removed.
  const orig = (x: SourceSetting) => (x.was ? s.sources.find((o) => o.name === x.was) : undefined);
  const added = d.draft.filter((x) => !orig(x)).length;
  const removed = s.sources.filter((o) => !d.draft.some((x) => x.was === o.name)).length;
  const edited = d.draft.filter((x) => { const o = orig(x); return o && !same(o, x); }).length;
  const what = [added && `${added} added`, edited && `${edited} changed`, removed && `${removed} removed`].filter(Boolean).join(", ") || "Unsaved changes";
  const paused = d.draft.filter((x) => x.disabled).length;
  // Only rows added or edited here are checked, so a config.yaml quirk does not block other edits.
  const bad = d.draft.map((x) => (!orig(x) || !same(orig(x), x) ? sourceProblems(x, d.draft) : {}));
  const firstBad = bad.findIndex((b) => Object.keys(b).length > 0);
  const onSave = () => {
    if (firstBad >= 0) { setF({ stype: "all", sq: "" }); setOpen(firstBad); return; }
    void d.run(save).then((ok) => { if (ok) setOpen(null); });
  };

  return (
    <section className="pn">
      <div className="ph">
        <h2>Sources <span className="count">{d.draft.length}{paused ? `, ${paused} paused` : ""}</span></h2>
        <div className="tools">
          {reset}
          {!ro && (adding ? (
            <div className="seg sm fadein" role="group" aria-label="Type of the new source">
              {Object.entries(TYPES).map(([k, v]) => <button key={k} type="button" title={v} onClick={() => add(k)}>{SHORT[k] ?? v}</button>)}
              <button type="button" aria-label="Cancel" onClick={() => setAdding(false)}>✕</button>
            </div>
          ) : <button type="button" className="btn xs" aria-expanded={false} onClick={() => setAdding(true)}>+ Add source</button>)}
        </div>
      </div>
      <div className="filters">
        <input className="inp sm" type="search" placeholder="Name or URL" aria-label="Filter sources" value={q} onChange={(e) => setQ(e.target.value)} />
        <div className="seg sm" role="group" aria-label="Type">
          <button aria-pressed={type === "all"} onClick={() => setType("all")}>All</button>
          {Object.keys(TYPES).filter((t) => counts[t]).map((t) => (
            <button key={t} aria-pressed={type === t} onClick={() => setType(t)}>{SHORT[t] ?? TYPES[t]}<small>{counts[t]}</small></button>
          ))}
        </div>
      </div>
      <table className="set-src">
        <thead>
          <tr><th style={{ width: 44 }}>On</th><th>Name</th><th>Type</th><th>URL</th><th className="n">Every</th><th className="n" title="Most calls to the source at the same time">Sessions</th><th className="n" title="Most calls per second (the cap)">Cap /s</th>{used && <th className="n" title="Calls SANset made to the source in the last hour, per minute: cycles, retries, sign-ins and live reads">Used /min</th>}<th style={{ width: 70 }} /></tr>
        </thead>
        <tbody>
          {rows.map(({ x, i }) => {
            const isOpen = open === i;
            const isNew = !orig(x);
            const isChanged = !isNew && !same(orig(x), x);
            return [
              <tr key={`r${i}`} className={`${x.disabled ? "off" : ""}${isOpen ? " open" : ""}`}>
                <td>
                  <button className="set-sw" role="switch" aria-checked={!x.disabled} aria-label={`${x.disabled ? "Resume" : "Pause"} ${x.name}`} disabled={ro} onClick={() => upd(i, { disabled: !x.disabled })}><i /></button>
                </td>
                <td className="set-name">
                  <b>{x.name || <span className="muted">new source</span>}</b>
                  {Object.keys(bad[i]).length > 0 && <span className="tag crit set-t" title={Object.values(bad[i]).join(". ")}>to fix</span>}
                  {isNew ? <span className="tag info set-t">new</span> : isChanged ? <span className="tag warn set-t">edited</span> : null}
                  {!x.disabled && !isNew && <SrcStateTag type={x.type} s={status.get(x.name)} />}
                  {x.disabled && !isNew && <span className="tag info set-t" title="Paused: not polled">paused</span>}
                </td>
                <td className="set-type" title={TYPES[x.type]}>{(x.type === "unisphere" ? "Unisphere" : TYPES[x.type]) ?? x.type}{x.type === "mds" && x.fabric ? <span className="muted" style={{ marginLeft: 8 }}><i className={`set-fab f${x.fabric.toLowerCase()}`} aria-hidden="true" />fabric {x.fabric}</span> : null}</td>
                <td className="mono set-url">{x.url}</td>
                <td className="n">{(() => {
                  // What the collector runs (as on the Sources page); the configured value when not polled yet,
                  // and both when an unsaved or not yet applied edit differs.
                  const run = status.get(x.name)?.Interval;
                  const cfg = x.interval ? every(x.interval) : "";
                  if (run && (!cfg || intervalText(run).startsWith(cfg))) return intervalText(run);
                  if (run && cfg) return <span title={`Runs every ${intervalText(run)} now; ${cfg} once saved and applied`}>{cfg} <small className="muted">(now {intervalText(run)})</small></span>;
                  return cfg || <span className="muted" title="Default">{every(defaultEvery[x.type] ?? "5m")}</span>;
                })()}</td>
                <td className="n">{x.max_sessions || <span className="muted" title="Default">{status.get(x.name)?.MaxSessions || "–"}</span>}</td>
                <td className="n">{x.max_calls_per_second || <span className="muted" title="Default">{status.get(x.name)?.MaxCallsPerSecond || "–"}</span>}</td>
                {used && <td className="n"><SourceUse st={status.get(x.name)} /></td>}
                <td className="n"><button className="more" aria-expanded={isOpen} aria-label={`${isOpen ? "Close" : ro ? "View" : "Edit"} ${x.name || "new source"}`} onClick={() => setOpen(isOpen ? null : i)}>{isOpen ? "Close" : ro ? "View" : "Edit"}</button></td>
              </tr>,
              isOpen && (
                <tr key={`e${i}`} className="set-edit"><td colSpan={cols}>
                  <SourceForm x={x} ro={ro} bad={bad[i]} onChange={(p) => upd(i, p)} onRemove={() => { d.setDraft(d.draft.filter((_, j) => j !== i)); setOpen(null); }} />
                </td></tr>
              ),
            ];
          })}
          {rows.length === 0 && <tr><td colSpan={cols} className="muted" style={{ padding: 16 }}>{d.draft.length === 0 ? <>No sources configured yet.{!ro && " Use + Add source above."}</> : <>No source matches. <button type="button" className="linkish" onClick={() => setF({ stype: "all", sq: "" })}>Clear filters</button></>}</td></tr>}
        </tbody>
      </table>
      {(() => {
        // Rows the Sources page shows that are not set in this list (a kuparashit file drop, the AI brain
        // repo): name them so the two pages list the same things.
        const mine = new Set(d.draft.map((x) => x.name));
        const extra = (st.data?.Sources ?? []).filter((x) => !mine.has(x.Name));
        if (!extra.length) return null;
        return <p className="note pad">Also on the Sources page, set elsewhere: {extra.map((x, i) => <span key={x.Name}>{i ? ", " : ""}<b>{x.Name.split("/").pop()}</b> ({x.Type}{x.Interval ? `, ${intervalText(x.Interval)}` : ""}{x.LastSuccess ? `, ${lastSuccessText(x.LastSuccess)}` : ""})</span>)}.</p>;
      })()}
      <p className="note pad" title="A source names its file under /etc/sanset/secrets; SANset never shows it. Pausing stops polling; the source keeps its place.">Passwords stay in the Kubernetes Secret. Grey numbers are defaults. If a source answers "busy", SANset halves its pace for 5 minutes; live reads from the UI are capped at 30 a minute per source.</p>
      <SaveBar dirty={d.dirty} busy={d.busy} what={firstBad >= 0 ? `${what}. Fix the fields in red` : what} onDiscard={() => { d.discard(); setOpen(null); }} onSave={onSave} />
    </section>
  );
}

// SourceUse is the last hour's calls per minute to one source, with a tag
// when the source said it was busy (429/503) and SANset slowed down.
function SourceUse({ st }: { st?: Sources["Sources"][number] }) {
  if (!st || st.CallsPerMinute == null) return <span className="muted">–</span>;
  const cap = st.MaxCallsPerSecond ? st.MaxCallsPerSecond * 60 : 0;
  const busy = Math.round(st.BusyHour ?? 0);
  return (
    <span title={`${st.CallsPerMinute.toFixed(1)} calls a minute over the last hour${cap ? `, ${Math.round((st.CallsPerMinute / cap) * 100)}% of the cap` : ""}${busy ? `. It answered "busy" ${busy} times; SANset slowed to half rate.` : ""}`}>
      {st.CallsPerMinute < 10 ? st.CallsPerMinute.toFixed(1) : Math.round(st.CallsPerMinute)}
      {busy > 0 && <span className="tag warn set-t">busy {busy}</span>}
    </span>
  );
}

function Field({ label, hint, children, wide, group }: { label: string; hint?: string; children: ReactNode; wide?: boolean; group?: boolean }) {
  const body = <><span>{label}</span>{children}{hint && <small>{hint}</small>}</>;
  // A group of buttons is not one labelled control: name the group instead.
  if (group) return <div className={`set-f${wide ? " wide" : ""}`} role="group" aria-label={label}>{body}</div>;
  return <label className={`set-f${wide ? " wide" : ""}`}>{body}</label>;
}

function SourceForm({ x, ro, bad, onChange, onRemove }: { x: SourceSetting; ro: boolean; bad: Partial<Record<keyof SourceSetting, string>>; onChange: (p: Partial<SourceSetting>) => void; onRemove: () => void }) {
  const [sure, setSure] = useState(false);
  // OpenShift: a service account token (no username) or user name + password through OAuth.
  const [ocpUser, setOcpUser] = useState(x.type === "openshift" && x.username !== "");
  const txt = (k: keyof SourceSetting, ph = "") => (
    <input className={`inp sm${bad[k] ? " bad" : ""}`} value={String(x[k] ?? "")} placeholder={ph} disabled={ro} title={bad[k]} aria-invalid={!!bad[k]} onChange={(e) => onChange({ [k]: e.target.value } as Partial<SourceSetting>)} />
  );
  const n = (k: "max_sessions" | "max_calls_per_second", ph: string) => (
    <input className="inp sm" type="number" min={0} step={k === "max_sessions" ? 1 : 0.5} value={x[k] || ""} placeholder={ph} disabled={ro}
      onChange={(e) => onChange({ [k]: Number(e.target.value) || 0 } as Partial<SourceSetting>)} />
  );
  return (
    <div className="set-form">
      <Field label="Name" hint={bad.name}>{txt("name", "unis06")}</Field>
      <Field label="URL" hint={bad.url ? `${bad.url}, no path` : "https:// and host, no path"} wide>{txt("url", "https://host:8443")}</Field>
      <Field label="Protocol" group><div className="seg sm">{(["https", "http"] as const).map((sc) => <button key={sc} type="button" disabled={ro} aria-pressed={urlScheme(x.url) === sc} onClick={() => onChange({ url: withScheme(x.url, sc, x.type) })}>{sc}</button>)}</div>
      </Field>
      {urlScheme(x.url) === "http" && <p className="note pad set-plain" role="note"><span className="tag warn">plain http</span> The password and every answer cross the network unencrypted. Use it only where the source has no https port{x.type === "mds" ? " (MDS: 'show nxapi' gives the http port, default 80)" : ""}.</p>}
      {x.type === "kuparashit" ? (<>
        <Field label="Token file" hint={bad.token_file ?? "a key of the mounted Secret"}>{txt("token_file", "/etc/sanset/secrets/kuparashit")}</Field>
        <Field label="Token env" hint="instead of a file: env var name">{txt("token_env")}</Field>
        <Field label="Token header" hint="empty = Authorization (Bearer)">{txt("token_header", "Authorization")}</Field>
        <Field label="ESX path">{txt("esx_path", "/esx")}</Field>
        <Field label="VM path">{txt("vms_path", "/vm")}</Field>
        <Field label="Datastore path">{txt("ds_path", "/ds")}</Field>
      </>) : (<>
        {x.type === "openshift" && (
          <Field label="Sign in with" hint={ocpUser ? "SANset asks the cluster's OAuth server for a token and renews it" : "a long-lived service account token"}>
            <select className="inp sm" value={ocpUser ? "user" : "token"} disabled={ro}
              onChange={(e) => { const u = e.target.value === "user"; setOcpUser(u); if (!u) onChange({ username: "", oauth_url: "", oauth_ca_file: "" }); }}>
              <option value="token">Token</option>
              <option value="user">Username / password</option>
            </select>
          </Field>
        )}
        {(x.type !== "openshift" || ocpUser) && (
          <Field label="Username" hint={bad.username ?? (x.type === "vast" ? "read-only VMS user; empty = the file holds an API token" : "read-only account")}>{txt("username")}</Field>
        )}
        <Field label={x.type === "openshift" && !ocpUser ? "Token file" : "Password file"} hint={bad.password_file ?? "a key of the mounted Secret"}>{txt("password_file", "/etc/sanset/secrets/name")}</Field>
        {x.password_env !== "" && <Field label="Password env" hint="from config.yaml; empty it to use the file">{txt("password_env")}</Field>}
      </>)}
      {x.type !== "vcenter" && (<>
      <Field label="Every" hint="empty = 5m (OpenShift 1h, UCS 24h, kuparashit 1h)">{txt("interval", "5m")}</Field>
      <Field label="Sessions" hint="at once">{n("max_sessions", "default")}</Field>
      <Field label="Calls per second">{n("max_calls_per_second", "default")}</Field>
      </>)}
      {x.type === "vcenter" && <p className="note pad set-plain" role="note">Address and a read-only account are all SANset needs. Version, clusters, hosts, the query limit and counters are found on their own; with Aria too, vCenter's 20 s numbers are shown where they exist. Per-path I/O is read live from the host, VM and LUN pages; to also store it every 5 minutes set path_luns in config.yaml (off by default: about 81,000 series per LUN per host at full scale).</p>}
      <Field label="CA file" hint="empty = system CAs">{txt("ca_file", "/etc/sanset/ca/ca.crt")}</Field>
      {x.type === "openshift" && ocpUser && (<>
        <Field label="OAuth URL" hint="empty = found at /.well-known/oauth-authorization-server" wide>{txt("oauth_url", "https://oauth-openshift.apps.ocp1.local/oauth/authorize")}</Field>
        <Field label="OAuth CA file" hint="empty = the CA file above (the ingress CA, if it differs)">{txt("oauth_ca_file", "/etc/sanset/ca/ingress.crt")}</Field>
      </>)}
      {x.type === "aria" && <Field label="Auth source" hint="AD source name; empty = local">{txt("auth_source")}</Field>}
      {x.type === "mds" && (
        <Field label="Fabric" group><div className="seg sm">{["A", "B"].map((f) => <button key={f} type="button" disabled={ro} aria-pressed={x.fabric === f} onClick={() => onChange({ fabric: f })}>{f}</button>)}</div>
        </Field>
      )}
      {x.type === "mds" && (
        <Field label="Read zones" hint="one switch per fabric is enough" group><div className="seg sm">{[true, false].map((v) => <button key={String(v)} type="button" disabled={ro} aria-pressed={(x.zones ?? true) === v} onClick={() => onChange({ zones: v })}>{v ? "Yes" : "No"}</button>)}</div>
        </Field>
      )}
      {x.type === "unisphere" && (
        <Field label="Arrays" hint="serials, comma separated; empty = all local arrays" wide>
          <input className="inp sm" value={x.arrays.join(", ")} disabled={ro} placeholder="000197900123, 000197900456" onChange={(e) => onChange({ arrays: e.target.value.split(",").map((a) => a.trim()) })} />
        </Field>
      )}
      {x.type === "unisphere" && (
        <Field label="Per-device numbers" hint="latency and IOPS of every device, every 5 min (about 3 more calls a minute)" group><div className="seg sm">{[true, false].map((v) => <button key={String(v)} type="button" disabled={ro} aria-pressed={(x.device_metrics ?? false) === v} onClick={() => onChange({ device_metrics: v })}>{v ? "On" : "Off"}</button>)}</div>
        </Field>
      )}
      {x.type === "unisphere" && <PerfSourceFields x={x} ro={ro} onChange={onChange} />}
      {x.type === "ontap-rest" && <p className="note">Any NetApp address works: a cluster's management address, Active IQ Unified Manager (OCUM), a NetApp Console agent or a Harvest exporter. SANset finds out which and reads every cluster behind it, each kind of data from the best source it has (Settings &gt; NetApp shows which).</p>}
      {x.type === "ontap-rest" && (
        <Field label="When Harvest has it too" hint="which copy of this cluster's numbers SANset shows when Harvest reads it too" group><div className="seg sm">{["", "harvest"].map((m) => <button key={m || "direct"} type="button" disabled={ro} aria-pressed={(x.ontap_prefer ?? "") === m} onClick={() => onChange({ ontap_prefer: m })}>{m ? "Prefer Harvest" : "Prefer direct"}</button>)}</div>
        </Field>
      )}
      {x.type === "ucs" && (
        <Field label="Mode" group><div className="seg sm">{["central", "manager"].map((m) => <button key={m} type="button" disabled={ro} aria-pressed={x.ucs_mode === m} onClick={() => onChange({ ucs_mode: m })}>{m === "central" ? "UCS Central" : "UCS Manager"}</button>)}</div>
        </Field>
      )}
      {urlScheme(x.url) === "https" && <label className="chk set-insecure">
        <input type="checkbox" checked={x.insecure} disabled={ro} onChange={(e) => onChange({ insecure: e.target.checked })} /> Skip certificate check (lab only)
      </label>}
      {!ro && (
        <div className="set-rm">
          {sure ? (
            <span className="fadein">Remove {x.name || "this source"}? <button className="btn xs danger" onClick={onRemove}>Remove</button> <button className="btn xs" onClick={() => setSure(false)}>Keep</button></span>
          ) : <button className="more" onClick={() => setSure(true)}>Remove source</button>}
        </div>
      )}
    </div>
  );
}

// ---------- Thresholds ----------

const TH: { title: string; note: string; rows: { label: string; warn: ThKey; bad?: ThKey; unit: string }[] }[] = [
  { title: "Slow", note: "A VM or storage group is slow when both are true.", rows: [
    { label: "Write latency at least", warn: "slow_ms", unit: "ms" },
    { label: "And times its 4-week normal", warn: "slow_ratio", unit: "×" },
    { label: "IOPS jump that means the workload grew", warn: "iops_jump", unit: "× normal" },
  ] },
  { title: "Normal for this hour", note: "Compared with the same hour of the week over 5 weeks. Off normal also needs the slow limit above.", rows: [
    { label: "Anomaly score at least", warn: "anomaly_z", unit: "spreads" },
    { label: "History before an object has a normal", warn: "learn_days", unit: "days (under 7: per hour of day)" },
  ] },
  { title: "Capacity", note: "Sudden growth in 3 hours (and 4× the usual), and PVC fullness from OpenShift.", rows: [
    { label: "Pool grew at least", warn: "surge_tb", unit: "TB" },
    { label: "Or at least", warn: "surge_pct", unit: "% of the pool" },
    { label: "PVC full at", warn: "pvc_full_pct", unit: "%" },
    { label: "PVC barely used under", warn: "pvc_empty_pct", unit: "%" },
    { label: "When at least", warn: "pvc_empty_gib", unit: "GB" },
  ] },
  { title: "Switch ports", note: "Cisco congestion guidance.", rows: [
    { label: "Port use", warn: "port_warn", bad: "port_bad", unit: "% of line rate" },
    { label: "TxWait (no credits)", warn: "txwait_warn", bad: "txwait_bad", unit: "% of time" },
  ] },
  { title: "PowerMax front end", note: "Dell planning figures.", rows: [
    { label: "FE port busy", warn: "fe_busy_warn", bad: "fe_busy_bad", unit: "%" },
    { label: "FE director busy", warn: "dir_busy_warn", bad: "dir_busy_bad", unit: "%" },
    { label: "Director queue depth", warn: "queue_warn", bad: "queue_bad", unit: "%" },
    { label: "Time over host I/O limit", warn: "io_limit_warn", bad: "io_limit_bad", unit: "% of time" },
  ] },
];

function ThresholdsTab({ s, ro, save, reset }: { s: Settings; ro: boolean; save: (v: Thresholds) => Promise<boolean>; reset: ReactNode }) {
  const d = useDraft(s.thresholds, "thresholds");
  const isDefault = same(d.draft, s.defaults);
  const inp = (k: ThKey, label: string) => {
    const off = d.draft[k] !== s.defaults[k];
    return (
      <span className={`set-num${off ? " off" : ""}`}>
        <input className="inp sm" type="number" step="any" min={0} aria-label={label} value={d.draft[k]} disabled={ro}
          onChange={(e) => d.setDraft({ ...d.draft, [k]: Number(e.target.value) })}
          onBlur={(e) => { if (e.target.value === "" || Number(e.target.value) === 0) d.setDraft({ ...d.draft, [k]: s.defaults[k] }); }} />
        {off && <button className="more" title="Back to default" disabled={ro} onClick={() => d.setDraft({ ...d.draft, [k]: s.defaults[k] })}>{s.defaults[k]}</button>}
      </span>
    );
  };
  return (
    <section className="pn">
      <div className="ph">
        <h2>Thresholds</h2>
        <div className="tools">
          {reset}
          {!ro && !isDefault && <button className="btn xs" onClick={() => d.setDraft(s.defaults)}>All defaults</button>}
        </div>
      </div>
      <div className="set-th">
        {TH.map((g) => (
          <div key={g.title} className="set-thg">
            <h3>{g.title} <small>{g.note}</small></h3>
            <table>
              <thead><tr><th /><th className="n">{g.rows.some((r) => r.bad) ? "Warning" : "Value"}</th>{g.rows.some((r) => r.bad) && <th className="n">Bad</th>}<th /></tr></thead>
              <tbody>
                {g.rows.map((r) => (
                  <tr key={r.warn}>
                    <td>{r.label}</td>
                    <td className="n">{inp(r.warn, `${r.label}, ${r.bad ? "warning" : "value"} (${r.unit})`)}</td>
                    {g.rows.some((x) => x.bad) && <td className="n">{r.bad ? inp(r.bad, `${r.label}, bad (${r.unit})`) : null}</td>}
                    <td className="muted">{r.unit}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ))}
      </div>
      {!isDefault && <p className="note pad">Click the number next to a changed value to go back to its default.</p>}
      <SaveBar dirty={d.dirty} busy={d.busy} what="Thresholds changed" onDiscard={d.discard} onSave={() => d.run(save)} />
    </section>
  );
}

// ---------- Owners ----------

/** Go RE2 and JS regexps agree on the simple patterns owner rules use. */
function tryOwner(rules: OwnerRule[], name: string, on: string): string {
  for (const r of rules) {
    if ((r.On || "group") !== on) continue;
    let re: RegExp;
    try { re = new RegExp(r.Match); } catch { continue; }
    const m = name.match(re);
    if (!m) continue;
    const tpl = r.Owner || (m.length > 1 ? "$1" : "$0");
    return tpl.replace(/\$\{?(\d+)\}?/g, (_, i) => m[Number(i)] ?? "").replace(/\$\{name\}/g, name) || "(empty)";
  }
  return "";
}

const noExpiries: Expiry[] = [];

// End dates (docs/expiry.md): licences and contracts; Home and the brief warn at 60, 30 and 7 days.
function DatesTab({ s, ro, save, reset }: { s: Settings; ro: boolean; save: (v: Expiry[]) => Promise<boolean>; reset: ReactNode }) {
  const d = useDraft(s.expiries ?? noExpiries, "expiries");
  const upd = (i: number, p: Partial<Expiry>) => d.setDraft(d.draft.map((r, j) => (j === i ? { ...r, ...p } : r)));
  return (
    <section className="pn">
      <div className="ph">
        <h2>End dates <span className="count">{d.draft.length}</span></h2>
        <div className="tools">
          {reset}
          {!ro && <button className="btn xs" onClick={() => d.setDraft([...d.draft, { name: "", kind: "licence", ends: "" }])}>+ Add</button>}
        </div>
      </div>
      <p className="note pad">Source certificates are read by SANset itself and listed on the <Link to="/sources#expiries">Sources</Link> page.</p>
      {d.draft.length === 0 ? <p className="empty">No licences or contracts listed.</p> : (
        <table className="set-own">
          <thead><tr><th>Name</th><th style={{ width: 170 }}>Kind</th><th style={{ width: 160 }}>Ends</th><th>Note</th><th style={{ width: 50 }} /></tr></thead>
          <tbody>
            {d.draft.map((r, i) => (
              <tr key={i} className="fadein">
                <td><input className={`inp sm${r.name.trim() ? "" : " bad"}`} value={r.name} disabled={ro} placeholder="PowerMax ProSupport" aria-label={`End date ${i + 1} name`} onChange={(e) => upd(i, { name: e.target.value })} /></td>
                <td>
                  <select className="sel sm" value={r.kind || "other"} disabled={ro} aria-label={`End date ${i + 1} kind`} onChange={(e) => upd(i, { kind: e.target.value })}>
                    <option value="licence">Licence</option><option value="support">Support contract</option><option value="certificate">Certificate</option><option value="other">Other</option>
                  </select>
                </td>
                <td><input className={`inp sm${r.ends ? "" : " bad"}`} type="date" value={r.ends} disabled={ro} aria-label={`End date ${i + 1} ends`} onChange={(e) => upd(i, { ends: e.target.value })} /></td>
                <td><input className="inp sm" value={r.note ?? ""} disabled={ro} aria-label={`End date ${i + 1} note`} onChange={(e) => upd(i, { note: e.target.value })} /></td>
                <td className="n">{!ro && <button className="btn xs danger" aria-label="Remove" onClick={() => d.setDraft(d.draft.filter((_, j) => j !== i))}>✕</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <SaveBar dirty={d.dirty} busy={d.busy} what="End dates changed" onDiscard={d.discard} onSave={() => d.run(save)} />
    </section>
  );
}

function OwnersTab({ s, ro, save, reset }: { s: Settings; ro: boolean; save: (v: OwnerRule[]) => Promise<boolean>; reset: ReactNode }) {
  const d = useDraft(s.owners, "owners");
  const [probe, setProbe] = useState("SG_ORA_PROD");
  const [probeOn, setProbeOn] = useState("group");
  const upd = (i: number, p: Partial<OwnerRule>) => d.setDraft(d.draft.map((r, j) => (j === i ? { ...r, ...p } : r)));
  const move = (i: number, by: number) => {
    const n = [...d.draft];
    const [r] = n.splice(i, 1);
    n.splice(i + by, 0, r);
    d.setDraft(n);
  };
  const bad = (re: string) => { try { new RegExp(re); return false; } catch { return true; } };
  const got = tryOwner(d.draft, probe, probeOn);
  return (
    <section className="pn">
      <div className="ph">
        <h2>Capacity owners <span className="count">{d.draft.length} rule{d.draft.length === 1 ? "" : "s"}</span></h2>
        <div className="tools">
          {reset}
          {!ro && <button className="btn xs" onClick={() => d.setDraft([...d.draft, { Match: "", On: "group", Owner: "" }])}>+ Add rule</button>}
        </div>
      </div>
      <p className="note pad" title="With no match, the owner is whoever uses the storage (vSphere cluster or OpenShift namespace).">First matching rule names the owner.</p>
      {d.draft.length === 0 ? <p className="empty">No rules: owners come from who uses the storage.</p> : (
        <table className="set-own">
          <thead><tr><th style={{ width: 36 }}>#</th><th>Pattern (regular expression)</th><th style={{ width: 150 }}>Match on</th><th style={{ width: 180 }}>Owner</th><th style={{ width: 110 }} /></tr></thead>
          <tbody>
            {d.draft.map((r, i) => (
              <tr key={i} className="fadein">
                <td className="muted">{i + 1}</td>
                <td><input className={`inp sm mono${bad(r.Match) || !r.Match ? " bad" : ""}`} value={r.Match} disabled={ro} placeholder="^SG_([A-Z0-9]+)_" aria-label={`Rule ${i + 1} pattern`} onChange={(e) => upd(i, { Match: e.target.value })} /></td>
                <td>
                  <select className="sel sm" value={r.On || "group"} disabled={ro} aria-label={`Rule ${i + 1} matches on`} onChange={(e) => upd(i, { On: e.target.value === "group" ? "" : e.target.value })}>
                    <option value="group">Storage group</option><option value="cluster">Cluster</option><option value="namespace">Namespace</option>
                  </select>
                </td>
                <td><input className="inp sm mono" value={r.Owner} disabled={ro} placeholder="$1" aria-label={`Rule ${i + 1} owner`} onChange={(e) => upd(i, { Owner: e.target.value })} /></td>
                <td className="n set-acts">
                  {!ro && <>
                    <button className="btn xs" aria-label="Move up" disabled={i === 0} onClick={() => move(i, -1)}>↑</button>
                    <button className="btn xs" aria-label="Move down" disabled={i === d.draft.length - 1} onClick={() => move(i, 1)}>↓</button>
                    <button className="btn xs danger" aria-label="Remove rule" onClick={() => d.setDraft(d.draft.filter((_, j) => j !== i))}>✕</button>
                  </>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <div className="set-try">
        <span>Try a name</span>
        <select className="sel sm" value={probeOn} onChange={(e) => setProbeOn(e.target.value)} aria-label="Name kind">
          <option value="group">Storage group</option><option value="cluster">Cluster</option><option value="namespace">Namespace</option>
        </select>
        <input className="inp sm mono" value={probe} onChange={(e) => setProbe(e.target.value)} aria-label="Name to try" />
        <span aria-live="polite">→ {got ? <b>{got}</b> : <span className="muted">no rule matches, owner is who uses it</span>}</span>
      </div>
      <SaveBar dirty={d.dirty} busy={d.busy} what="Owner rules changed" onDiscard={d.discard} onSave={() => d.run(save)} />
    </section>
  );
}

// ---------- Golden config rules ----------

const noGolden: GoldenRule[] = [];

function GoldenTab({ s, ro, save, reset }: { s: Settings; ro: boolean; save: (v: GoldenRule[]) => Promise<boolean>; reset: ReactNode }) {
  const d = useDraft(s.golden ?? noGolden, "golden");
  const upd = (i: number, p: Partial<GoldenRule>) => d.setDraft(d.draft.map((r, j) => (j === i ? { ...r, ...p } : r)));
  const defs = s.golden_defaults ?? [];
  return (
    <section className="pn">
      <div className="ph">
        <h2>Golden rules <span className="count">{d.draft.length ? `${d.draft.length} rule${d.draft.length === 1 ? "" : "s"}` : "built-in"}</span></h2>
        <div className="tools">
          {reset}
          {!ro && d.draft.length === 0 && <button className="btn xs" onClick={() => d.setDraft(defs.map((r) => ({ ...r })))}>Start from the built-in rules</button>}
          {!ro && <button className="btn xs" onClick={() => d.setDraft([...d.draft, { name: "", match: "", fabric: "" }])}>+ Add rule</button>}
        </div>
      </div>
      <p className="note pad">Every switch in scope must have the same lines under the config lines that start with the text below (and their sub-lines). The most common set is the reference. Read from the daily config backup; see Switch configs.</p>
      {d.draft.length === 0 ? (
        <p className="empty">No rules set: the built-in ones apply ({defs.map((r) => r.name).join(", ")}).</p>
      ) : (
        <table className="set-own">
          <thead><tr><th style={{ width: 36 }}>#</th><th>Name</th><th>Lines starting with</th><th style={{ width: 150 }}>Scope</th><th style={{ width: 50 }} /></tr></thead>
          <tbody>
            {d.draft.map((r, i) => (
              <tr key={i} className="fadein">
                <td className="muted">{i + 1}</td>
                <td><input className={`inp sm${!r.name.trim() ? " bad" : ""}`} value={r.name} disabled={ro} placeholder="Same port-monitor policy" aria-label={`Rule ${i + 1} name`} onChange={(e) => upd(i, { name: e.target.value })} /></td>
                <td><input className={`inp sm mono${!r.match.trim() ? " bad" : ""}`} value={r.match} disabled={ro} placeholder="port-monitor" aria-label={`Rule ${i + 1} match`} onChange={(e) => upd(i, { match: e.target.value })} /></td>
                <td>
                  <select className="sel sm" value={r.fabric ?? ""} disabled={ro} aria-label={`Rule ${i + 1} scope`} onChange={(e) => upd(i, { fabric: e.target.value })}>
                    <option value="">Both fabrics</option><option value="A">Fabric A</option><option value="B">Fabric B</option>
                  </select>
                </td>
                <td className="n set-acts">{!ro && <button className="btn xs danger" aria-label="Remove rule" onClick={() => d.setDraft(d.draft.filter((_, j) => j !== i))}>✕</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <SaveBar dirty={d.dirty} busy={d.busy} what="Golden rules changed" onDiscard={d.discard} onSave={() => d.run(save)} />
    </section>
  );
}

// ---------- AI ----------

function AITab({ s, ro, save, reset }: { s: Settings; ro: boolean; save: (v: AISetting) => Promise<boolean>; reset: ReactNode }) {
  const d = useDraft(s.ai, "ai");
  return (
    <section className="pn">
      <div className="ph"><h2>AI gateway</h2><div className="tools">{reset}</div></div>
      <div className="set-form set-ai">
        <Field label="Gateway URL" hint="Anthropic Messages API on site; empty = no model (SANset's own answers)" wide>
          <input className="inp sm" value={d.draft.base_url} disabled={ro} placeholder="https://ai-gateway.corp.local" onChange={(e) => d.setDraft({ ...d.draft, base_url: e.target.value })} />
        </Field>
        <Field label="Model" hint="the name your gateway knows">
          <input className="inp sm" value={d.draft.model} disabled={ro} placeholder="claude-opus-5-5" onChange={(e) => d.setDraft({ ...d.draft, model: e.target.value })} />
        </Field>
        <Field label="Key" group>
          <div><span className={`tag ${s.ai_key ? "ok" : "info"}`} title={s.ai_key ? "api.ai.key_file in config.yaml" : "Fine for a gateway that takes no key"}>{s.ai_key ? "set in config.yaml" : "none"}</span></div>
        </Field>
        {s.ai_key && <Field label="Key header" group><div className="seg sm">{["x-api-key", "bearer"].map((h) => <button key={h} type="button" disabled={ro} aria-pressed={(d.draft.key_header || "x-api-key") === h} onClick={() => d.setDraft({ ...d.draft, key_header: h })}>{h}</button>)}</div>
        </Field>}
        <Field label="AI" group hint="off: SANset's own answers everywhere, no model call">
          <div className="seg sm">{[false, true].map((v) => <button key={String(v)} type="button" disabled={ro} aria-pressed={!!d.draft.off === v} onClick={() => d.setDraft({ ...d.draft, off: v })}>{v ? "off" : "on"}</button>)}</div>
        </Field>
        {!d.draft.off && <Field label="Features" group wide hint="unticked: SANset's own answer for that feature">
          <div className="set-ai-feat">{AI_FEATURES.map((f) => {
            const offs = d.draft.disabled_features ?? [];
            const on = !offs.includes(f.key);
            return <label key={f.key} className="chk"><input type="checkbox" disabled={ro} checked={on} onChange={() => d.setDraft({ ...d.draft, disabled_features: on ? [...offs, f.key].sort() : offs.filter((x) => x !== f.key) })} /> {f.label}</label>;
          })}</div>
        </Field>}
        {d.draft.base_url.startsWith("https://") && <Field label="Certificate" group><div className="seg sm">{[false, true].map((v) => <button key={String(v)} type="button" disabled={ro} aria-pressed={!!d.draft.insecure_skip_verify === v} onClick={() => d.setDraft({ ...d.draft, insecure_skip_verify: v })}>{v ? "don't check" : "check"}</button>)}</div>
        </Field>}
      </div>
      {/* "AI on" with no gateway calls nothing: say so, so on does not read as "a model answers". */}
      {!d.draft.off && !d.draft.base_url.trim() && <p className="note pad" role="status" style={{ margin: 0, color: "var(--ink)", fontWeight: 600 }}>No gateway set: SANset's own answers are used.</p>}
      <p className="note pad" title="The key and its CA stay in config.yaml and the Secret.">Applies within a minute, no restart. A gateway with no key works; without a CA file in config.yaml an https:// gateway needs "don't check".</p>
      <SaveBar dirty={d.dirty} busy={d.busy} what="AI gateway changed" onDiscard={d.discard} onSave={() => d.run(save)} />
    </section>
  );
}

// ---------- Sign-in ----------

// Every allowed / admin group is edited as a list, one per line (a DN has commas).
const authOf = (a: AuthView): AuthSetting => ({ ldap_urls: a.ldap_urls, domain: a.domain, group: a.group, admin_group: a.admin_group,
  groups: a.groups?.length ? a.groups : a.group ? [a.group] : [], admin_groups: a.admin_groups?.length ? a.admin_groups : a.admin_group ? [a.admin_group] : [],
  netbios_domain: a.netbios_domain ?? "", base_dn: a.base_dn, start_tls: a.start_tls, ca_file: a.ca_file,
  insecure_skip_verify: !!a.insecure_skip_verify, allow_plain_ldap: !!a.allow_plain_ldap });

/** Save needs a working test sign-in by a member of the new admin group, so nobody locks the admins out. The password is sent, never kept. */
function SignInTab({ s, save }: { s: Settings; save: (v: AuthSetting & { test_user: string; test_password: string }) => Promise<boolean> }) {
  const server = useMemo(() => authOf(s.auth), [s.auth]);
  const d = useDraft(server, "signin");
  const ro = !s.auth.can_edit;
  const [user, setUser] = useState("");
  const [pw, setPw] = useState("");
  const [ok, setOk] = useState(""); // the fields and user that passed the test
  const [msg, setMsg] = useState<{ text: string; bad?: boolean } | null>(null);
  const [busy, setBusy] = useState(false);
  const key = JSON.stringify([d.draft, user]);
  const tested = ok === key && pw !== "";
  const set = (p: Partial<AuthSetting>) => d.setDraft({ ...d.draft, ...p });
  const urls = d.draft.ldap_urls.map((u) => u.trim()).filter(Boolean);
  const plainURL = urls.some((u) => u.startsWith("ldap://"));
  // TLS is used by ldaps:// URLs, and by ldap:// ones with StartTLS.
  const tls = urls.some((u) => u.startsWith("ldaps://")) || (plainURL && d.draft.start_tls) || urls.length === 0;
  const list = (k: "groups" | "admin_groups", ph: string) => (
    <textarea className="inp sm" rows={2} spellCheck={false} disabled={ro} value={d.draft[k].join("\n")} placeholder={ph}
      onChange={(e) => { const v = e.target.value.split("\n"); set(k === "groups" ? { groups: v, group: v.map((x) => x.trim()).find(Boolean) ?? "" } : { admin_groups: v, admin_group: v.map((x) => x.trim()).find(Boolean) ?? "" }); }} />
  );
  const txt = (k: "domain" | "netbios_domain" | "base_dn" | "ca_file", ph: string) => (
    <input className="inp sm" value={d.draft[k]} placeholder={ph} disabled={ro} onChange={(e) => set({ [k]: e.target.value })} />
  );
  const test = async () => {
    setBusy(true); setMsg(null); setOk("");
    try {
      const r = await fetch("/api/settings/auth/test", {
        method: "POST", headers: { "Content-Type": "application/json", Accept: "application/json" },
        body: JSON.stringify({ version: s.version, value: { ...d.draft, test_user: user, test_password: pw } }),
      });
      const j = await r.json();
      if (!r.ok) throw new ApiError(r.status, j.Error ?? `HTTP ${r.status}`);
      setOk(key);
      setMsg({ text: `${j.name || j.user} signed in and is an admin. You can save.` });
    } catch (e) {
      setMsg({ text: (e as Error).message, bad: true });
    }
    setBusy(false);
  };
  const doSave = async () => {
    setBusy(true);
    if (await save({ ...d.draft, test_user: user, test_password: pw })) { setPw(""); setOk(""); setMsg(null); }
    setBusy(false);
  };
  return (
    <section className="pn">
      <div className="ph"><h2>Sign-in</h2><div className="tools"><span className={`tag ${s.auth.on ? "ok" : "info"}`}>{s.auth.on ? "on" : "off"}</span></div></div>
      {ro && s.auth.why && <p className="note pad">{s.auth.why}</p>}
      <div className="set-form mdb-form">
        <Field label="LDAP URLs" hint="one per line, tried in order; ldaps:// or ldap://" wide>
          <textarea className="inp sm mono" rows={2} spellCheck={false} disabled={ro} value={d.draft.ldap_urls.join("\n")} placeholder={"ldaps://dc1.corp.local:636\nldaps://dc2.corp.local:636"}
            onChange={(e) => set({ ldap_urls: e.target.value.split("\n") })} />
        </Field>
        <Field label="Domain" hint="SANset binds as user@domain">{txt("domain", "corp.local")}</Field>
        <Field label="Short domain name" hint={"CORP in CORP\\user; empty = read from AD"}>{txt("netbios_domain", "CORP")}</Field>
        <Field label="Allowed groups" hint="one per line, name or full DN; any one lets you in">{list("groups", "SANset Users\nStorage Team")}</Field>
        <Field label="Admin groups" hint="one per line; may change settings">{list("admin_groups", "SANset Admins")}</Field>
        <Field label="Base DN" hint="empty = from domain">{txt("base_dn", "DC=corp,DC=local")}</Field>
        {plainURL && <Field label="ldap:// URLs" group>
          <div className="seg sm">{([["tls", "StartTLS"], ["plain", "plain, no TLS"]] as const).map(([k, t]) => <button key={k} type="button" disabled={ro}
            aria-pressed={k === "tls" ? d.draft.start_tls : !d.draft.start_tls && d.draft.allow_plain_ldap}
            onClick={() => set(k === "tls" ? { start_tls: true, allow_plain_ldap: false } : { start_tls: false, allow_plain_ldap: true })}>{t}</button>)}</div>
        </Field>}
        {tls && <Field label="Certificate" group>
          <div className="seg sm">{[false, true].map((v) => <button key={String(v)} type="button" disabled={ro} aria-pressed={d.draft.insecure_skip_verify === v} onClick={() => set({ insecure_skip_verify: v })}>{v ? "don't check" : "CA file"}</button>)}</div>
        </Field>}
        {tls && !d.draft.insecure_skip_verify && <Field label="CA file" hint="under /etc/sanset/ca or the secrets folder">{txt("ca_file", "/etc/sanset/ca/ad-ca.pem")}</Field>}
      </div>
      {!ro && <div className="set-form mdb-form">
        <Field label="Test user" hint="must be in an admin group">
          <input className="inp sm" value={user} autoComplete="off" placeholder="jdoe" onChange={(e) => setUser(e.target.value)} />
        </Field>
        <Field label="Password" hint="used once, never stored">
          <input className="inp sm" type="password" value={pw} autoComplete="new-password" onChange={(e) => setPw(e.target.value)} />
        </Field>
        <Field label=" " group>
          <button className="btn sm" disabled={busy || !user || !pw} onClick={test}>{busy ? "Testing…" : "Test sign-in"}</button>
        </Field>
      </div>}
      {!tls && plainURL && d.draft.allow_plain_ldap && <p className="note pad"><span className="tag warn">no TLS</span> Plain LDAP: passwords cross the network unencrypted. Use only if your DCs offer no TLS.</p>}
      {tls && d.draft.insecure_skip_verify && <p className="note pad">Encrypted, but the DC certificate is not checked. Add a CA file later to check it.</p>}
      {msg && <p className={`note pad${msg.bad ? " crit" : ""}`} role="status">{msg.text}</p>}
      <p className="note pad">Applies at once. Signed-in people stay signed in until their session ends.</p>
      {!ro && (d.dirty || tested) && (
        <div className="set-bar" role="region" aria-label="Unsaved changes">
          <span>{tested ? "Sign-in tested" : "Test sign-in before saving"}</span>
          <button className="btn sm" onClick={() => { d.discard(); setOk(""); setMsg(null); }} disabled={busy}>Discard</button>
          <button className="btn sm primary" onClick={doSave} disabled={busy || !tested}>{busy ? "Saving…" : "Save"}</button>
        </div>
      )}
    </section>
  );
}

// ---------- System and history ----------

function SystemTab({ s }: { s: Settings }) {
  const groups = [...new Set(s.fixed.map((f) => f.group))];
  return (
    <>
    <UpgradeSection />
    <section className="pn">
      <div className="ph"><h2>System</h2></div>
      <table className="set-sys">
        <tbody>
          {groups.map((g) => s.fixed.filter((f) => f.group === g).map((f, i) => (
            <tr key={g + f.name}>
              <th scope="row">{i === 0 ? g : ""}</th>
              <td>{f.name}</td>
              <td className={f.value === "off" || f.value === "not set" ? "muted" : "mono"}>{f.value}</td>
            </tr>
          )))}
        </tbody>
      </table>
    </section>
    </>
  );
}

function HistoryTab({ s }: { s: Settings }) {
  return (
    <section className="pn">
      <div className="ph"><h2>History <span className="count">{s.history.length}</span></h2></div>
      {s.history.length === 0 ? <p className="empty">No changes made here yet. Everything comes from config.yaml.</p> : (
        <ol className="set-hist">
          {s.history.map((h, i) => (
            <li key={i}>
              <time dateTime={h.at}>{fmtDateTime(h.at)}</time>
              <b>{h.user}</b>
              <span>{h.what}</span>
            </li>
          ))}
        </ol>
      )}
    </section>
  );
}

/** The source's state as the collector last saw it, with the reason and the last success in the tooltip and, when it is not working, under the name. */
function SrcStateTag({ type, s }: { type: string; s?: SourceStatus }) {
  if (!s) return null;
  const cls = s.Status === "failing" ? "crit" : s.Status === "late" ? "warn" : s.Status === "healthy" ? "ok" : "info";
  const last = s.LastSuccess ? `last success ${lastSuccessText(s.LastSuccess)}` : "no success yet";
  const tip = [s.Why, s.Error && !s.Why?.includes(s.Error) && s.Error, s.Hint && `Check: ${s.Hint}`, last].filter(Boolean).join(". ");
  const bad = s.Status === "failing" || s.Status === "late";
  return (
    <>
      <Link to={`/sources?open=${type}`} className={`tag ${cls} set-t`} title={tip}>{srcState(s)}</Link>
      {bad && <small className="muted set-clamp" title={tip}>{s.Error || s.Why}{s.Error || s.Why ? "; " : ""}{last}</small>}
    </>
  );
}

// ---------- PowerMax telemetry (docs/powermax-telemetry.md) ----------

const PERF_MODES: [string, string][] = [["poll", "Poll"], ["telemetry", "Telemetry"], ["auto", "Auto"]];
const perfHint: Record<string, string> = {
  poll: "Unisphere REST every 5 min (the 10.5 bulk read where offered)",
  telemetry: "the arrays' own OpenTelemetry stream; Unisphere again when it stops for 2 intervals",
  auto: "the stream where a 10.5 array sends one, else Unisphere",
};
const overText = (m?: Record<string, string>) => Object.entries(m ?? {}).map(([a, v]) => `${a}=${v}`).join(", ");
function parseOver(t: string): Record<string, string> | undefined {
  const out: Record<string, string> = {};
  for (const part of t.split(",")) {
    const [a, v] = part.split("=").map((y) => y.trim());
    if (a && v) out[a] = v.toLowerCase();
  }
  return Object.keys(out).length ? out : undefined;
}

/** Where a Unisphere source's performance numbers come from, and per-array overrides. */
function PerfSourceFields({ x, ro, onChange }: { x: SourceSetting; ro: boolean; onChange: (p: Partial<SourceSetting>) => void }) {
  const mode = x.perf_source || "poll";
  const [text, setText] = useState(overText(x.perf_source_arrays));
  const bad = text.split(",").map((p) => p.trim()).filter((p) => p && !/^[^=\s]+\s*=\s*(poll|telemetry|auto)$/i.test(p));
  return (<>
    <Field label="Performance numbers" hint={perfHint[mode] + ". Arrays below PowerMaxOS 10.5 always poll"} group>
      <div className="seg sm">{PERF_MODES.map(([v, label]) => <button key={v} type="button" disabled={ro} aria-pressed={mode === v} onClick={() => onChange({ perf_source: v === "poll" ? "" : v })}>{label}</button>)}</div>
    </Field>
    <Field label="Per array" hint={bad.length ? `use serial=poll, telemetry or auto (not: ${bad.join(", ")})` : "serial=mode, comma separated; empty = all arrays as above"} wide>
      <input className="inp sm" value={text} disabled={ro} placeholder="000197900123=poll, 000197900456=telemetry"
        onChange={(e) => { setText(e.target.value); onChange({ perf_source_arrays: parseOver(e.target.value) }); }} />
    </Field>
  </>);
}
