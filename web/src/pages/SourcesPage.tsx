import { problemLines } from "../srcproblems";
import { smooth } from "../base";
import { Fragment, useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { agoText, intervalText, lastSuccessText, SOURCE_TYPES, sourcesQ } from "../sourceview";
import { Link, useLocation } from "react-router-dom";
import { api, lists, fmtDate, fmtDateTime, num, srcName, type Expiries, type FieldsSet, type SourceFields, type SourceStatus } from "../api";
import { numbersAge } from "../stalelate";
import { useUrlState } from "../components/urlState";
import { ErrLine, Failed, Loading } from "../components/Status";
import { ageText, StaleNote, useFreshness } from "../components/Stale";
import type { SourceAge } from "../api";
import "./home.css";
import { Purpose } from "../components/Purpose";
import { feeds } from "../srcfeeds";
import { sourceEditLink } from "./settingsnav";
import { feedsMayBeOld, groupByReason, pausedNote, srcState } from "../srcstate";
import { PowerMaxTelemetry } from "./SourcesTelemetry";
import { EmptyIcon } from "../components/PagedTable";

const typeName = SOURCE_TYPES;
const how: Record<string, string> = {
  aria: "Suite API bulk stats: average and 20 s peak",
  unisphere: "Enhanced REST API, one session each, after each interval closes",
  mds: "NX-API, one call per switch, 25 s apart; zones hourly",
  powerflex: "Gateway REST, one stats call per system",
  openshift: "Kubernetes API, PVs and pods, paged",
  ucs: "XML API, read-only login",
  kuparashit: "esx, vms and ds JSON exports; rebuilt on change",
  vcenter: "One session; inventory changes and 20 s stats every 5 min",
  vast: "VMS REST API (version found on its own), inventory hourly, analytics per interval",
};
const statusTag: Record<string, string> = { healthy: "ok", late: "warn", failing: "crit", unknown: "info", paused: "info" };
// "partial": numbers flow, a part is missing or old (zones not read, inventory 3 h old); Why says which.
statusTag.partial = "warn";

// What each system needs: condensed from the plan and the mockup.
const needs: [string, string, string, string, string][] = [
  ["vCenter", "6.7 or later (7, 8, 9)", "Read-only role", "443", "Optional, instead of or with Aria and kuparashit: VMs, hosts, paths, HBAs and 20 s VM stats. One session, about 35 calls a minute."],
  ["Aria Operations", "8.x (VCF Operations 9)", "Read-only user", "443", "Collects the 20 s peak too (5 min values are averages). No per-path I/O."],
  ["Unisphere for PowerMax", "10.1 or later", "Monitor role", "8443", "Max 5 clients and 50 GET/s each. Register arrays for real-time stats."],
  ["ONTAP", "9.11.1 or later", "readonly role", "443", "Read by Harvest, REST collectors only."],
  ["PowerFlex", "4.x (3.x works)", "Monitor user", "443", "Not FC: volumes map to SDCs, not zones."],
  ["Cisco MDS", "NX-OS 9.x", "network-operator role", "8443", "Needs feature nxapi. Upgrade 8.4(2) first: enabling it can hang."],
  ["UCS Central", "2.x (or UCSM 4.x)", "Read-only", "443", "aaaLogin, configResolveClass, aaaLogout only."],
  ["OpenShift", "4.x", "Service account, get/list PVs and pods", "6443", "Token from a mounted file."],
];

// Server reasons and intervals say "21m" or "3h"; the page says "21 min" and "3 h" everywhere else.
const why = (w: string) => w.replace(/\b(\d+)m\b/g, "$1 min").replace(/\b(\d+)h\b/g, "$1 h").replace(/\b(\d+)s\b/g, "$1 s");

// PowerFlex answers "DellEMC PowerFlex Version: R4_6.0.0"; the column says Version already.
const verText = (v?: string) => (v ?? "").replace(/^DellEMC PowerFlex Version:\s*/i, "");

/** "cert 20 days" under the version, coloured from 60 days (docs/expiry.md). */
function CertDays({ end }: { end: number }) {
  const d = Math.floor((end - Date.now() / 1000) / 86400);
  const cls = d <= 7 ? "crit" : d <= 30 ? "warn" : "";
  return <small className={cls ? undefined : "muted"} style={{ display: "block" }} title={`TLS certificate ends ${fmtDate(end * 1000)}`}>
    {cls ? <span className={`tag ${cls}`}>{d < 0 ? "cert ended" : `cert ${d} days`}</span> : `cert ${d} days`}
  </small>;
}

const lvlTag: Record<string, string> = { crit: "crit", warn: "warn", note: "info", ok: "ok" };

/** Source answers that changed shape (docs/drift.md): one line per change. */
function Drift({ all, show }: { all: SourceStatus[]; show: (x: SourceStatus) => void }) {
  // Each change keeps its source, so the Source cell opens that source's row in Collectors.
  const [full, setFull] = useState(false);
  const rank = (d: { Severity: string }) => (d.Severity === "crit" ? 0 : d.Severity === "warn" ? 1 : 2);
  const items = all.flatMap((x) => (x.Drift ?? []).map((d) => ({ ...d, src: x }))).sort((a, b) => rank(a) - rank(b));
  if (!items.length) return null;
  // A site with a dozen MDS releases has 100+ changes: the worst few show, the rest fold.
  const FOLD = 6;
  const rows = full ? items : items.slice(0, FOLD);
  return (
    <section className="pn" aria-labelledby="h-drift">
      <div className="ph"><h2 id="h-drift">Answer changes<span className="count">{items.length}</span></h2><span className="note">Fields SANset reads that are gone or changed type are critical; new fields are notes. <Link to="/checks?open=source_field_drift">Acknowledge in Setup checks</Link></span></div>
      <table className="st-tbl">
        <thead><tr><th>Seen</th><th>Change</th><th>Source</th></tr></thead>
        <tbody>{rows.map((d, i) => (
          <tr key={i}>
            <td style={{ whiteSpace: "nowrap" }}>{fmtDateTime(d.Since)}</td>
            <td><span className={`tag ${d.Severity}`}>{d.Change}{d.Used ? ", used" : ""}</span> {d.Text}</td>
            <td><button type="button" className="linkish" title="Show this source in Collectors" onClick={() => show(d.src)}>{srcName(d.Instance || d.src.Name)}</button></td>
          </tr>
        ))}</tbody>
      </table>
      {items.length > FOLD && <p className="note pad"><button type="button" className="linkish" onClick={() => setFull(!full)}>{full ? `Show the first ${FOLD}` : `Show all ${num(items.length)}`}</button></p>}
    </section>
  );
}

/** What SANset's own certificates are (internal/api/clustercerts.go). */
const OWN_KIND: Record<string, string> = { k3s: "k3s", agent: "upgrade agent", metrics: "metrics", sanset: "SANset", ingress: "ingress" };

/** Expected source fields, checked on the answers the collector reads (docs/field-checks.md). */
const fieldsQ = { queryKey: ["sources", "fields"], queryFn: ({ signal }: { signal: AbortSignal }) => api<FieldsSet>("/api/sources/fields", signal), staleTime: 60_000, retry: false };

/** The fields line under a source: "fields: 41 found, 2 missing (x, y): pages affected: ...". */
function FieldsLine({ f }: { f?: SourceFields }) {
  if (!f || f.Found + f.Missing + f.Empty === 0) return null;
  const main = (f.MissingFields ?? []).some((c) => c.Status === "missing" && (c.Main?.length ?? 0) > 0);
  const bad = f.Missing + f.Empty > 0;
  return (
    <small style={{ display: "block" }} className={bad ? undefined : "muted"} title="Fields, keys and labels SANset expects in this source's answers, checked on the answers it reads anyway">
      {bad && <span className={`tag ${main ? "crit" : "warn"}`}>{main ? "field missing" : "fields"}</span>} {f.Line}
    </small>
  );
}

/** Site assumptions: per source, expected fields missing or read under another spelling. */
function Assumptions({ sets, show, all }: { sets: SourceFields[]; show: (x: SourceStatus) => void; all: SourceStatus[] }) {
  const [full, setFull] = useState(false);
  const checked = sets.filter((f) => f.Found + f.Missing + f.Empty > 0);
  if (!checked.length) return null;
  const off = checked.filter((f) => f.Missing + f.Empty > 0 || f.Alternatives > 0)
    .sort((a, b) => b.Missing - a.Missing || a.Source.localeCompare(b.Source) || a.Instance.localeCompare(b.Instance));
  const FOLD = 8;
  const rows = full ? off : off.slice(0, FOLD);
  const fields = checked.reduce((n, f) => n + f.Found + f.Missing + f.Empty, 0);
  return (
    <section className="pn" aria-labelledby="h-fields">
      <div className="ph"><h2 id="h-fields">Site assumptions<span className="count">{num(off.length)}</span></h2>
        <span className="note">{num(fields)} expected fields on {num(checked.length)} sources, checked about hourly on the answers SANset reads anyway.</span></div>
      {off.length === 0 ? <div className="empty">Every expected field was found.</div> : (
        <table className="st-tbl">
          <thead><tr><th>Source</th><th>Fields</th></tr></thead>
          <tbody>{rows.map((f) => {
            const src = all.find((x) => x.Type === f.Source && x.Name === f.Instance);
            const alts = f.AltFields ?? [];
            return (
              <tr key={`${f.Source}/${f.Instance}`}>
                <td style={{ whiteSpace: "nowrap" }}>{src ? <button type="button" className="linkish" title="Show this source in Collectors" onClick={() => show(src)}>{srcName(f.Instance)}</button> : srcName(f.Instance)}
                  <small className="muted" style={{ display: "block" }}>{typeName[f.Source] ?? f.Source}</small></td>
                <td>
                  <FieldsLine f={f} />
                  {(f.MissingFields?.length ?? 0) > 0 && (
                    <details className="src-detail"><summary>What each missing field empties</summary>
                      <ul className="fld-list">{f.MissingFields!.map((c) => (
                        <li key={c.Field}><code>{c.Field}</code> {c.Status === "empty" ? "comes but is always empty" : "missing"}{c.Pages?.length ? `: ${c.Pages.join(", ")}` : ""}{c.Doc ? <span className="muted"> ({c.Doc})</span> : null}</li>
                      ))}</ul>
                    </details>
                  )}
                  {alts.length > 0 && <small className="muted" style={{ display: "block" }}>read under another spelling: {alts.map((c) => c.Used).join(", ")}</small>}
                </td>
              </tr>
            );
          })}</tbody>
        </table>
      )}
      {off.length > FOLD && <p className="note pad"><button type="button" className="linkish" onClick={() => setFull(!full)}>{full ? `Show the first ${FOLD}` : `Show all ${num(off.length)}`}</button></p>}
    </section>
  );
}

/** Certificates, licences and contracts with their end dates (docs/expiry.md). */
function EndDates() {
  const [{ dates }, set] = useUrlState({ dates: "" });
  const q = useQuery({ queryKey: ["expiries", "all"], queryFn: ({ signal }) => api<Expiries>("/api/expiries?all=1", signal).then((d) => lists(d, "Items")), retry: false });
  const loc = useLocation();
  const drawn = q.isSuccess;
  useEffect(() => {
    if (drawn && loc.hash === "#expiries") requestAnimationFrame(() => document.getElementById("expiries")?.scrollIntoView({ block: "start" }));
  }, [drawn, loc.hash]);
  if (!q.data) return null;
  const d = q.data;
  // Warnings first and always shown; the rest (more than NoteDays left) fold behind "Show all", in the URL.
  const near = d.Items.filter((x) => x.Level !== "ok");
  const later = d.Items.length - near.length;
  const shown = dates === "all" || near.length === 0 ? d.Items : near;
  return (
    <section className="pn" id="expiries" aria-labelledby="h-exp">
      <div className="ph"><h2 id="h-exp">End dates</h2><span className="note" title="Source certificates are read when SANset connects; licences and contracts are entered in Settings.">Certificates, licences and contracts. Warns at {d.NoteDays}, {d.WarnDays} and {d.CritDays} days.</span>
        <Link className="more" to="/settings?tab=dates">Edit licences and contracts</Link></div>
      {d.Error && <p className="note warn">{d.Error}</p>}
      {d.Items.some((x) => x.Own) && <p className="note pad">SANset&apos;s own certificates (k3s, upgrade agent, metrics, HTTPS) are read every hour. SANset never renews them: k3s renews its 12-month certificates only when k3s restarts. How to rotate: docs/expiry.md.</p>}
      {d.Items.length === 0 ? <div className="empty">No end dates known yet.</div> : (
        <table className="st-tbl">
          <thead><tr><th>What</th><th>Kind</th><th>Ends</th><th className="n">Days left</th><th>Note</th></tr></thead>
          <tbody>{shown.map((x, i) => (
            <tr key={i}>
              <td><b>{x.Kind === "certificate" && x.Source && !x.Own ? srcName(x.Name) : x.Name}</b></td>
              <td>{x.Kind}{x.Own ? ` (${OWN_KIND[x.Source ?? ""] ?? "SANset"})` : x.Source ? ` (${typeName[x.Source] ?? x.Source})` : ""}</td>
              <td style={{ whiteSpace: "nowrap" }}>{fmtDate(x.Ends)}</td>
              <td className="n">{x.Level === "ok" ? num(x.DaysLeft) : <span className={`tag ${lvlTag[x.Level]}`}>{x.DaysLeft < 0 ? "ended" : num(x.DaysLeft)}</span>}</td>
              <td className="note">{x.Note}</td>
            </tr>
          ))}</tbody>
        </table>
      )}
      {near.length > 0 && later > 0 && (
        <p className="note pad">
          {dates === "all"
            ? <button type="button" className="linkish" onClick={() => set({ dates: "" })}>Show only the {num(near.length)} ending within {d.NoteDays} days</button>
            : <>{num(later)} more end in over {d.NoteDays} days. <button type="button" className="linkish" onClick={() => set({ dates: "all" })}>Show all {num(d.Items.length)}</button></>}
        </p>
      )}
    </section>
  );
}

// SourceUse is the last hour's calls per minute to one source, with a tag
// when the source said it was busy (429/503) and SANset slowed down.
function SourceUse({ st }: { st: SourceStatus }) {
  if (st.CallsPerMinute == null) return <span className="muted">–</span>;
  const cap = st.MaxCallsPerSecond ? st.MaxCallsPerSecond * 60 : 0;
  const busy = Math.round(st.BusyHour ?? 0);
  return (
    <span title={`${st.CallsPerMinute.toFixed(1)} calls a minute over the last hour${cap ? `, ${Math.round((st.CallsPerMinute / cap) * 100)}% of the cap` : ""}${busy ? `. It answered "busy" ${busy} times; SANset slowed to half rate.` : ""}`}>
      {st.CallsPerMinute < 10 ? st.CallsPerMinute.toFixed(1) : Math.round(st.CallsPerMinute)}
      {busy > 0 && <span className="tag warn" style={{ marginLeft: 6 }}>busy {busy}</span>}
    </span>
  );
}

function Row({ s, age, used, editable, picked, f }: { s: SourceStatus; age?: SourceAge; used: boolean; editable: boolean; picked: boolean; f?: SourceFields }) {
  const bad = s.Status === "failing" || s.Status === "late" || age?.Stale;
  return (
    <tr id={`src-${s.Name}`} className={[bad ? "hot" : "", picked ? "src-picked" : ""].filter(Boolean).join(" ") || undefined}>
      <td title={s.Name !== srcName(s.Name) ? s.Name : undefined}><b>{srcName(s.Name)}</b>
        {editable && <Link className="more src-edit" to={sourceEditLink(s.Name)} aria-label={`Edit ${s.Name} in Settings`}>Edit</Link>}</td>
      <td>
        {verText(s.Version) || <span className="muted">not reported</span>}
        {s.CertExpiry != null && <CertDays end={s.CertExpiry} />}
        {(s.Drift ?? []).some((d) => d.Severity !== "info") && <small style={{ display: "block" }}><span className="tag crit">answer changed</span></small>}
      </td>
      <td>{intervalText(s.Interval)}</td>
      <td>
        <span className={`tag ${statusTag[s.Status] ?? "info"}`}>{srcState(s)}</span> {s.Status !== "paused" && <span title="Last success, site time">{lastSuccessText(s.LastSuccess)}</span>}
        {s.Why && <small className={s.Error ? "src-why" : "muted"} style={{ display: "block" }} title={s.ErrorDetail ? `${s.ErrorDetail}${s.ErrorAt ? ` (${fmtDateTime(s.ErrorAt * 1000)})` : ""}` : undefined}>{why(s.Why)}</small>}
        {s.Hint && <small className="muted" style={{ display: "block" }}><b>Check:</b> {s.Hint}</small>}
        <FieldsLine f={f} />
        {s.ErrorDetail && <details className="src-detail"><summary>Error text</summary><code>{s.ErrorDetail}</code>{s.ErrorAt ? <span className="muted"> at {fmtDateTime(s.ErrorAt * 1000)}</span> : null}</details>}
        {(s.GapBuckets ?? 0) > 0 && (
          <small style={{ display: "block" }} className="muted" title="The gap checker compares stored samples with the source's objects every 5 minutes and asks the source again where it keeps history (Aria, Unisphere)">
            <span className="tag warn">gaps</span> {num(s.GapBuckets!)} five-minute window{s.GapBuckets === 1 ? "" : "s"} short of samples{s.Type === "aria" || s.Type === "unisphere" ? ", refill asked" : ""}
          </small>
        )}
        {(s.Problems?.length ?? 0) > 0 && !s.Why?.includes("partly working:") && ( // Why already lists the problems then
          <small style={{ display: "block" }} className="muted" title="Answers or objects left out, kept from the last good read, repaired or refused in the last hour (sanset_source_problems_total)">
            <span className="tag warn">data problems</span> {problemLines(Object.fromEntries(s.Problems!.map((p) => [p.Kind, p.Count]))).slice(0, 4).join(", ")}{s.Problems!.length > 4 ? ` and ${s.Problems!.length - 4} more` : ""} in the last hour
          </small>
        )}
        {age?.AgeSeconds != null && (
          <small style={{ display: "block" }} className={age.Stale ? "src-stale" : "muted"}>
            {age.Stale && <span className="tag warn">stale</span>} numbers {ageText(age.AgeSeconds)} old, limit {ageText(age.LimitSeconds)}
          </small>
        )}
        {!age?.Stale && age?.LateVCs && Object.keys(age.LateVCs).length > 0 && (
          <small style={{ display: "block" }} className="src-stale">
            <span className="tag warn">stale</span> no new numbers for {Object.entries(age.LateVCs).sort(([a], [b]) => a.localeCompare(b)).map(([vc, sec]) => `${vc} (${ageText(sec)})`).join(", ")}: check its vCenter adapter in Aria
          </small>
        )}
      </td>
      <td className="n">{s.Duration === null ? "" : `${s.Duration.toFixed(1)} s`}</td>
      <td className="n">{s.Objects === null ? "" : num(Math.round(s.Objects))}</td>
      <td className="n">{s.Calls === null ? "" : num(Math.round(s.Calls))}</td>
      {used && <td className="n"><SourceUse st={s} /></td>}
      <td className="n">{s.FailuresHour ? <span className="tag crit">{num(Math.round(s.FailuresHour))}</span> : ""}</td>
    </tr>
  );
}

export function SourcesPage() {
  const [{ status, open, src }, set] = useUrlState({ status: "", open: "", src: "" });
  const q = useQuery(sourcesQ);
  // Admins get an Edit link per source (Settings > Sources); the settings answer says who may edit.
  // Only sources set in Settings get the link (not a file drop or the brain repo set elsewhere).
  const setQ = useQuery({
    queryKey: ["settings", "editable-sources"], retry: false, staleTime: 60_000,
    queryFn: ({ signal }) => api<{ can_edit: boolean; sources?: { name: string }[] | null }>("/api/settings", signal)
      .then((d) => ({ can: !!d.can_edit, names: new Set((d.sources ?? []).map((x) => x.name)) })),
  });
  const canEdit = setQ.data?.can ?? false;
  const editable = (name: string) => canEdit && !!setQ.data?.names.has(name);
  const fq = useQuery(fieldsQ);
  const fieldsOf = new Map((fq.data?.Sources ?? []).map((f) => [`${f.Source}/${f.Instance}`, f]));
  const fresh = useFreshness();
  const ages = new Map((fresh.data?.Sources ?? []).map((a) => [`${a.Type}/${a.Name}`, a]));
  const isStale = (x: SourceStatus) => !!ages.get(`${x.Type}/${x.Name}`)?.Stale;
  const loaded = q.isSuccess;
  // A link like /sources?open=unisphere (from Home) opens that type and scrolls to its first bad source.
  // /sources?open=mds&src=mds-a1 (the Status link in Settings > Sources) shows that one source.
  useEffect(() => {
    if (!loaded || !open) return;
    const one = src ? q.data.Sources.find((x) => x.Name === src) : undefined;
    const bad = one ?? q.data.Sources.find((x) => x.Type === open && (x.Status === "failing" || x.Status === "late"));
    if (bad) requestAnimationFrame(() => document.getElementById(`src-${bad.Name}`)?.scrollIntoView({ block: "center", behavior: smooth() }));
  }, [loaded, open, src]);
  if (q.isPending) return <Loading what="sources" />;
  if (q.isError) return <Failed error={q.error} />;
  const all = q.data.Sources;
  // attention: late, failing or half working (the Sources menu count, counts.go sources_attention).
  const is = (x: SourceStatus, st: string) => (st === "stale" ? isStale(x) : st === "attention" ? x.Status === "late" || x.Status === "failing" || x.Status === "partial" : x.Status === st);
  const count = (st: string) => all.filter((s) => is(s, st)).length;
  const match = (x: SourceStatus) => !status || is(x, status);
  const types = [...new Set(all.map((s) => s.Type))];
  // Calls per minute come from the collectors' own metrics: no column of dashes before any source reports them.
  const used = all.some((x) => x.CallsPerMinute != null);
  const byType = types.map((t) => {
    const list = all.filter((x) => x.Type === t);
    const versions = [...new Set(list.map((x) => verText(x.Version)).filter(Boolean))];
    const bad = list.filter((x) => x.Status === "failing" || x.Status === "late");
    const stale = list.filter(isStale);
    const last = Math.max(...list.map((x) => x.LastSuccess ?? 0));
    const objects = list.reduce((n, x) => n + (x.Objects ?? 0), 0);
    // No instance reported a pull: the count is not known, not 0.
    const objKnown = list.some((x) => x.Objects != null);
    return { t, list, versions, bad, stale, last, objects, objKnown };
  }).filter((g) => g.list.some(match));
  const failing = count("failing");
  const late = count("late");
  const bad = all.filter((x) => x.Status === "failing" || x.Status === "late");
  // A status filter (?status=stale from the header badge) opens every matching type, so the
  // matching instances show at once; Hide then folds them all ("-").
  const isOpen = (t: string) => open === t || (!!status && !open);
  const toggle = (t: string) => set({ open: isOpen(t) ? (status ? "-" : "") : t, src: "" });
  const show = (x: SourceStatus) => {
    set({ open: x.Type, src: x.Name });
    requestAnimationFrame(() => document.getElementById(`src-${x.Name}`)?.scrollIntoView({ block: "center", behavior: smooth() }));
  };
  // "Unknown" (no pull recorded: the collector's own metrics are not in VictoriaMetrics) is never "healthy".
  const unknown = count("unknown");
  const chips: [string, string, number][] = [["", "All", all.length], ["attention", "Need you", count("attention")], ["failing", "Failing", failing], ["late", "Late", late], ["partial", "Partial", count("partial")], ["stale", "Stale numbers", count("stale")], ["unknown", "Not reported", unknown], ["healthy", "Healthy", count("healthy")], ["paused", "Paused", count("paused")]];
  return (
    <>
      <div className="pagehead">
        <div>
          <h1>Sources<small>{all.length === 0 ? "none configured" : <>{num(all.length)} instances · {failing ? `${failing} failing` : late ? `${late} late` : unknown ? `${num(unknown)} not reported yet` : "all healthy"}{failing && late ? `, ${late} late` : ""}{(failing || late) && unknown ? `, ${num(unknown)} not reported yet` : ""}{pausedNote(all)}</>}</small></h1>
          <Purpose />
        </div>
        <Link className="more" to="/settings?tab=sources">{canEdit ? "Add or edit in Settings" : "Settings of each source"}</Link>
      </div>
      {q.data.Error && <ErrLine onRetry={() => void q.refetch()}>Pull metrics unavailable: {q.data.Error}. Showing the configured list only.</ErrLine>}
      {q.data.Fallback && <p className="note warn" role="status">{q.data.Fallback}</p>}
      {q.data.WriteProblem && <p className="note warn" role="alert">{q.data.WriteProblem}</p>}
      {/* Every source "never" ran while SANset has data: its pull metrics are not in VictoriaMetrics. */}
      {!q.data.Error && all.length > 0 && unknown > 0 && unknown === all.filter((x) => !x.Paused).length && <p className="note">No source has a pull recorded. SANset reads them from VictoriaMetrics (sanset_pull_*): in the first minutes after a start that is normal; later, check that vmagent scrapes the collector's /metrics.</p>}
      {/* A stale type whose stale sources all have their own alert below needs no second note. */}
      <StaleNote types={types.filter((t) => !all.every((x) => x.Type !== t || !isStale(x) || x.Status === "failing" || x.Status === "late"))} />
      {groupByReason(bad).map(({ items, rep: x }) => (
        <div key={x.Name} className="src-alert src-alert-row" role="alert">
          <span>
            {items.length > 1
              ? <><b>{num(items.length)} {typeName[x.Type] ?? x.Type} sources</b> ({items.slice(0, 4).map((y) => srcName(y.Name)).join(", ")}{items.length > 4 ? `, and ${items.length - 4} more` : ""}) are {srcState(x)}{x.Why ? `: ${why(x.Why.split(x.Name).join("each"))}` : ""}</>
              : <><b>{srcName(x.Name)}</b> ({typeName[x.Type] ?? x.Type}) is {srcState(x)}{x.Why ? `: ${why(x.Why)}` : ""}</>}
            {x.Hint && <>. <b>Check:</b> {x.Hint}</>}
            {/* A source that never answered has no numbers: no "Its numbers are 0 min old". */}
            {isStale(x) && numbersAge(ages.get(`${x.Type}/${x.Name}`)?.AgeSeconds) && <>.{numbersAge(ages.get(`${x.Type}/${x.Name}`)?.AgeSeconds)}</>}
            {/* numbersAge ends with its own full stop: no "old.." */}
            {feeds[x.Type] && feedsMayBeOld(x) && <>{isStale(x) && numbersAge(ages.get(`${x.Type}/${x.Name}`)?.AgeSeconds) ? " " : ". "}<b>Old or missing:</b> {feeds[x.Type]}.</>}
          </span>
          <button type="button" className="btn xs" onClick={() => show(x)}>Details</button>
        </div>
      ))}
      <section className="pn src-pn" aria-labelledby="h-coll">
        <div className="ph">
          <h2 id="h-coll">Collectors</h2>
          <div className="seg sm" role="group" aria-label="Filter by status">
            {chips.filter(([v, , n]) => v === "" || v === status || n > 0).map(([v, label, n]) => (
              <button key={v} type="button" aria-pressed={status === v} onClick={() => set({ status: v, open: "", src: "" })}>
                {v === "failing" && <span className="dot" />}{label}<small>{n}</small>
              </button>
            ))}
          </div>
        </div>
        <div className="scroll">
          <table>
            <thead><tr><th>Source</th><th className="n">Instances</th><th>Version</th><th>Polls every</th><th>Last run</th><th className="n">Objects</th><th /></tr></thead>
            <tbody>
              {byType.map((g) => (
                <Fragment key={g.t}>
                  <tr className={g.bad.length || g.stale.length ? "hot" : isOpen(g.t) ? "src-open" : undefined}>
                    <td style={{ whiteSpace: "nowrap" }} title={how[g.t]}><b>{typeName[g.t] ?? g.t}</b></td>
                    <td className="n">{num(g.list.length)}</td>
                    <td>{g.versions.join(", ") || <span className="muted">not reported</span>}</td>
                    <td>{[...new Set(g.list.map((x) => intervalText(x.Interval)))].join(", ")}</td>
                    <td>
                      {g.bad.length ? (
                        <span>
                          {g.bad.slice(0, 3).map((x, i) => <Fragment key={x.Name}>{i > 0 && ", "}<button type="button" className="linkish src-bad" onClick={() => show(x)} title={x.Why ? why(x.Why) : "Show this source"}>{srcName(x.Name)} {srcState(x)}</button></Fragment>)}
                          {g.bad.length > 3 && <>, <button type="button" className="linkish src-bad" onClick={() => toggle(g.t)} title="Show them all">and {g.bad.length - 3} more</button></>}
                          {g.list.length > g.bad.length && g.last > 0 && <span className="muted"> · others {agoText(g.last)}</span>}
                        </span>
                      ) : lastSuccessText(g.last || null)}
                      {/* A failing source's numbers are stale by definition; name only the stale ones that look healthy. */}
                      {g.stale.some((x) => !g.bad.includes(x)) && <small className="src-stale" style={{ display: "block" }}>stale numbers: {g.stale.filter((x) => !g.bad.includes(x)).map((x) => srcName(x.Name)).join(", ")}</small>}
                    </td>
                    <td className="n">{g.objKnown ? num(Math.round(g.objects)) : <span className="muted">–</span>}</td>
                    <td><button type="button" className="more" aria-expanded={isOpen(g.t)} onClick={() => toggle(g.t)}>{isOpen(g.t) ? "Hide" : g.list.length > 1 ? `All ${g.list.length}` : "Details"}</button></td>
                  </tr>
                  {isOpen(g.t) && (
                    <tr className="fadein"><td colSpan={7} style={{ background: "var(--sand)", padding: 0 }}>
                      {how[g.t] && <p className="note" style={{ margin: 0, padding: "8px 12px 2px", fontSize: 12.5 }}>{how[g.t]}.</p>}
                      <table className="src-sub">
                        <thead><tr><th>Source</th><th>Version</th><th>Every</th><th>Last success</th><th className="n">Last pull</th><th className="n">Objects</th><th className="n">Calls</th>{used && <th className="n" title="Calls SANset made to the source in the last hour, per minute: cycles, retries, sign-ins and live reads">Used /min</th>}<th className="n">Failures, 1 h</th></tr></thead>
                        <tbody>{g.list.filter(match).map((x) => <Row key={x.Name} s={x} age={ages.get(`${x.Type}/${x.Name}`)} used={used} editable={editable(x.Name)} picked={x.Name === src} f={fieldsOf.get(`${x.Type}/${x.Name}`)} />)}</tbody>
                      </table>
                    </td></tr>
                  )}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
        {all.length === 0 && <div className="empty">No sources configured yet. Add vCenters (kuparashit), Aria, arrays and switches in <Link to="/settings">Settings</Link>.</div>}
        {byType.length === 0 && all.length > 0 && <div className="empty empty-row"><EmptyIcon /><span>{status === "stale" ? "No source has stale numbers now." : status ? `No source is ${status} now.` : "No sources match."} <button type="button" className="linkish" onClick={() => set({ status: "", open: "" })}>Show all</button></span></div>}
      </section>
      <Drift all={all} show={show} />
      <PowerMaxTelemetry />
      <Assumptions sets={fq.data?.Sources ?? []} show={show} all={all} />
      <EndDates />
      <details className="pn pn-fold">
        <summary><h2>What each system needs</h2><span className="note">versions, accounts, ports</span></summary>
        <div className="scroll">
          <table className="src-needs">
            <thead><tr><th>System</th><th>Version</th><th>Account</th><th>Port</th><th>Notes</th></tr></thead>
            <tbody>{needs.map(([a, b, c, d, e]) => <tr key={a}><td><b>{a}</b></td><td>{b}</td><td>{c}</td><td>{d}</td><td className="note">{e}</td></tr>)}</tbody>
          </table>
        </div>
      </details>
    </>
  );
}
