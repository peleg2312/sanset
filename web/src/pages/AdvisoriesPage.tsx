// Advisories: the signed pack of vendor advisories, release-note bugs and
// end-of-support dates, matched by SANset against the versions it polls
// (internal/api/advisories.go, docs/advisories.md). Text-only advisories get
// a rule drafted by the model; an admin confirms it before it is matched.
import { ErrText } from "../components/ErrText";
import "./storage.css";
import "./fabric.css";
import "./security.css";
import { Fragment, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, api, arrayLabel, enc, fmtDateTime, num } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { ArrayLink } from "../components/ArrayLink";
import { useUrlState } from "../components/urlState";
import { usePresent } from "../components/present";
import { coverageShown } from "../sitetext";
import { objectHref } from "../links";

type Range = { from?: string; to?: string; below?: string; prefix?: string };
type Rule = {
  id: string; kind?: string; vendor?: string; product: string; title: string; severity: string; summary?: string; link?: string;
  published?: string; affected?: Range[]; fixed_in?: string[]; models?: string[]; features?: string[]; workaround?: string; source?: string;
};
type Hit = { name: string; where?: string; model?: string; version: string; status: "affected" | "check"; why?: string; fix?: string };
type Match = { rule: Rule; hits: Hit[]; affected: number; check: number; of: number; no_version: number };
type EOSRow = { eos: { product: string; title: string; end_of_support: string; note?: string; link?: string }; days: number; hits: Hit[] };
type Draft = { rule: Rule; applies: boolean; evidence?: string; evidence_found: boolean; problem?: string; status: string; by: string; at: string; model?: string };
type Doc = { ID: string; Title: string; Vendor: string; Product: string; Link: string; Status: "none" | "draft" | "active" | "rejected"; Draft: Draft | null; Excerpt: string };
type Coverage = { Product: string; Name: string; Known: number; NoVersion: number; Note: string };
type Pack = { Name: string; Version: string; Built: string; BuiltBy: string; Notes: string; Signer: string; LoadedAt: string; LoadedBy: string; Rules: number; EOS: number; Docs: number; Active: number };
export type Resp = {
  Pack: Pack | null; Matches: Match[]; EOS: EOSRow[]; Docs: Doc[]; Coverage: Coverage[]; Counts: Record<string, number>;
  CanEdit: boolean; Why: string; Model: string; Where: string; Demo: boolean; Off?: string; Errors: string[];
};

const PRODUCT: Record<string, string> = { powermax: "PowerMax", powerflex: "PowerFlex", ontap: "ONTAP", mds: "MDS", ucs: "UCS", esxi: "ESXi", hba: "HBA" };
const sevTag = (s: string) => (s === "critical" ? "crit" : s === "high" ? "warn" : "info");

function ranges(r: Rule): string {
  const parts = (r.affected ?? []).map((g) =>
    g.prefix && !g.from && !g.to && !g.below ? `${g.prefix}.x` : g.from && g.below ? `${g.from} to before ${g.below}` : g.from && g.to ? `${g.from} to ${g.to}` : g.below ? `before ${g.below}` : g.to ? `up to ${g.to}` : `${g.from} and later`);
  return parts.join(", ") || "any version";
}

/** A system that a rule hits, linked to its page: PowerMax and PowerFlex to the array, an ONTAP node to its cluster, MDS to the switch. */
function hitName(h: Hit, product: string) {
  switch (product) {
    case "powermax": case "powerflex": return <ArrayLink name={h.name} />;
    case "ontap": return objectHref("node", { cluster: h.where, node: h.name }) ? <Link to={objectHref("node", { cluster: h.where, node: h.name })} title={`Node ${h.name} of cluster ${h.where}`}>{h.name}</Link> : <>{h.name}</>;
    case "mds": return <Link to={`/fabric/${enc(h.name)}`}>{h.name}</Link>;
    default: return <>{h.name}</>;
  }
}

/** The first few systems inline (linked), the rest counted: the culprits without opening the row. */
function HitList({ hits, product, max = 3 }: { hits: Hit[]; product: string; max?: number }) {
  if (!hits.length) return null;
  return (
    <small className="rp-sub adv-names" onClick={(e) => e.stopPropagation()}>
      {hits.slice(0, max).map((h, i) => <Fragment key={h.name}>{i ? ", " : ""}{hitName(h, product)}</Fragment>)}
      {hits.length > max ? ` +${num(hits.length - max)} more` : ""}
    </small>
  );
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

function MatchRow({ m }: { m: Match }) {
  const [open, setOpen] = useState(false);
  const r = m.rule;
  return (
    <Fragment>
      <tr className="adv-row" onClick={() => setOpen(!open)}>
        <td><span className={`tag ${sevTag(r.severity)}`}>{r.severity}</span></td>
        <td className="mono"><button type="button" className="linkish" aria-expanded={open} onClick={(e) => { e.stopPropagation(); setOpen(!open); }}>{r.id}</button>{r.source?.startsWith("draft:") && <small className="rp-sub" title="Drafted by the model from the advisory text and confirmed by an admin">reviewed draft</small>}</td>
        <td>{r.title}<small className="rp-sub">{PRODUCT[r.product]} {ranges(r)}{r.features?.length ? ` · needs ${r.features.join(", ")}` : ""}</small></td>
        <td><b>{num(m.affected)}</b> of {num(m.of)} affected{m.check ? <>, <span title="The version matches; a condition SANset cannot see decides it">{num(m.check)} to check</span></> : null}<HitList hits={m.hits.filter((h) => h.status === "affected").length ? m.hits.filter((h) => h.status === "affected") : m.hits} product={r.product} /></td>
        <td className="mono">{r.fixed_in?.join(", ") || "–"}</td>
      </tr>
      {open && (
        <tr className="adv-detail">
          <td colSpan={5}>
            {r.summary && <p>{r.summary}</p>}
            {r.workaround && <p><b>Workaround:</b> {r.workaround}</p>}
            {r.link && <p className="note">Vendor page (open on a connected PC): <span className="mono adv-link">{r.link}</span></p>}
            <table className="fixed adv-hits">
              <thead><tr><th>System</th><th>Where</th><th>Model</th><th>Version</th><th>Fix</th><th>State</th></tr></thead>
              <tbody>
                {m.hits.map((h) => (
                  <tr key={h.name}>
                    <td className="mono">{hitName(h, r.product)}</td><td>{h.where || "–"}</td><td>{h.model || "–"}</td><td className="mono">{h.version}</td><td className="mono">{h.fix || "–"}</td>
                    <td>{h.status === "affected" ? <span className="tag crit">affected</span> : <span className="tag warn" title={h.why}>check: {h.why?.replace(/^SANset cannot see: /, "")}</span>}</td>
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

function DocRow({ d, canEdit, model, onDone }: { d: Doc; canEdit: boolean; model: string; onDone: () => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [edit, setEdit] = useState<string | null>(null);
  const [text, setText] = useState<string | null>(null);
  const act = async (f: () => Promise<unknown>) => {
    setBusy(true); setErr("");
    try { await f(); setEdit(null); onDone(); } catch (e) { setErr((e as Error).message); } finally { setBusy(false); }
  };
  const draft = d.Draft;
  const review = (action: string, rule?: Rule) => act(() => send("PUT", `/api/advisories/docs/${enc(d.ID)}`, JSON.stringify({ Action: action, Rule: rule })));
  const confirmEdited = () => {
    try { review("confirm", JSON.parse(edit ?? "")); } catch { setErr("The rule is not valid JSON."); }
  };
  const blank: Rule = { id: d.ID, product: d.Product || "", title: d.Title, severity: "high", affected: [{ from: "", below: "" }], fixed_in: [] };
  return (
    <section className="pn adv-doc" aria-label={d.ID}>
      <div className="ph">
        <h3><span className="mono">{d.ID}</span> {d.Title}</h3>
        <span className={`tag ${d.Status === "active" ? "ok" : d.Status === "draft" ? "warn" : "info"}`}>{d.Status === "none" ? "no rule yet" : d.Status === "draft" ? "waiting for review" : d.Status === "active" ? "confirmed, matched" : "rejected"}</span>
      </div>
      <p className="note">{d.Excerpt.slice(0, 260)}{d.Excerpt.length > 260 ? "…" : ""} <button type="button" className="linkish" onClick={async () => setText(text ? null : ((await api<{ Doc: { text: string } }>(`/api/advisories/docs/${enc(d.ID)}`)).Doc.text))}>{text ? "Hide text" : "Full text"}</button></p>
      {text && <pre className="adv-text">{text}</pre>}
      {draft && (
        <div className="adv-draft">
          <p>
            <b>{draft.status === "active" ? "Rule" : "Draft"}:</b> {PRODUCT[draft.rule.product] ?? draft.rule.product} {ranges(draft.rule)}
            {draft.rule.fixed_in?.length ? `, fixed in ${draft.rule.fixed_in.join(", ")}` : ""}, {draft.rule.severity}
            {draft.rule.features?.length ? `, needs ${draft.rule.features.join(", ")}` : ""}
            <small className="rp-sub">{draft.model ? `drafted by ${draft.model}; ` : ""}{draft.status === "draft" ? "by" : `${draft.status} by`} {draft.by}, {fmtDateTime(draft.at)}</small>
          </p>
          {draft.evidence && <p className="note">Quote: “{draft.evidence}” {draft.evidence_found ? <span className="tag ok">found in the text</span> : <span className="tag crit">not in the text: check it</span>}</p>}
          {!draft.applies && <p className="note warn">The model found no usable version in this text.</p>}
          {draft.problem && <p className="note warn">Not valid yet: {draft.problem}</p>}
        </div>
      )}
      {canEdit && (
        <div className="adv-actions">
          {model && d.Status !== "active" && <button type="button" className="btn xs" disabled={busy} onClick={() => act(() => send("POST", `/api/advisories/docs/${enc(d.ID)}/draft`))}>{draft ? "Draft again" : "Draft a rule"}</button>}
          {d.Status !== "active" && <button type="button" className="btn xs" disabled={busy} onClick={() => setEdit(JSON.stringify(draft?.rule ?? blank, null, 2))}>{draft ? "Edit" : "Write the rule"}</button>}
          {draft && d.Status === "draft" && !draft.problem && <button type="button" className="btn xs primary" disabled={busy} onClick={() => review("confirm")}>Confirm</button>}
          {d.Status === "draft" && <button type="button" className="btn xs" disabled={busy} onClick={() => review("reject")}>Reject</button>}
          {d.Status !== "none" && <button type="button" className="btn xs" disabled={busy} onClick={() => review("reset")}>Reset</button>}
          {busy && <span className="note">Working…</span>}
        </div>
      )}
      {edit !== null && (
        <div className="adv-edit">
          <textarea className="inp mono" rows={14} value={edit} onChange={(e) => setEdit(e.target.value)} aria-label="Rule (JSON)" />
          <div className="adv-actions">
            <button type="button" className="btn xs primary" disabled={busy} onClick={confirmEdited}>Confirm this rule</button>
            <button type="button" className="btn xs" onClick={() => setEdit(null)}>Cancel</button>
            <span className="note">product: powermax, powerflex, ontap, mds, ucs, esxi, hba · severity: critical, high, medium, low · features: srdf, snapvx, nvme, port_64g, port_32g, san_analytics, metro, compression</span>
          </div>
        </div>
      )}
      {err && <p className="note warn" role="alert">{err}</p>}
    </section>
  );
}

function Upload({ d, onDone }: { d: Resp; onDone: () => void }) {
  const input = useRef<HTMLInputElement>(null);
  const [msg, setMsg] = useState("");
  const [busy, setBusy] = useState(false);
  const load = async (f: File) => {
    setBusy(true); setMsg("");
    try {
      await send("POST", "/api/advisories/pack", f, "application/octet-stream");
      setMsg(`Loaded ${f.name}.`);
      onDone();
    } catch (e) { setMsg((e as Error).message); } finally { setBusy(false); if (input.current) input.current.value = ""; }
  };
  // The server's reason names a "Sign-in tab" that is not on this page: say where it is.
  if (!d.CanEdit) return d.Why ? <p className="note">{d.Why.startsWith("Set sign-in first") ? <>Loading a pack needs an admin, and admins need sign-in: set it up in <Link to="/settings?tab=auth">Settings</Link> first.</> : d.Why}</p> : null;
  return (
    <div className="adv-actions">
      <input ref={input} type="file" accept=".tar.gz,.tgz,.zip" hidden onChange={(e) => e.target.files?.[0] && load(e.target.files[0])} />
      <button type="button" className="btn xs" disabled={busy} onClick={() => input.current?.click()}>{d.Pack ? "Load a newer pack" : "Load a pack"}</button>
      {d.Pack && <button type="button" className="btn xs danger" disabled={busy} onClick={() => confirm("Remove the advisory pack and its reviewed drafts?") && send("DELETE", "/api/advisories/pack").then(onDone, (e) => setMsg(e.message))}>Remove</button>}
      {msg && <span className="note" role="status">{msg}</span>}
    </div>
  );
}

export function AdvisoriesPage() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["advisories"], queryFn: ({ signal }) => api<Resp>("/api/advisories", signal), refetchInterval: 5 * 60_000 });
  const [{ sev }, setUrl] = useUrlState({ sev: "" });
  const setSev = (v: string) => setUrl({ sev: v });
  const pr = usePresent();
  if (q.isPending) return <Loading what="advisories" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const refresh = () => { qc.invalidateQueries({ queryKey: ["advisories"] }); qc.invalidateQueries({ queryKey: ["problems"] }); };
  const matches = d.Matches.filter((m) => !sev || (sev === "other" ? m.rule.severity !== "critical" && m.rule.severity !== "high" : m.rule.severity === sev));
  const pending = d.Docs.filter((x) => x.Status === "none" || x.Status === "draft").length;
  const crit = d.Counts.critical ?? 0, high = d.Counts.high ?? 0;
  const other = d.Matches.filter((m) => m.affected > 0 && m.rule.severity !== "critical" && m.rule.severity !== "high").length;
  const packPanel = (
    <section className="pn adv-pack" aria-label="Pack" id="pack">
      {d.Pack ? (
        <p><span className="adv-packh">Advisory pack</span> <b>{d.Pack.Name}</b> {d.Pack.Version} · {num(d.Pack.Active)} rules in use ({num(d.Pack.Rules)} in the pack), {num(d.Pack.EOS)} end-of-support dates, {num(d.Pack.Docs)} text advisories · signed by key <span className="mono">{d.Pack.Signer}</span> · loaded {fmtDateTime(d.Pack.LoadedAt)} by {d.Pack.LoadedBy}{d.Demo ? " (sample pack)" : ""}</p>
      ) : (
        <p>No advisory pack is loaded. Build one on the connected side with <span className="mono">sanset advisory-pack build</span> (docs/advisories.md) and load it here.</p>
      )}
      <Upload d={d} onDone={refresh} />
    </section>
  );
  return (
    <>
      <div className="st-head">
        <div><h1>Advisories<small>{d.Pack ? (crit + high ? `${num(crit)} critical, ${num(high)} high` : "nothing critical hits the estate") : "no pack loaded"}</small></h1><Purpose everySite /></div>
        <details className="fz-how rp-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li>Someone on the connected side builds a <b>signed pack</b> (vendor advisories, release-note bugs, end-of-support dates) and an admin loads it here. Only packs signed by a trusted key (the upgrade key) load.</li>
            <li>SANset matches each rule against the versions it polls: PowerMax ucode, ONTAP, NX-OS, PowerFlex. <b>Check</b> means the version matches but a condition SANset cannot see (NVMe in use, a model) is unknown.</li>
            <li>Advisories that come as text only: the model drafts a rule and quotes its evidence; nothing is matched until an admin confirms it. Without a model, write the rule by hand.</li>
          </ul>
        </details>
      </div>
      {d.Off && <p className="note warn">{d.Off}</p>}
      {d.Errors.length ? <p className="note warn">Some versions are missing: <ErrText list={d.Errors} /></p> : null}
      {!d.Pack && packPanel}
      {d.Pack && (
        <>
          <p className="note adv-packline">Pack <b>{d.Pack.Name}</b> {d.Pack.Version}{d.Demo ? " (sample)" : ""}, loaded {fmtDateTime(d.Pack.LoadedAt)} by {d.Pack.LoadedBy}. <a href="#pack">Pack details</a></p>
          <div className="st-kpis adv-kpis">
            {([["critical", "Critical", crit, "crit"], ["high", "High", high, "warn"], ["other", "Medium and low", other, ""]] as const).map(([k, t, n, cls]) => (
              <button key={k} type="button" className={`kpi${n ? ` ${cls}` : ""}`} aria-pressed={sev === k} onClick={() => setSev(sev === k ? "" : k)}>
                <b>{num(n)}</b><div><span>{t}</span><small>advisories that hit</small></div>
              </button>
            ))}
            <a className={`kpi${d.EOS.some((e) => e.days < 0) ? " crit" : d.EOS.length ? " warn" : ""}`} href="#eos"><b>{num(d.EOS.length)}</b><div><span>End of support</span><small>dates that hit</small></div></a>
            <a className={`kpi${pending ? " warn" : ""}`} href="#review"><b>{num(pending)}</b><div><span>To review</span><small>text advisories</small></div></a>
          </div>
          <section className="pn rp-sec" aria-label="Matches">
            <div className="ph"><h2>Advisories that hit the estate<span className="count">{num(matches.length)}</span></h2><span className="note">Worst first. Click a row for the systems.</span></div>
            {matches.length ? (
              <table className="fixed adv-tbl adv-match">
                <thead><tr><th>Severity</th><th>Advisory</th><th>What</th><th>Systems</th><th>Fixed in</th></tr></thead>
                <tbody>{matches.map((m) => <MatchRow key={m.rule.id} m={m} />)}</tbody>
              </table>
            ) : <p className="empty">No advisory in the pack hits a polled version{sev ? " at this severity" : ""}.</p>}
          </section>
          <section className="pn rp-sec" aria-label="End of support" id="eos">
            <div className="ph"><h2>End of support<span className="count">{num(d.EOS.length)}</span></h2><span className="note">Nearest first</span></div>
            {d.EOS.length ? (
              <table className="fixed adv-tbl adv-eos">
                <thead><tr><th>When</th><th>What</th><th>Systems</th><th>Next step</th></tr></thead>
                <tbody>
                  {d.EOS.map((e) => (
                    <tr key={e.eos.product + e.eos.title}>
                      <td><span className={`tag ${e.days < 0 ? "crit" : e.days < 180 ? "warn" : "info"}`}>{e.days < 0 ? `since ${e.eos.end_of_support}` : e.eos.end_of_support}</span><small className="rp-sub">{e.days < 0 ? `ended ${num(-e.days)} days ago` : `in ${num(e.days)} days`}</small></td>
                      <td>{e.eos.title.startsWith(PRODUCT[e.eos.product] ?? "\u0000") ? "" : `${PRODUCT[e.eos.product] ?? ""} `}{e.eos.title}</td>
                      <td title={e.hits.map((h) => `${e.eos.product === "powermax" ? arrayLabel(h.name) : h.name} ${h.version}`).join("\n")}><b>{num(e.hits.length)}</b> {e.hits.length === 1 ? "system" : "systems"}<HitList hits={e.hits} product={e.eos.product} /></td>
                      <td>{e.eos.note || "–"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            ) : <p className="empty">No polled system is past or near an end-of-support date in the pack.</p>}
          </section>
          <div id="review" className="adv-docs">
            <div className="ph"><h2>Text advisories<span className="count">{num(d.Docs.length)}</span></h2><span className="note">{d.Model ? `The model (${d.Model}) drafts; an admin confirms.` : "No model here: write each rule by hand, or ask for it as JSON in the pack."}</span></div>
            {d.Docs.length ? d.Docs.map((x) => <DocRow key={x.ID} d={x} canEdit={d.CanEdit} model={d.Model} onDone={refresh} />) : <p className="note">The pack carries no text-only advisories.</p>}
          </div>
        </>
      )}
      {d.Pack && packPanel}
      <section className="pn rp-sec" aria-label="Coverage">
        <div className="ph"><h2>What SANset can match</h2><span className="note">Versions it polls, per product</span></div>
        <table className="fixed adv-tbl adv-cov">
          <thead><tr><th>Product</th><th className="r">With a version</th><th className="r">Without</th><th>Note</th></tr></thead>
          <tbody>{d.Coverage.filter((c) => coverageShown(c.Product, pr)).map((c) => <tr key={c.Product}><td>{c.Name}</td><td className="r">{num(c.Known)}</td><td className={`r${c.NoVersion ? " warn" : ""}`}>{num(c.NoVersion)}</td><td className="note">{c.Note}</td></tr>)}</tbody>
        </table>
      </section>
    </>
  );
}
