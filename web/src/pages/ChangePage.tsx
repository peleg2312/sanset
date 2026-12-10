import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ErrLine } from "../components/Status";
import "./fabric.css";
import { Purpose } from "../components/Purpose";
import { has, usePresent } from "../components/present";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { api, copyText, enc, fmtTime, num, postJSON, type AIStatus, type FabricOverview, type PlanCheck, type PlanResp, type SavedPlan } from "../api";
import { FollowUp, Gaps, Quiet } from "./ChangeFollow";

// Caveats: limits shared by several steps (transit switches, zoning-only lanes), sent once by newer servers.
type PlanOut = PlanResp & { Caveats?: string[] | null };

const verdictText: Record<PlanCheck["Verdict"], string> = { safe: "Safe", check: "Check", stop: "Stop", unknown: "Not checked" };

const generic = { a1: "mds-a-01", a3: "mds-a-03", b1: "mds-b-01", host: "esx-r07-15/16" };
// The example with names this estate has, so the demo answers with verdicts and not "not found".
const exampleText = (n: typeof generic) => `CHG-48213, Tue 22:00
1. Replace SFP on ${n.a1} fc1/12
2. NX-OS upgrade on ${n.a3}
3. Reboot ${n.host} for BIOS
4. Firmware on ${n.b1}
5. Move SG_SQL_PRD to director FA-3D
6. Take pflex-01/sds-03 down for BIOS
7. Then pflex-01/sds-04`;

const kindName: Record<string, string> = { host: "host", cluster: "cluster", switch: "switch", port: "port", fabric: "fabric", fi: "FI", lun: "LUN",
  array: "PowerMax", arrayport: "array port", director: "director", sds: "SDS", pfpd: "protection domain", pfpool: "PowerFlex pool", pfgateway: "PowerFlex gateway" };

function targetLabel(k: string, v: string) {
  if (k === "host") return v.split("/").slice(1).join("/");
  if (k === "lun") return v.length > 18 ? v.slice(0, 8) + "…" + v.slice(-6) : v;
  return v;
}

// Change words the team's runbooks use; only those in the plan go in the team notes search.
const changeWords = ["maintenance", "reboot", "removal", "remove", "upgrade", "firmware", "replace", "sfp", "migrate", "move", "decommission", "unmask", "zoning", "rebuild"];

/** The objects the check found in the plan, and the change words it uses: at most 300 characters. */
function planQuery(text: string, r: PlanResp): string {
  const steps = [...(r.Steps ?? []), ...(r.Together ? [r.Together] : [])];
  const objs = steps.flatMap((c) => (c.Targets ?? []).map((t) => targetLabel(t.Kind, t.Value)));
  const low = text.toLowerCase();
  return notesQuery([...objs, ...changeWords.filter((w) => low.includes(w))], 300);
}

/** One line per step, for the change ticket. */
function asText(r: PlanOut) {
  const lines = ["SANset change check", ""];
  for (const s of r.Steps ?? []) lines.push(`${s.N}. ${s.Text}: ${verdictText[s.Verdict].toUpperCase()}${s.PFVerdict ? ` (PowerFlex: ${s.PFVerdict})` : ""}. ${s.Finding}`);
  if (r.Together) lines.push(`${r.Together.Text}: ${verdictText[r.Together.Verdict].toUpperCase()}. ${r.Together.Finding}`);
  lines.push("", ...r.Summary);
  if (r.Caveats?.length) lines.push("", "Not counted:", ...r.Caveats.map((c) => `- ${c}`));
  if (r.Gaps?.length) lines.push("", "Missing from the plan:", ...r.Gaps.map((g) => `- ${g.Text}`));
  if (r.Quiet?.Windows?.length) lines.push("", "Quietest: " + r.Quiet.Windows.map((w) => `${w.Label} (load ${w.LoadPct}% of peak)`).join(", "));
  return lines.join("\n");
}

function VMs({ c }: { c: PlanCheck }) {
  if (!c.VMs?.length) return null;
  return (
    <details className="plan-vms">
      <summary>{num(c.VMsTotal ?? 0)} VMs that lose every path</summary>
      <p>{c.VMs.map((v, i) => <span key={v.VC + v.Name}>{i ? ", " : ""}<Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link></span>)}{(c.VMsTotal ?? 0) > c.VMs.length ? ` and ${num((c.VMsTotal ?? 0) - c.VMs.length)} more` : ""}</p>
    </details>
  );
}

function LUNs({ c }: { c: PlanCheck }) {
  if (!c.LUNs?.length) return null;
  return (
    <details className="plan-vms">
      <summary>{c.LUNs.length} {c.LUNs.length === 1 ? "LUN" : "LUNs"}</summary>
      <table className="plan-luns"><tbody>
        {c.LUNs.map((l) => (
          <tr key={l.NAA}><td>{l.Verdict === "not_found" ? l.NAA : <Link to={`/luns/${enc(l.NAA)}`}>{l.NAA}</Link>}</td><td className={`pv-${l.Verdict}`}>{l.Verdict.replace(/_/g, " ")}</td><td>{l.Reason}</td></tr>
        ))}
      </tbody></table>
    </details>
  );
}

// Kinds the impact page answers: a step's target links there for the full list.
const impactKinds = new Set(["switch", "port", "fi", "fabric", "host", "array", "arrayport", "director", "sds", "pfpd", "pfpool", "pfgateway"]);

/** Where a step's target opens: its own page (host, switch, LUN), else its maintenance impact. */
function targetHref(k: string, v: string): string {
  if (k === "host" && v.includes("/")) { const [vc, ...h] = v.split("/"); return `/hosts/${enc(vc)}/${enc(h.join("/"))}`; }
  if (k === "switch") return `/fabric/${enc(v)}`;
  if (k === "lun") return `/luns/${enc(v)}`;
  if (impactKinds.has(k)) return `/impact?kind=${enc(k)}&value=${enc(v)}`;
  return "";
}

function Target({ k, v, gone }: { k: string; v: string; gone?: boolean }) {
  const label = `${kindName[k] ?? k} ${targetLabel(k, v)}`;
  const href = gone ? "" : targetHref(k, v); // a NAA SANset does not know has no page to open
  return href ? <Link className="chg-tg" to={href} title={href.startsWith("/impact") ? "What loses its path if it goes down" : `Open ${targetLabel(k, v)}`}>{label}</Link> : <span>{label}</span>;
}

function Row({ c }: { c: PlanCheck }) {
  const one = c.Targets?.length === 1 && impactKinds.has(c.Targets[0].Kind) && !targetHref(c.Targets[0].Kind, c.Targets[0].Value).startsWith("/impact") ? c.Targets[0] : null;
  return (
    <tr className={`plan-${c.Verdict}`}>
      <td className="plan-step">{c.N ? `${c.N}. ` : ""}{c.Text}
        {(c.Targets?.length ?? 0) > 0 && <div className="plan-tg">{c.Targets!.slice(0, 8).map((t) => <Target key={t.Kind + t.Value} k={t.Kind} v={t.Value} gone={t.Kind === "lun" && c.LUNs?.some((l) => l.Verdict === "not_found" && l.NAA.toLowerCase() === t.Value.toLowerCase())} />)}{one && <Link to={`/impact?kind=${enc(one.Kind)}&value=${enc(one.Value)}`} className="chg-imp">full impact</Link>}{(c.Targets?.length ?? 0) > 8 && <span>+{c.Targets!.length - 8}</span>}{c.Sites?.map((s) => <span key={"site:" + s} className="plan-site" title="Site">@ {s}</span>)}</div>}
      </td>
      <td><b className={`plan-v plan-v-${c.Verdict}`}>{verdictText[c.Verdict]}</b>{c.PFVerdict && <div className="note">PowerFlex: {c.PFVerdict}</div>}</td>
      <td>{c.Finding}<VMs c={c} /><LUNs c={c} /></td>
    </tr>
  );
}

/** "1 stop · 4 check · 2 safe": the verdicts at a glance, worst first. */
function Tally({ r }: { r: PlanResp }) {
  const all = [...(r.Steps ?? []), ...(r.Together ? [r.Together] : [])];
  const order: PlanCheck["Verdict"][] = ["stop", "check", "safe", "unknown"];
  const parts = order.map((v) => [v, all.filter((c) => c.Verdict === v).length] as const).filter(([, n]) => n > 0);
  if (!parts.length) return null;
  return <small className="chg-tally">{parts.map(([v, n]) => <b key={v} className={`plan-v plan-v-${v}`}>{n} {verdictText[v].toLowerCase()}</b>)}</small>;
}

const planKey = "sanset.plan";
type StoredPlan = { text: string; r: PlanResp; at?: number };
function loadPlan(): StoredPlan | null {
  try {
    const v = JSON.parse(sessionStorage.getItem(planKey) ?? "null") as StoredPlan | null;
    return v && typeof v.text === "string" && v.r && Array.isArray(v.r.Summary) ? v : null;
  } catch {
    return null; // storage blocked or an old shape
  }
}
function savePlan(v: StoredPlan) {
  try {
    sessionStorage.setItem(planKey, JSON.stringify(v));
  } catch {
    /* full or blocked: the answer just does not survive a reload */
  }
}

/** A datetime-local value ("2026-12-09T22:00") for a Date. */
function localInput(d: Date) {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

/** Save a checked plan with its ticket and window, for the follow-up after the window. */
function SavePlan({ text, onSaved }: { text: string; onSaved: (id: string) => void }) {
  const qc = useQueryClient();
  const start = new Date(Date.now() + 86400e3);
  start.setHours(22, 0, 0, 0);
  const [ticket, setTicket] = useState(() => /\b(CHG|CRQ|RFC|CR)[-\s]?\d{3,}\b/i.exec(text)?.[0] ?? "");
  const [from, setFrom] = useState(localInput(start));
  const [to, setTo] = useState(localInput(new Date(start.getTime() + 4 * 3600e3)));
  const save = useMutation({
    mutationFn: () => postJSON<{ Plan: SavedPlan }>("/api/plans", { Text: text, Ticket: ticket.trim(), From: new Date(from).toISOString(), To: new Date(to).toISOString() }),
    onSuccess: (d) => { qc.invalidateQueries({ queryKey: ["plans"] }); onSaved(d.Plan.ID); },
  });
  return (
    <form className="plan-save" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
      <b>Follow it up</b>
      <label>Ticket <input value={ticket} onChange={(e) => setTicket(e.target.value)} placeholder="CHG0012377" required maxLength={64} /></label>
      <label>From <input type="datetime-local" value={from} onChange={(e) => setFrom(e.target.value)} required /></label>
      <label>To <input type="datetime-local" value={to} onChange={(e) => setTo(e.target.value)} required /></label>
      <button type="submit" className="btn sm" disabled={save.isPending || !ticket.trim()}>{save.isPending ? "Saving…" : "Save plan"}</button>
      <span className="note">After the window SANset compares each step with what changed.</span>
      {save.isError && <span className="crit" role="alert">{save.error.message}</span>}
    </form>
  );
}

/** Check a change: paste the plan as written, SANset checks every step against the SAN map. */
export function ChangePage() {
  const present = usePresent();
  const [sp, setSp] = useSearchParams();
  const tab = sp.get("tab") === "follow" ? "follow" : "check";
  const setTab = (t: string, open = "") => setSp(t === "follow" ? (open ? { tab: t, plan: open } : { tab: t }) : {}, { replace: true });
  const st = useQuery({ queryKey: ["ai"], queryFn: ({ signal }) => api<AIStatus>("/api/ai", signal), staleTime: Infinity, retry: false });
  // The plan and its answer stay for this tab: opening a VM from the answer and coming Back (or a reload)
  // shows them again instead of an empty box.
  const fab = useQuery({ queryKey: ["fabric"], queryFn: ({ signal }) => api<FabricOverview>("/api/fabric", signal), staleTime: 300_000 });
  const hq = useQuery({ queryKey: ["plan-host"], queryFn: ({ signal }) => api<{ Rows: { Name: string }[] | null }>("/api/hosts?limit=1", signal), staleTime: 300_000 });
  const swA = (fab.data?.Switches ?? []).filter((x) => x.Fabric === "A").map((x) => x.Name);
  const swB = (fab.data?.Switches ?? []).filter((x) => x.Fabric === "B").map((x) => x.Name);
  const example = exampleText({ a1: swA[0] ?? generic.a1, a3: swA[2] ?? swA[swA.length - 1] ?? generic.a3, b1: swB[0] ?? generic.b1, host: hq.data?.Rows?.[0]?.Name ?? generic.host });
  const [saved] = useState(loadPlan);
  const [text, setText] = useState(saved?.text ?? "");
  const [copied, setCopied] = useState(false);
  const check = useMutation({
    mutationFn: (t: string) => postJSON<PlanResp>("/api/plan/check", { Text: t }),
    onSuccess: (r, t) => savePlan({ text: t, r, at: Date.now() }),
  });
  // The plan as checked, not as typed since: the notes follow the result on screen.
  const checked = check.variables ?? saved?.text ?? "";
  const r: PlanOut | undefined = check.isIdle ? saved?.r : check.data;
  const model = st.data?.Model;
  return (
    <>
      <div className="st-head">
        <div><h1>Check a change</h1><Purpose /></div>
      </div>
      <div className="tabs plan-tabs" role="tablist" aria-label="Check or follow up">
        <button id="tab-check" role="tab" type="button" aria-selected={tab === "check"} onClick={() => setTab("check")}>Check</button>
        <button id="tab-follow" role="tab" type="button" aria-selected={tab === "follow"} onClick={() => setTab("follow")}>Follow up</button>
      </div>
      {tab === "follow" ? <FollowUp open={sp.get("plan") ?? ""} setOpen={(id) => setTab("follow", id)} /> : <>
      <div className={!r && !check.isPending ? "chk-start" : undefined}>
      <section className="pn">
        <div className="pb">
          <form onSubmit={(e) => { e.preventDefault(); if (text.trim()) check.mutate(text); }}>
            <label htmlFor="plan" className="note">Paste the plan, ticket text or a list of NAAs. You get a verdict per step.{model ? ` ${model} reads it.` : ""}</label>
            <textarea id="plan" className="plan-in" rows={r ? Math.min(5, Math.max(3, text.split("\n").length)) : 9} value={text} onChange={(e) => setText(e.target.value)} placeholder={example} spellCheck={false} />
            <div className="plan-actions">
              <button type="submit" className="btn sm primary" disabled={!text.trim() || check.isPending}>{check.isPending ? "Checking…" : "Check the plan"}</button>
              {!text && <button type="button" className="btn sm" onClick={() => { setText(example); check.mutate(example); }}>Try the example</button>}
            </div>
          </form>
          {check.isError && <ErrLine onRetry={() => check.variables !== undefined && check.mutate(check.variables)}>Could not check: {check.error.message}</ErrLine>}
        </div>
      </section>
      {!r && !check.isPending && (
        <section className="pn fz-what" aria-label="What SANset checks">
          {has(present, ["MDS", "UCS"]) && <div><b>Switch, port, FI, fabric</b><span>VMs that lose every path</span></div>}
          {has(present, ["VMware"]) && <div><b>Host reboot</b><span>Can the rest of its cluster take its VMs</span></div>}
          <div><b>NAA list</b><span>LUNs still in use, or to unmask first</span></div>
          {has(present, ["PowerFlex"]) && <div><b>PowerFlex SDS, domain, pool, gateway</b><span>Survivable, check first, lose access or management only; wait for the rebuild between SDSs</span></div>}
          <div><b>Several network or SDS steps</b><span>VMs cut off only if done in one window</span></div>
          <p className="fz-what-key">
            <span><b className="plan-v plan-v-safe">Safe</b> nothing loses access</span>
            <span><b className="plan-v plan-v-check">Check</b> confirm first</span>
            <span><b className="plan-v plan-v-stop">Stop</b> VMs lose access</span>
          </p>
        </section>
      )}
      </div>
      {check.isPending && <span className="skel skel-pn" style={{ height: 220, marginTop: 16 }} aria-hidden="true" />}
      {r && (
        <section className="pn plan-out" aria-live="polite">
          <div className="ph">
            <h2>{(r.Steps ?? []).length} step{(r.Steps ?? []).length === 1 ? "" : "s"}<Tally r={r} /></h2>
            <div className="tools">
              <span className="note">{r.ParsedBy === "sanset" ? "Read by SANset" : `Read by ${r.ParsedBy}`} · {(r.Ms / 1000).toFixed(1)} s</span>
              <button type="button" className="btn sm" onClick={() => { copyText(asText(r)).then((ok) => { if (ok) { setCopied(true); setTimeout(() => setCopied(false), 2000); } }); }}>{copied ? "Copied" : "Copy for the ticket"}</button>
            </div>
          </div>
          <div className="pb">
            {check.isIdle && saved?.at && <p className="note">Checked at {fmtTime(new Date(saved.at).toISOString())}. Check the plan again for the map as it is now.</p>}
            {r.Note && <p className="note">{r.Note}</p>}
            <div className="plan-sum">{r.Summary.map((s) => <p key={s}>{s}</p>)}</div>
            <table className="plan-tbl">
              <thead><tr><th>Step</th><th>Verdict</th><th>What SANset found</th></tr></thead>
              <tbody>
                {(r.Steps ?? []).map((c) => <Row key={c.N} c={c} />)}
                {r.Together && <Row c={r.Together} />}
              </tbody>
            </table>
            {r.Caveats?.length ? (
              <details className="chg-cav">
                <summary title="What the step checks above do not count, and why">What these checks do not count ({r.Caveats!.length})</summary>
                <ul>{r.Caveats!.map((c) => <li key={c}>{c}</li>)}</ul>
              </details>
            ) : null}
            <Gaps gaps={r.Gaps} />
            <Quiet q={r.Quiet} />
            <SavePlan text={text} onSaved={(id) => setTab("follow", id)} />
          </div>
        </section>
      )}
      {r && <TeamNotes q={planQuery(checked, r)} />}
      </>}
    </>
  );
}
