// Interop (HCL): each ESXi host's HBA model, driver and firmware, ESXi build and UCS release, and the
// arrays and switches it uses, checked against compatibility rows imported offline (Broadcom
// Compatibility Guide, Cisco UCS HCL, Dell E-Lab, NetApp IMT). Mixed drivers and firmware inside a
// cluster or UCS domain need no pack. internal/api/interop.go, docs/interop.md.
import { ErrText } from "../components/ErrText";
import "./storage.css";
import "./security.css";
import "./interop.css";
import { Fragment, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, api, enc, fmtDateTime, num, qs } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { useUrlState } from "../components/urlState";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { FilterInput } from "../components/FilterInput";
import { useSite } from "../site";
import { objectHref } from "../links";

type Range = { from?: string; to?: string; below?: string; prefix?: string };
type Row = {
  id: string; source: string; component: string; status?: string; models?: string[]; pci?: string[]; driver?: string;
  driver_versions?: Range[]; firmware?: Range[]; esxi?: Range[]; ucs?: Range[]; server_models?: string[]; os?: Range[];
  title?: string; note?: string; link?: string; origin?: string;
};
type Check = {
  component: string; target?: string; have: string; verdict: string; rows?: string[]; missing?: string[]; check?: string[];
  maybe_bad?: string[]; nearest?: string[];
};
type HostRow = { Host: string; VC: string; Name: string; Cluster: string; Site?: string; Verdict: string; ESXi: string; UCSDomain?: string; UCS?: string; UCSWhy?: string; Checks: Check[] };
type Cluster = { Cluster: string; VC: string; Site?: string; Hosts: number; Bad: number; OffList: number; Unknown: number; Listed: number; Mixed: number };
type MixedValue = { value: string; hosts: number; sample: string[] };
type Mixed = { scope: string; name: string; vc?: string; what: string; model?: string; hosts: number; unknown: number; values: MixedValue[]; odd: string[]; odd_count: number };
type DraftRow = { row: Row; evidence?: string; evidence_found: boolean; problem?: string };
type Draft = {
  key: string; kind: "doc" | "file"; name: string; format?: string; applies: boolean; rows: DraftRow[]; problems?: string[]; ignored?: string[];
  status: "none" | "draft" | "active" | "rejected"; by: string; at: string; model?: string; title?: string; excerpt?: string; valid: number;
};
type Coverage = { Field: string; Known: number; Unknown: number; From: string };
type FileInfo = { name: string; format: string; rows: number; problems: number };
type Pack = { Name: string; Version: string; Built: string; BuiltBy: string; Signer: string; LoadedAt: string; LoadedBy: string; Rows: number; Docs: number; Files: FileInfo[]; Problems: string[] };
export type Resp = {
  Pack: Pack | null; Rows: number; ByComp: Record<string, number>; Counts: Record<string, number>; Total: number; Offset: number; Limit: number;
  Hosts: HostRow[]; Clusters: Cluster[]; Mixed: Mixed[]; Drafts: Draft[]; Coverage: Coverage[]; Combos: number;
  CanEdit: boolean; Why: string; Model: string; Where: string; Demo: boolean; Off?: string; Errors: string[]; ChecksLink: string;
};

const COMP: Record<string, string> = { hba: "HBA", powermax: "PowerMax", ontap: "ONTAP", powerflex: "PowerFlex", mds: "MDS" };
const VERDICT: Record<string, [string, string]> = {
  bad: ["known bad", "crit"], off_list: ["off-list", "warn"], unknown: ["unknown", "info"], listed: ["listed", "ok"], not_checked: ["not checked", "info"],
};
const SOURCE: Record<string, string> = { broadcom: "Broadcom", cisco: "Cisco UCS HCL", dell: "Dell E-Lab", netapp: "NetApp IMT", other: "other" };
const PAGE = 20; // one screen of hosts at a time (calm pass, Dec 12)

function Verdict({ v }: { v: string }) {
  const [t, cls] = VERDICT[v] ?? [v, "info"];
  return <span className={`tag ${cls}`}>{t}</span>;
}

function hostLink(key: string) {
  const i = key.indexOf("/");
  return `/hosts/${enc(key.slice(0, i))}/${enc(key.slice(i + 1))}`;
}

function ranges(rs?: Range[]): string {
  if (!rs?.length) return "any";
  return rs.map((g) => g.prefix && !g.from && !g.to && !g.below ? `${g.prefix}.x` : g.from && g.below ? `${g.from} to before ${g.below}` : g.from && g.to ? (g.from === g.to ? g.from : `${g.from} to ${g.to}`) : g.below ? `before ${g.below}` : g.to ? `up to ${g.to}` : `${g.from} and later`).join(", ");
}

function rowLine(r: Row): string {
  const p: string[] = [];
  if (r.component !== "hba") p.push(`${COMP[r.component] ?? r.component} ${ranges(r.os)}`);
  if (r.models?.length) p.push(r.models.join(" / "));
  else if (r.pci?.length) p.push(`PCI ${r.pci.join(" / ")}`);
  if (r.driver || r.driver_versions?.length) p.push(`${r.driver || "driver"}${r.driver_versions?.length ? " " + ranges(r.driver_versions) : ""}`);
  if (r.firmware?.length) p.push(`fw ${ranges(r.firmware)}`);
  if (r.esxi?.length) p.push(`ESXi ${ranges(r.esxi)}`);
  if (r.ucs?.length) p.push(`UCS ${ranges(r.ucs)}`);
  if (r.server_models?.length) p.push(`server ${r.server_models.join(" / ")}`);
  return p.join(", ");
}

async function send(method: string, path: string, body?: BodyInit, ctype = "application/json"): Promise<unknown> {
  const r = await fetch(path, { method, headers: { Accept: "application/json", ...(body !== undefined ? { "Content-Type": ctype } : {}) }, body });
  if (r.status === 401) window.dispatchEvent(new Event("sanset:signed-out"));
  if (!r.ok) {
    let msg = `HTTP ${r.status}`;
    try { msg = (await r.json()).Error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(r.status, msg);
  }
  return r.json();
}

/** What is wrong with one check, in one short line. */
function checkWhy(c: Check): string {
  if (c.verdict === "bad") return `marked bad by ${c.rows?.join(", ")}`;
  if (c.verdict === "unknown") return `not known: ${c.missing?.join(", ")}`;
  if (c.verdict === "off_list") return "no row lists this combination";
  if (c.maybe_bad?.length) return `listed; may be bad (${c.maybe_bad.join(", ")}): not known ${c.missing?.join(", ")}`;
  return `listed by ${c.rows?.join(", ")}${c.check?.length ? `; check by hand: ${c.check.join(", ")}` : ""}`;
}

function HostLine({ h }: { h: HostRow }) {
  const [open, setOpen] = useState(false);
  const hba = h.Checks.find((c) => c.component === "hba");
  const issues = h.Checks.filter((c) => c.verdict !== "listed" || c.maybe_bad?.length);
  return (
    <Fragment>
      <tr className="adv-row" onClick={() => setOpen(!open)}>
        <td className="ip-host"><Link to={hostLink(h.Host)} onClick={(e) => e.stopPropagation()}>{h.Name}</Link><small className="rp-sub">{h.VC}</small></td>
        <td>{objectHref("cluster", { vc: h.VC, cluster: h.Cluster }) ? <Link to={objectHref("cluster", { vc: h.VC, cluster: h.Cluster })} onClick={(e) => e.stopPropagation()}>{h.Cluster}</Link> : "–"}</td>
        <td><Verdict v={h.Verdict} /></td>
        <td>{hba ? hba.have : <span className="note">{`ESXi ${h.ESXi || "unknown"}`}</span>}</td>
        <td>
          <button type="button" className="linkish" aria-expanded={open} onClick={(e) => { e.stopPropagation(); setOpen(!open); }}>
            {issues.length ? issues.slice(0, 2).map((c) => `${COMP[c.component]}${c.target ? " " + c.target : ""}: ${VERDICT[c.verdict]?.[0] ?? c.verdict}`).join("; ") + (issues.length > 2 ? ` +${issues.length - 2}` : "") : h.Checks.length ? `${num(h.Checks.length)} checks listed` : <span className="muted">nothing to check against</span>}
          </button>
        </td>
      </tr>
      {open && (
        <tr className="adv-detail">
          <td colSpan={5}>
            {h.UCSDomain && <p className="note">UCS domain {h.UCSDomain}: release {h.UCS || `unknown (${h.UCSWhy})`}; server model not polled.</p>}
            <table className="fixed adv-hits iop-checks">
              <thead><tr><th>Part</th><th>Runs</th><th>Verdict</th><th>Why</th></tr></thead>
              <tbody>
                {h.Checks.map((c, i) => (
                  <tr key={i}>
                    <td>{COMP[c.component]}{c.target ? <small className="rp-sub mono">{c.target}</small> : null}</td>
                    <td className="mono">{c.have}</td>
                    <td><Verdict v={c.verdict} /></td>
                    <td>{checkWhy(c)}{c.nearest?.length ? <ul className="iop-near">{c.nearest.map((n) => <li key={n}>Listed for this model: {n}</li>)}</ul> : null}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </td>
        </tr>
      )}
    </Fragment>
  );
}

function DraftBox({ d, canEdit, model, onDone }: { d: Draft; canEdit: boolean; model: string; onDone: () => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [edit, setEdit] = useState<string | null>(null);
  const act = async (f: () => Promise<unknown>) => {
    setBusy(true); setErr("");
    try { await f(); setEdit(null); onDone(); } catch (e) { setErr((e as Error).message); } finally { setBusy(false); }
  };
  const review = (action: string, rows?: Row[]) => act(() => send("PUT", `/api/interop/drafts/${enc(d.key)}`, JSON.stringify({ Action: action, Rows: rows })));
  const confirmEdited = () => {
    try { review("confirm", JSON.parse(edit ?? "")); } catch { setErr("The rows are not valid JSON."); }
  };
  const label = d.status === "none" ? "no rows yet" : d.status === "draft" ? "waiting for review" : d.status === "active" ? "confirmed, matched" : "rejected";
  return (
    <section className="pn adv-doc" aria-label={d.name}>
      <div className="ph">
        <h3>{d.kind === "doc" ? <><span className="mono">{d.name}</span> {d.title}</> : <>Imported file <span className="mono">{d.name}</span>{d.format ? <small className="rp-sub">{d.format}</small> : null}</>}</h3>
        <span className={`tag ${d.status === "active" ? "ok" : d.status === "draft" ? "warn" : "info"}`}>{label}</span>
      </div>
      {d.excerpt && <p className="note">{d.excerpt.slice(0, 260)}{d.excerpt.length > 260 ? "…" : ""}</p>}
      {d.status !== "none" && (
        <p className="note">
          {num(d.valid)} of {num(d.rows.length)} rows valid{d.problems?.length ? `, ${num(d.problems.length)} lines left out` : ""}{d.ignored?.length ? `; columns not used: ${d.ignored.join(", ")}` : ""}
          {" · "}{d.model ? `drafted by ${d.model}; ` : ""}{d.status === "draft" ? "by" : `${d.status} by`} {d.by}, {fmtDateTime(d.at)}
        </p>
      )}
      {d.rows.length > 0 && (
        <table className="fixed adv-hits iop-draft">
          <thead><tr><th>Row</th><th>What</th><th>Check</th></tr></thead>
          <tbody>
            {d.rows.slice(0, 20).map((r) => (
              <tr key={r.row.id}>
                <td className="mono">{r.row.id}{r.row.status === "bad" ? <span className="tag crit">bad</span> : null}</td>
                <td>{rowLine(r.row)}</td>
                <td>{r.problem ? <span className="tag crit">{r.problem}</span> : d.kind === "doc" ? (r.evidence_found ? <span className="tag ok" title={r.evidence}>quote found in the text</span> : <span className="tag crit" title={r.evidence}>quote not in the text: check it</span>) : <span className="tag ok">valid</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {d.rows.length > 20 && <p className="note">and {num(d.rows.length - 20)} more rows</p>}
      {d.problems?.length ? <details className="note"><summary>Lines left out</summary><ul>{d.problems.slice(0, 50).map((p) => <li key={p}>{p}</li>)}</ul></details> : null}
      {canEdit && (
        <div className="adv-actions">
          {model && d.kind === "doc" && d.status !== "active" && <button type="button" className="btn xs" disabled={busy} onClick={() => act(() => send("POST", `/api/interop/docs/${enc(d.name)}/draft`))}>{d.rows.length ? "Draft again" : "Draft rows"}</button>}
          {d.status !== "active" && <button type="button" className="btn xs" disabled={busy} onClick={() => setEdit(JSON.stringify(d.rows.map((r) => r.row), null, 2))}>{d.rows.length ? "Edit" : "Write the rows"}</button>}
          {d.status === "draft" && d.valid > 0 && <button type="button" className="btn xs primary" disabled={busy} onClick={() => review("confirm")}>Confirm {num(d.valid)} rows</button>}
          {d.status === "draft" && <button type="button" className="btn xs" disabled={busy} onClick={() => review("reject")}>Reject</button>}
          {d.status !== "none" && <button type="button" className="btn xs" disabled={busy} onClick={() => review("reset")}>{d.kind === "file" ? "Remove" : "Reset"}</button>}
          {busy && <span className="note">Working…</span>}
        </div>
      )}
      {edit !== null && (
        <div className="adv-edit">
          <textarea className="inp mono" rows={14} value={edit} onChange={(e) => setEdit(e.target.value)} aria-label="Rows (JSON)" />
          <div className="adv-actions">
            <button type="button" className="btn xs primary" disabled={busy} onClick={confirmEdited}>Confirm these rows</button>
            <button type="button" className="btn xs" onClick={() => setEdit(null)}>Cancel</button>
            <span className="note">component: hba, powermax, ontap, powerflex, mds · status: supported, bad · ranges: from/to/below/prefix (docs/interop.md)</span>
          </div>
        </div>
      )}
      {err && <p className="note warn" role="alert">{err}</p>}
    </section>
  );
}

function Upload({ d, onDone }: { d: Resp; onDone: () => void }) {
  const pack = useRef<HTMLInputElement>(null);
  const file = useRef<HTMLInputElement>(null);
  const [msg, setMsg] = useState("");
  const [busy, setBusy] = useState(false);
  const load = async (f: File, path: string, input: HTMLInputElement | null) => {
    setBusy(true); setMsg("");
    try {
      await send("POST", path, f, "application/octet-stream");
      setMsg(`Loaded ${f.name}.`);
      onDone();
    } catch (e) { setMsg((e as Error).message); } finally { setBusy(false); if (input) input.value = ""; }
  };
  if (!d.CanEdit) return d.Why ? <p className="note">{d.Why}</p> : null;
  return (
    <div className="adv-actions">
      <input ref={pack} type="file" accept=".tar.gz,.tgz,.zip" hidden onChange={(e) => e.target.files?.[0] && load(e.target.files[0], "/api/interop/pack", pack.current)} />
      <input ref={file} type="file" accept=".csv,.json" hidden onChange={(e) => e.target.files?.[0] && load(e.target.files[0], `/api/interop/import${qs({ name: e.target.files[0].name })}`, file.current)} />
      <button type="button" className="btn xs" disabled={busy} onClick={() => pack.current?.click()}>{d.Pack ? "Load a newer pack" : "Load a pack"}</button>
      <button type="button" className="btn xs" disabled={busy} title="Our CSV or JSON, or a Broadcom Compatibility Guide export. Its rows wait for review." onClick={() => file.current?.click()}>Import a CSV or export</button>
      {d.Pack && <button type="button" className="btn xs danger" disabled={busy} onClick={() => confirm("Remove the interop pack? Imported files stay.") && send("DELETE", "/api/interop/pack").then(onDone, (e) => setMsg(e.message))}>Remove pack</button>}
      {msg && <span className="note" role="status">{msg}</span>}
    </div>
  );
}

export function InteropPage() {
  const qc = useQueryClient();
  const { site } = useSite();
  const [f, setF] = useUrlState({ verdict: "", component: "", cluster: "", q: "", page: 0 });
  const path = `/api/interop${qs({ verdict: f.verdict, component: f.component, cluster: f.cluster, q: f.q, offset: f.page * PAGE, limit: PAGE })}`;
  const q = useQuery({ queryKey: ["interop", site, path], queryFn: ({ signal }) => api<Resp>(path, signal), placeholderData: keepPreviousData, refetchInterval: 5 * 60_000 });
  if (q.isPending) return <Loading what="interop check" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const refresh = () => qc.invalidateQueries({ queryKey: ["interop"] });
  const set = (kv: Partial<typeof f>) => setF({ ...kv, page: 0 });
  const c = d.Counts;
  const pending = d.Drafts.filter((x) => x.status === "none" || x.status === "draft").length;
  const pages = Math.max(1, Math.ceil(d.Total / PAGE));
  const worst = d.Clusters.filter((x) => x.Bad + x.OffList + x.Mixed + x.Unknown > 0).slice(0, 12);
  return (
    <>
      <div className="st-head">
        <div>
          <h1>Interop<small>{d.Rows ? `${num(c.bad ?? 0)} known bad, ${num(c.off_list ?? 0)} off-list hosts` : "no compatibility rows loaded: mixed versions only"}</small></h1>
          <Purpose everySite />
        </div>
        <details className="fz-how rp-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li>Someone on the connected side builds a <b>signed interop pack</b> from the vendors' lists (Broadcom Compatibility Guide, Cisco UCS HCL, Dell E-Lab, NetApp IMT) and an admin loads it here. A CSV or a Broadcom export can also be imported: its rows wait until an admin confirms them.</li>
            <li>Each host is judged on what SANset already reads: HBA model, driver and firmware and the ESXi build (kuparashit esx export), the UCS release, and the PowerMax, ONTAP, PowerFlex and NX-OS versions it uses. <b>Known bad</b>: a row marks it bad. <b>Off-list</b>: no row lists it. <b>Unknown</b>: a field the rows need is not read; SANset never guesses.</li>
            <li><b>Mixed versions</b> inside a cluster or UCS domain need no pack. The same finding is on <Link to={d.ChecksLink}>Health checks</Link> (hba_mixed_cluster, hba_mixed_ucs).</li>
          </ul>
        </details>
      </div>
      {d.Off && <p className="note warn">{d.Off}</p>}
      {d.Errors.length ? <p className="note warn">Some versions are missing: <ErrText list={d.Errors} /></p> : null}
      <div className="st-kpis adv-kpis">
        {(["bad", "off_list", "unknown", "listed"] as const).map((k) => (
          <button key={k} type="button" className={`kpi${(c[k] ?? 0) && k !== "listed" ? ` ${VERDICT[k][1] === "ok" ? "" : VERDICT[k][1]}` : ""}`} aria-pressed={f.verdict === k} onClick={() => set({ verdict: f.verdict === k ? "" : k })}>
            <b>{num(c[k] ?? 0)}</b><div><span>{VERDICT[k][0][0].toUpperCase() + VERDICT[k][0].slice(1)}</span><small>hosts</small></div>
          </button>
        ))}
        <a className={`kpi${d.Mixed.length ? " warn" : ""}`} href="#mixed"><b>{num(d.Mixed.length)}</b><div><span>Mixed versions</span><small>clusters and domains</small></div></a>
        {d.Drafts.length > 0 && <a className={`kpi${pending ? " warn" : ""}`} href="#review"><b>{num(pending)}</b><div><span>To review</span><small>drafts and imports</small></div></a>}
      </div>
      {worst.length > 0 && !f.cluster && (
        <section className="pn rp-sec" aria-label="Clusters">
          <div className="ph"><h2>Clusters to look at<span className="count">{num(worst.length)}</span></h2><span className="note">Worst first. Click to see its hosts.</span></div>
          <table className="fixed adv-tbl iop-clusters">
            <thead><tr><th>Cluster</th><th className="r">Hosts</th><th className="r">Known bad</th><th className="r">Off-list</th><th className="r">Unknown</th><th className="r">Mixed</th></tr></thead>
            <tbody>
              {worst.map((x) => (
                <tr key={x.Cluster} className="adv-row" onClick={() => set({ cluster: x.Cluster })}>
                  <td><button type="button" className="linkish" onClick={(e) => { e.stopPropagation(); set({ cluster: x.Cluster }); }}>{x.Cluster.slice(x.VC.length + 1) || "(no cluster)"}</button><small className="rp-sub">{x.VC}{objectHref("cluster", { vc: x.VC, cluster: x.Cluster.slice(x.VC.length + 1) }) && <> · <Link to={objectHref("cluster", { vc: x.VC, cluster: x.Cluster.slice(x.VC.length + 1) })} onClick={(e) => e.stopPropagation()} title="The cluster's own page">open</Link></>}</small></td>
                  <td className="r">{num(x.Hosts)}</td>
                  <td className={`r${x.Bad ? " crit" : ""}`}>{num(x.Bad)}</td>
                  <td className={`r${x.OffList ? " warn" : ""}`}>{num(x.OffList)}</td>
                  <td className="r">{num(x.Unknown)}</td>
                  <td className={`r${x.Mixed ? " warn" : ""}`}>{num(x.Mixed)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
      <section className="pn rp-sec" aria-label="Hosts">
        <div className="ph"><h2>Hosts<span className="count">{num(d.Total)}</span></h2><span className="note">Worst first. Click a row for each check.</span></div>
        <div className="iop-filters">
          <FilterInput className="inp" value={f.q} onCommit={(v) => set({ q: v })} placeholder="Host or cluster" aria-label="Filter hosts" />
          <Select label="Part" prefix="Part" size="sm" value={f.component} onChange={(v) => set({ component: v })}
            options={[{ value: "", label: "All" }, ...Object.entries(COMP).filter(([k]) => d.ByComp[k]).map(([k, v]) => ({ value: k, label: v, count: d.ByComp[k] }))]} />
          <Chips label="Verdict" value={f.verdict} onChange={(v) => set({ verdict: v })} options={(["bad", "off_list", "unknown", "listed", "not_checked"] as const).filter((k) => k !== "not_checked" || c[k]).map((k) => ({ value: k, label: VERDICT[k][0], count: c[k] ?? 0 }))} />
          {f.cluster && <button type="button" className="btn xs" onClick={() => set({ cluster: "" })}>Cluster {f.cluster} ×</button>}
        </div>
        {d.Hosts.length ? (
          <table className="fixed adv-tbl iop-hosts">
            <thead><tr><th>Host</th><th>Cluster</th><th>Verdict</th><th>HBA, driver, firmware, ESXi</th><th>What is off</th></tr></thead>
            <tbody>{d.Hosts.map((h) => <HostLine key={h.Host} h={h} />)}</tbody>
          </table>
        ) : <p className="empty">No host matches these filters.{(f.verdict || f.component || f.cluster || f.q) && <> <button type="button" className="linkish" onClick={() => setF({ verdict: "", component: "", cluster: "", q: "", page: 0 })}>Clear filters</button></>}</p>}
        {pages > 1 && (
          <div className="adv-actions iop-pager">
            <button type="button" className="btn xs" disabled={f.page === 0} onClick={() => setF({ page: f.page - 1 })}>Previous</button>
            <span className="note">Page {num(f.page + 1)} of {num(pages)}</span>
            <button type="button" className="btn xs" disabled={f.page + 1 >= pages} onClick={() => setF({ page: f.page + 1 })}>Next</button>
          </div>
        )}
      </section>
      <section className="pn rp-sec" aria-label="Mixed versions" id="mixed">
        <div className="ph"><h2>Mixed versions<span className="count">{num(d.Mixed.length)}</span></h2><span className="note">Hosts that should match but do not. No pack needed.</span></div>
        {d.Mixed.length ? (
          <table className="fixed adv-tbl iop-mixed">
            <thead><tr><th>Where</th><th>What</th><th>Values</th><th>Odd hosts</th></tr></thead>
            <tbody>
              {d.Mixed.map((g) => (
                <tr key={g.scope + g.name + g.what + (g.model ?? "")}>
                  <td>{g.scope === "ucs" ? "UCS domain " : ""}{g.scope === "cluster" ? <button type="button" className="linkish" onClick={() => set({ cluster: g.name })}>{g.name}</button> : g.name}</td>
                  <td>{g.model ? `${g.model} ` : ""}{g.what.replace("HBA ", g.model ? "" : "HBA ")}</td>
                  <td className="mono">{g.values.map((v) => `${v.value} on ${num(v.hosts)}`).join(", ")}{g.unknown ? <small className="rp-sub">{num(g.unknown)} hosts unknown</small> : null}</td>
                  <td>{g.odd.slice(0, 4).map((h, i) => <Fragment key={h}>{i ? ", " : ""}<Link to={hostLink(h)}>{h.slice(h.indexOf("/") + 1)}</Link></Fragment>)}{g.odd_count > 4 ? ` +${num(g.odd_count - 4)} more` : ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : <p className="empty">Every cluster and UCS domain runs one HBA driver and firmware per model{site ? " at this site" : ""}.</p>}
      </section>
      {d.Drafts.length > 0 && (
        <div id="review" className="adv-docs">
          <div className="ph"><h2>To review<span className="count">{num(d.Drafts.length)}</span></h2><span className="note">{d.Model ? `The model (${d.Model}) drafts rows from text matrices; an admin confirms.` : "No model here: import the rows as CSV, or write them by hand."} Imported files wait for an admin too.</span></div>
          {d.Drafts.map((x) => <DraftBox key={x.key} d={x} canEdit={d.CanEdit} model={d.Model} onDone={refresh} />)}
        </div>
      )}
      <section className="pn adv-pack" aria-label="Pack" id="pack">
        {d.Pack ? (
          <p><span className="adv-packh">Interop pack</span> <b>{d.Pack.Name}</b> {d.Pack.Version} · {num(d.Rows)} rows in use ({num(d.Pack.Rows)} in the pack: {d.Pack.Files.map((x) => `${x.name} ${num(x.rows)}${x.problems ? `, ${num(x.problems)} left out` : ""}`).join("; ")}) · {Object.entries(d.ByComp).map(([k, n]) => `${COMP[k]} ${num(n)}`).join(", ")} · signed by key <span className="mono">{d.Pack.Signer}</span> · loaded {fmtDateTime(d.Pack.LoadedAt)} by {d.Pack.LoadedBy}{d.Demo ? " (sample pack)" : ""}</p>
        ) : (
          <p>No interop pack is loaded{d.Rows ? ` (${num(d.Rows)} rows from confirmed imports)` : ""}. Build one on the connected side with <span className="mono">sanset interop-pack build</span> (docs/interop.md) and load it here.</p>
        )}
        <Upload d={d} onDone={refresh} />
        {d.Pack?.Problems.length ? <details className="note"><summary>{num(d.Pack.Problems.length)} rows of the pack left out</summary><ul>{d.Pack.Problems.slice(0, 50).map((p) => <li key={p}>{p}</li>)}</ul></details> : null}
      </section>
      <RowsList n={d.Rows} />
      <section className="pn rp-sec" aria-label="Coverage">
        <div className="ph"><h2>What SANset can match</h2><span className="note">Fields per host or system, and where they come from</span></div>
        <table className="fixed adv-tbl iop-cov">
          <thead><tr><th>Field</th><th className="r">Known</th><th className="r">Unknown</th><th>From</th></tr></thead>
          <tbody>{d.Coverage.map((x) => <tr key={x.Field}><td>{x.Field}</td><td className="r">{num(x.Known)}</td><td className={`r${x.Unknown ? " warn" : ""}`}>{num(x.Unknown)}</td><td className="note">{x.From}</td></tr>)}</tbody>
        </table>
      </section>
    </>
  );
}

/** The rows in use, searchable, paged on the server. */
function RowsList({ n }: { n: number }) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [page, setPage] = useState(0);
  const path = `/api/interop/rows${qs({ q: text, offset: page * PAGE, limit: PAGE })}`;
  const q = useQuery({ queryKey: ["interop-rows", path], queryFn: ({ signal }) => api<{ Total: number; Rows: (Row & { summary: string })[] }>(path, signal), enabled: open, placeholderData: keepPreviousData });
  if (!n) return null;
  return (
    <section className="pn rp-sec" aria-label="Rows in use">
      <div className="ph"><h2>Rows in use<span className="count">{num(n)}</span></h2><button type="button" className="btn xs" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide" : "Show"}</button></div>
      {open && (
        <>
          <div className="iop-filters"><FilterInput className="inp" value={text} onCommit={(v) => { setText(v); setPage(0); }} placeholder="Model, driver, id" aria-label="Filter rows" /></div>
          {q.data ? (
            <table className="fixed adv-tbl iop-rows">
              <thead><tr><th>Row</th><th>List</th><th>What</th><th>Note</th></tr></thead>
              <tbody>{q.data.Rows.map((r) => (
                <tr key={r.id}>
                  <td className="mono">{r.id}{r.status === "bad" ? <span className="tag crit">bad</span> : null}</td>
                  <td>{SOURCE[r.source] ?? r.source}<small className="rp-sub">{r.origin}</small></td>
                  <td>{r.summary}{r.title ? <small className="rp-sub">{r.title}</small> : null}</td>
                  <td className="note">{r.note || "–"}{r.link ? <small className="rp-sub mono adv-link">{r.link}</small> : null}</td>
                </tr>
              ))}</tbody>
            </table>
          ) : <Loading what="rows" />}
          {q.data && q.data.Total > PAGE && (
            <div className="adv-actions iop-pager">
              <button type="button" className="btn xs" disabled={page === 0} onClick={() => setPage(page - 1)}>Previous</button>
              <span className="note">{num(page * PAGE + 1)}–{num(Math.min(q.data.Total, (page + 1) * PAGE))} of {num(q.data.Total)}</span>
              <button type="button" className="btn xs" disabled={(page + 1) * PAGE >= q.data.Total} onClick={() => setPage(page + 1)}>Next</button>
            </div>
          )}
        </>
      )}
    </section>
  );
}
