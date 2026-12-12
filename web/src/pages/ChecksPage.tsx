import { smooth } from "../base";
import "./storage.css";
import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient, keepPreviousData } from "@tanstack/react-query";
import { api, ApiError, arrayHref, changeRefLink, fmtDateTime, fmtTime, localDate, num, qs, type CheckIgnore, type CheckRow, type ChecksResp, type Finding, type Page, type TriageResp } from "../api";
import { MaintPanel, TriageActions, TriageBadges } from "../components/Triage";
import { CopyTicket } from "../components/CopyTicket";
import { useUrlState } from "../components/urlState";
import { ListFilters } from "../components/ListFilters";
import { Select } from "../components/Select";
import { sortRows } from "../components/SortTh";
import { matchText } from "../components/listFilter";
import { ErrLine, Failed, Loading, LoadingRows } from "../components/Status";
import { when } from "../components/ChangeList";
import { Purpose } from "../components/Purpose";
import { ArrayLink } from "../components/ArrayLink";
import { objectHref } from "../links";
import { EmptyIcon } from "../components/PagedTable";

const areas: [string, string][] = [["hosts", "Hosts and HBAs"], ["zoning", "Zoning"], ["vmware", "VMware"], ["multipath", "ESXi multipathing"], ["ucs", "UCS"], ["storage", "Storage and OpenShift"], ["fabric", "Switches"], ["sources", "Source answers"]];
const PAGE = 25;
const sevRank: Record<string, number> = { crit: 0, warn: 1, info: 2 };

type SettingsLite = { can_edit: boolean; why?: string; version: string; checks: CheckIgnore[] };

/** Titles say LUN, not device: "uses a device its host does not see" reads "uses a LUN …". Why/Fix text also uses device for a port, so it is left as is. */
const lunTerm = (t: string) => t.replace(/\bdevices\b/g, "LUNs").replace(/\bdevice\b/g, "LUN");

/** "today", "1 day ago", "12 days ago". */
function age(iso: string): string {
  const d = (Date.now() - Date.parse(iso)) / 864e5;
  if (d < 1) return "today";
  if (d < 2) return "1 day ago";
  return `${Math.floor(d)} days ago`;
}

// SAN health checks: best-practice rules on the latest topology, each finding
// with when it was first seen; accepted ones can be ignored with a reason.
export function ChecksPage() {
  // ids: only these checks (the Fabric menu badge's "fabric setup findings", counts.go fabric_setup).
  const [{ open: openId, sev: sevF, q: text, area: areaF, sort, ids }, set] = useUrlState({ open: "", sev: "", q: "", area: "", sort: "", ids: "" });
  const only = ids ? ids.split(",") : [];
  const q = useQuery({ queryKey: ["checks"], queryFn: ({ signal }) => api<ChecksResp>("/api/checks", signal), refetchInterval: 120_000 });
  // A link like /checks?open=vm_path_blind (Home, the morning brief, health scores) scrolls to that check once drawn.
  const drawn = q.isSuccess;
  const [landed] = useState(openId);
  useEffect(() => {
    if (drawn && landed) requestAnimationFrame(() => document.getElementById(`ck-${landed}`)?.scrollIntoView({ block: "start" }));
  }, [drawn, landed]);
  if (q.isPending) return <Loading what="setup checks" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const checks = d.Checks ?? [];
  const ran = d.Passing + d.Failing;
  const keep = (c: CheckRow) => (!only.length || only.includes(c.ID)) && (!sevF || (c.Ran && c.Open > 0 && c.Severity === sevF)) && (!areaF || c.Area === areaF) && matchText(text, c.Title, lunTerm(c.Title), c.ID, c.Why, c.Fix);
  const shownChecks = checks.filter((c) => areas.some(([a]) => a === c.Area) && keep(c)).length;
  return (
    <>
      <div className="st-head">
        <div><h1 title="Checked on every topology build from vCenter exports, MDS logins and zones, Unisphere, UCS Central, PowerFlex and OpenShift">Setup checks<small>{num(d.Passing)} of {num(ran)} pass · {num(d.Open)} open finding{d.Open === 1 ? "" : "s"}{d.Acked ? ` (${num(d.Acked)} acknowledged)` : ""}{d.Muted ? ` · ${num(d.Muted)} snoozed or in maintenance` : ""}{d.Ignored ? ` · ${num(d.Ignored)} ignored` : ""}</small></h1><Purpose /></div>
      </div>
      <MaintLine />
      {only.length > 0 && (
        <p className="note">Only {num(only.length)} checks: {num(checks.filter((c) => only.includes(c.ID)).reduce((a, c) => a + c.Open, 0))} open findings in them (the Fabric menu count). <button type="button" className="linkish" onClick={() => set({ ids: "" })}>Show every check</button></p>
      )}
      <div className="st-kpis">
        {(["crit", "warn", "info"] as const).map((sev) => {
          const n = checks.filter((c) => c.Severity === sev).reduce((a, c) => a + c.Open, 0);
          // Each tile filters the sections below to that severity; pressing it again shows all.
          return (
            <button key={sev} type="button" className={`kpi${n && sev !== "info" ? ` ${sev}` : ""}`} aria-pressed={sevF === sev} disabled={!n && sevF !== sev} onClick={() => set({ sev: sevF === sev ? "" : sev, open: "", ...FINDING_KEYS })}>
              <b>{num(n)}</b>
              <div><span>{sev === "crit" ? "critical" : sev === "warn" ? "warnings" : "best-practice notes"}</span></div>
            </button>
          );
        })}
      </div>
      <ListFilters f={{ q: text, array: "", vc: "", area: areaF }} set={set} clear={["area"]} className="solo" placeholder="Check name or why"
        count={shownChecks !== checks.length ? `${num(shownChecks)} of ${num(checks.length)} checks` : undefined}>
        <Select size="sm" label="Area" prefix="Area" value={areaF} onChange={(v) => set({ area: v })}
          options={[{ value: "", label: "All" }, ...areas.map(([a, l]) => ({ value: a, label: l, count: checks.filter((c) => c.Area === a && c.Open > 0).reduce((n, c) => n + c.Open, 0) }))]} />
        <Select size="sm" label="Sort by" prefix="Sort" value={sort} onChange={(v) => set({ sort: v })}
          options={[{ value: "", label: "Severity" }, { value: "-open", label: "Most findings" }, { value: "-newest", label: "Newest finding" }, { value: "title", label: "Name" }]} />
      </ListFilters>
      {shownChecks === 0 && <section className="pn"><div className="empty empty-row"><EmptyIcon /><span>No check matches these filters.</span></div></section>}
      {areas.map(([area, label]) => {
        const all = checks.filter((c) => c.Area === area && keep(c));
        if (!all.length) return null;
        // Critical, warning, notes, then not checked; passes fold into one line.
        const rank = (c: CheckRow) => (!c.Ran ? 3 : sevRank[c.Severity] ?? 2);
        const bySev = all.filter((c) => !c.Ran || c.Open).sort((a, b) => rank(a) - rank(b) || b.Open - a.Open);
        const rows = sort ? sortRows(bySev, sort, { open: (c) => c.Open, newest: (c) => (c.Newest ? Date.parse(c.Newest) : NaN), title: (c) => lunTerm(c.Title) }) : bySev;
        const pass = all.filter((c) => c.Ran && !c.Open);
        return (
          <section key={area} className="pn" aria-label={label}>
            <div className="ph"><h2>{label}</h2></div>
            <ul className="ck-list">
              {rows.map((c) => (
                <CheckItem key={c.ID} c={c} open={openId === c.ID} toggle={() => set({ open: openId === c.ID ? "" : c.ID, ...FINDING_KEYS })} />
              ))}
            </ul>
            {pass.length > 0 && !sevF && (
              <details className="ck-pass" open={pass.some((c) => c.ID === openId) || undefined}>
                <summary><span className="ck-dot ok" aria-hidden="true" />{num(pass.length)} pass</summary>
                <ul className="ck-list">
                  {pass.map((c) => (
                    <CheckItem key={c.ID} c={c} open={openId === c.ID} toggle={() => set({ open: openId === c.ID ? "" : c.ID, ...FINDING_KEYS })} />
                  ))}
                </ul>
              </details>
            )}
          </section>
        );
      })}
      {/* Windows are set rarely: the panel sits under the checks; the line at the top says what is on now. */}
      <div id="ck-maint" className="ck-maint-at"><MaintPanel /></div>
    </>
  );
}

/** One line above the checks: which objects are in maintenance now (their findings do not count) and a jump to the windows. */
function MaintLine() {
  const t = useQuery({ queryKey: ["triage"], queryFn: ({ signal }) => api<TriageResp>("/api/triage", signal), retry: false });
  if (!t.data) return null;
  const ws = t.data.windows.filter((w) => w.state !== "ended");
  const on = ws.filter((w) => w.state === "active");
  const planned = ws.length - on.length;
  const jump = (e: React.MouseEvent) => { e.preventDefault(); const el = document.getElementById("ck-maint"); el?.querySelector("details")?.setAttribute("open", ""); el?.scrollIntoView({ block: "start", behavior: smooth() }); };
  const sameDay = (iso: string) => new Date(iso).toDateString() === new Date().toDateString();
  return (
    <p className="ck-maint-line" title="Findings and Home problems on an object in a maintenance window do not count while it is on">
      {on.length > 0 ? (
        <>
          <span className="tag info">in maintenance</span>
          {on.map((w, i) => (
            <span key={w.id}>
              {i > 0 && ", "}
              {/^\d{9,}$/.test(w.object) ? <ArrayLink name={w.object} /> : /^mds-/i.test(w.object) ? <Link to={`/fabric/${encodeURIComponent(w.object)}`}><b>{w.object}</b></Link> : <b>{w.object}</b>} until {sameDay(w.to) ? fmtTime(w.to) : fmtDateTime(w.to)}{w.reason ? <span className="note"> ({w.reason})</span> : null}
            </span>
          ))}
        </>
      ) : <span className="note">No object in maintenance now.</span>}
      {planned > 0 && <span className="note">{num(planned)} planned</span>}
      <a href="#ck-maint" onClick={jump}>Maintenance windows ↓</a>
    </p>
  );
}

function CheckItem({ c, open, toggle }: { c: CheckRow; open: boolean; toggle: () => void }) {
  const state = !c.Ran ? "skip" : c.Open ? c.Severity : "ok";
  return (
    <li id={`ck-${c.ID}`} className={`ck-item${open ? " open" : ""}`}>
      <button type="button" className="ck-row" aria-expanded={open} onClick={toggle}>
        <span className={`ck-dot ${state}`} aria-hidden="true" />
        {/* The dot is colour only: say the state for screen readers. */}
        <span className="sr">{state === "crit" ? "Critical: " : state === "warn" ? "Warning: " : state === "skip" ? "" : state === "ok" ? "Pass: " : "Info: "}</span>
        <span className="ck-title">{lunTerm(c.Title)}</span>
        <span className="ck-meta">
          {!c.Ran ? <span className="muted">not checked: {c.Note}</span>
            : c.Open ? <>{c.Newest && age(c.Newest) === "today" && <span className="note">new today</span>}<b className={c.Severity === "crit" ? "crit" : c.Severity === "warn" ? "warn" : ""} title={c.Newest ? `Newest finding first seen ${when(c.Newest)}` : undefined}>{num(c.Open)}</b></>
              : <span className="tag ok">Pass</span>}
          {(c.Acked ?? 0) > 0 && <span className="note">{num(c.Acked!)} acked</span>}
          {(c.Muted ?? 0) > 0 && <span className="note">{num(c.Muted!)} snoozed or in maintenance</span>}
          {c.Ignored > 0 && <span className="note">{num(c.Ignored)} ignored</span>}
          <span className="ck-chev" aria-hidden="true">›</span>
        </span>
      </button>
      {open && <CheckDetail c={c} />}
    </li>
  );
}

// The open check's findings view, page, "unacknowledged only" and filter live in the URL (fv, fo, fu, fq):
// reload, Back and a pasted link come back to the same findings. Opening another check clears them.
const FINDING_KEYS = { fv: "", fo: 0, fu: 0, fq: "" };

function CheckDetail({ c }: { c: CheckRow }) {
  const [{ fv, fo: offset, fu, fq }, setF] = useUrlState(FINDING_KEYS);
  const view: "open" | "muted" | "ignored" = fv === "ignored" || fv === "muted" ? fv : "open";
  const ignored = view === "ignored";
  const unacked = fu === 1;
  // The box answers at once; the URL (and the query) follow 300 ms after the last key.
  const [text, setText] = useState(fq);
  useEffect(() => setText(fq), [fq]);
  useEffect(() => {
    const t = setTimeout(() => text !== fq && setF({ fq: text, fo: 0 }), 300);
    return () => clearTimeout(t);
  }, [text]); // eslint-disable-line react-hooks/exhaustive-deps
  const setOffset = (o: number) => setF({ fo: o });
  const setView = (v: "open" | "muted" | "ignored") => setF({ fv: v === "open" ? "" : v, fo: 0 });
  const setUnacked = (on: boolean) => setF({ fu: on ? 1 : 0, fo: 0 });
  const qc = useQueryClient();
  const f = useQuery({
    queryKey: ["findings", c.ID, view, unacked, fq, offset],
    queryFn: ({ signal }) => api<Page<Finding>>(`/api/checks/${c.ID}${qs({ ignored, muted: view === "muted", unacked: unacked && view === "open", q: fq, offset, limit: PAGE })}`, signal),
    placeholderData: keepPreviousData,
  });
  const tri = useQuery({ queryKey: ["triage"], queryFn: ({ signal }) => api<TriageResp>("/api/triage", signal), retry: false });
  const canTriage = tri.data?.can_edit ?? false;
  const st = useQuery({ queryKey: ["settings-lite"], queryFn: ({ signal }) => api<SettingsLite>("/api/settings", signal), retry: false, staleTime: 0 });
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const save = async (list: CheckIgnore[]) => {
    if (!st.data) return;
    const r = await fetch("/api/settings/checks", {
      method: "PUT", headers: { Accept: "application/json", "Content-Type": "application/json" },
      body: JSON.stringify({ version: st.data.version, value: list }),
    });
    if (!r.ok) {
      let msg = `HTTP ${r.status}`;
      try { msg = (await r.json()).Error ?? msg; } catch { /* not JSON */ }
      throw new ApiError(r.status, msg);
    }
    await Promise.all([qc.invalidateQueries({ queryKey: ["settings-lite"] }), qc.invalidateQueries({ queryKey: ["findings"] }), qc.invalidateQueries({ queryKey: ["checks"] })]);
  };
  const ignore = async (fd: Finding, reason: string) => {
    setBusy(fd.Object);
    setErr("");
    try {
      await save([...(st.data?.checks ?? []), { check: c.ID, object: fd.Object, reason, at: localDate() }]);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
    setBusy("");
  };
  const unignore = async (fd: Finding) => {
    setBusy(fd.Object);
    setErr("");
    try {
      await save((st.data?.checks ?? []).filter((r) => !(r.check === fd.Ignored?.check && r.object === fd.Ignored?.object)));
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
    setBusy("");
  };
  const canEdit = st.data?.can_edit ?? false;
  const rows = f.data?.Rows ?? [];
  const total = f.data?.Total ?? 0;
  return (
    <div className="ck-detail">
      <p><b>Why it matters.</b> {c.Why}</p>
      <p><b>Fix.</b> {c.Fix}</p>
      {c.Ran && (c.Open > 0 || c.Ignored > 0 || (c.Muted ?? 0) > 0) && (
        <>
          <div className="ck-tools">
            <div className="seg sm" role="group" aria-label="Which findings">
              <button type="button" aria-pressed={view === "open"} onClick={() => setView("open")}>Open<small>{num(c.Open)}</small></button>
              {(c.Muted ?? 0) > 0 && <button type="button" aria-pressed={view === "muted"} onClick={() => setView("muted")} title="Snoozed, or on an object in a maintenance window now: not counted">Snoozed or in maintenance<small>{num(c.Muted!)}</small></button>}
              <button type="button" aria-pressed={ignored} onClick={() => setView("ignored")}>Ignored<small>{num(c.Ignored)}</small></button>
            </div>
            {view === "open" && (c.Acked ?? 0) > 0 && (
              <label className="note" style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
                <input type="checkbox" checked={unacked} onChange={(e) => setUnacked(e.target.checked)} />Unacknowledged only
              </label>
            )}
            {(c.Open + c.Ignored) > PAGE && <input className="inp" type="search" placeholder="Filter" aria-label="Filter findings" value={text} onChange={(e) => setText(e.target.value)} style={{ width: 200 }} />}
            {!canEdit && st.data?.why && <span className="note">{st.data.why}</span>}
            {view === "open" && c.Open > 0 && <CopyTicket kind="check" id={c.ID} />}
          </div>
          {err && <div className="note crit" role="alert">{err}</div>}
          {f.isPending ? <LoadingRows what="findings" rows={Math.min(6, Math.max(1, ignored ? c.Ignored : c.Open))} /> : f.isError && !f.data ? <ErrLine onRetry={() => void f.refetch()}>Could not load the findings: {(f.error as Error).message}</ErrLine> : rows.length === 0 ? <div className="empty">{ignored ? "Nothing ignored." : view === "muted" ? "Nothing snoozed or in maintenance." : "No open findings."}</div> : (
            <table className="st-tbl fixed ck-tbl" style={{ opacity: f.isPlaceholderData ? 0.5 : 1 }}>
              <colgroup><col style={{ width: "24%" }} /><col /><col style={{ width: 100 }} />{!ignored && <col style={{ width: 230 }} />}<col style={{ width: ignored ? 260 : 120 }} /></colgroup>
              <thead><tr><th>Object</th><th>Detail</th><th>First seen</th>{!ignored && <th>State</th>}<th>{ignored ? "Ignored because" : ""}</th></tr></thead>
              <tbody>
                {rows.map((fd) => <FindingRow key={fd.Object} fd={fd} canEdit={canEdit} canTriage={canTriage} onError={setErr} busy={busy === fd.Object} onIgnore={(r) => ignore(fd, r)} onUnignore={() => unignore(fd)} />)}
              </tbody>
            </table>
          )}
          {total > PAGE && (
            <div className="st-foot">
              <span>{num(offset + 1)} to {num(offset + rows.length)} of {num(total)}</span>
              <span style={{ display: "flex", gap: 6 }}>
                <button type="button" className="btn xs" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - PAGE))}>Previous</button>
                <button type="button" className="btn xs" disabled={offset + PAGE >= total} onClick={() => setOffset(offset + PAGE)}>Next</button>
              </span>
            </div>
          )}
        </>
      )}
    </div>
  );
}

function objectLink(fd: Finding): string {
  for (const pre of ["vm:", "host:", "lun:", "ds:", "switch:", "ocp:"]) {
    const r = (fd.Refs ?? []).find((x) => x.startsWith(pre));
    if (r) return changeRefLink(r);
  }
  // An array port (fan-in) opens its port page ("… (000197900412 FA-1D:4)" in the detail), else its array; a source finding opens Sources.
  const a = (fd.Refs ?? []).find((x) => x.startsWith("array:"));
  const port = a && (fd.Refs ?? []).some((x) => x.startsWith("wwpn:")) ? new RegExp(`\\(${a.slice(6)} ([^)\\s]+)\\)`).exec(fd.Detail)?.[1] : undefined;
  if (a && port) return objectHref("pmax-port", { array: a.slice(6), port });
  if (a) return arrayHref(a.slice(6));
  if ((fd.Refs ?? []).some((x) => x.startsWith("source:"))) return "/sources";
  return "";
}

/** A finding on a host and an array (zoned vs masked): the object opens the host, this opens the array. */
function SecondArray({ fd }: { fd: Finding }) {
  const refs = fd.Refs ?? [];
  if (!refs.some((x) => x.startsWith("host:"))) return null;
  const a = refs.find((x) => x.startsWith("array:") || x.startsWith("ontap:"));
  if (!a) return null;
  const ontap = a.startsWith("ontap:");
  return <> · <ArrayLink name={a.slice(a.indexOf(":") + 1)} platform={ontap ? "ontap" : undefined} /></>;
}

function FindingRow({ fd, canEdit, canTriage, onError, busy, onIgnore, onUnignore }: {
  fd: Finding; canEdit: boolean; canTriage: boolean; onError: (m: string) => void; busy: boolean; onIgnore: (reason: string) => void; onUnignore: () => void;
}) {
  const [asking, setAsking] = useState(false);
  const [reason, setReason] = useState("");
  const link = objectLink(fd);
  return (
    <tr>
      <td title={fd.Object}>{link ? <Link to={link}><b>{fd.Object}</b></Link> : <b>{fd.Object}</b>}</td>
      <td className="ck-det" title={fd.Detail}>{fd.Detail}<SecondArray fd={fd} /></td>
      <td title={when(fd.FirstSeen)}>{age(fd.FirstSeen)}</td>
      {!fd.Ignored && (
        <td className="ck-state">
          <TriageBadges st={fd.Triage} />
          {fd.Key && <TriageActions k={fd.Key} st={fd.Triage} canEdit={canTriage} onError={onError} />}
          <CopyTicket kind="check" id={fd.Check} object={fd.Object} label="Ticket" />
        </td>
      )}
      <td>
        {fd.Ignored ? (
          <span className="ck-why">
            <span>{fd.Ignored.reason}{fd.Ignored.by ? ` (${fd.Ignored.by})` : ""}</span>
            {canEdit && <button type="button" className="btn xs" disabled={busy} onClick={onUnignore}>Restore</button>}
          </span>
        ) : !canEdit ? null : asking ? (
          <form className="ck-ask" onSubmit={(e) => { e.preventDefault(); if (reason.trim()) onIgnore(reason.trim()); }}>
            <input className="inp" autoFocus placeholder="Why is it OK?" aria-label="Reason" value={reason} onChange={(e) => setReason(e.target.value)} />
            <button type="submit" className="btn xs primary" disabled={busy || !reason.trim()}>Ignore</button>
          </form>
        ) : (
          <button type="button" className="btn xs" onClick={() => setAsking(true)} title="Accept this finding: it moves to Ignored, with your reason">Ignore…</button>
        )}
      </td>
    </tr>
  );
}
