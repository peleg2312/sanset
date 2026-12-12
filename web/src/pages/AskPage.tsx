import { smooth } from "../base";
import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import { LoadingRows } from "../components/Status";
import { Sev } from "../components/Sev";
import { has } from "../components/present";
import { Purpose } from "../components/Purpose";
import { causeName } from "../components/Causes";
import { AskTableView, QueryChart } from "../components/AskResult";
import { GuardNote, Marked } from "../components/Guard";
import { waitText } from "../wait";
import { api, arrayLabel, fmtTime, latState, ms, num, postJSON, ratio, slowCount, type AIBrain, type AIGuard, type AIStatus, type AskAnswer, type ChatTurn, type Estate, type Insights, type Sources, type Summary } from "../api";

type Entry = { q: string; a?: AskAnswer; err?: string };

const toolName: Record<string, string> = {
  search: "search", estate_summary: "estate counts", slow_now: "what is slow now", insights: "off normal and filling up", vm: "VM path",
  diagnose_vm: "VM diagnosis", vm_latency: "VM latency history", list_vms: "VM list", host: "host", lun: "LUN", list_luns: "LUN list",
  impact: "maintenance impact", fabric_health: "fabric health", capacity: "pool capacity", capacity_by_owner: "capacity by owner",
  reclaim: "reclaim", check_change: "change plan check", openshift_volumes: "OpenShift volumes", sources: "sources",
  brain_skill: "team skill", brain_search: "team notes", brain_read: "team note", brain_tools: "brain server tools", brain_call: "brain server",
  query_metrics: "metrics query", list_pvs: "OpenShift volume list", list_reclaim: "reclaim list",
};

/** Lines starting with "- " or "* " become a list; the rest stay paragraphs. Words the guard did not find in the data are marked. */
function Answer({ text, guard }: { text: string; guard?: AIGuard }) {
  const blocks: React.ReactNode[] = [];
  let list: string[] = [];
  const flush = () => {
    if (list.length) blocks.push(<ul key={blocks.length}>{list.map((l, i) => <li key={i}><Marked text={l} guard={guard} /></li>)}</ul>);
    list = [];
  };
  for (const raw of text.split("\n")) {
    const line = raw.trim().replace(/\*\*/g, "");
    if (/^[-*•] /.test(line)) list.push(line.slice(2));
    else {
      flush();
      if (line) blocks.push(<p key={blocks.length}><Marked text={line.replace(/^#+ /, "")} guard={guard} /></p>);
    }
  }
  flush();
  return <>{blocks}</>;
}

// Questions asked on this browser, newest first, so the next shift can ask them again in one click.
const RECENT = "sanset.ask.recent";
function loadRecent(): string[] {
  try {
    const v = JSON.parse(localStorage.getItem(RECENT) ?? "[]");
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string").slice(0, 4) : [];
  } catch {
    return [];
  }
}
function saveRecent(q: string) {
  try {
    localStorage.setItem(RECENT, JSON.stringify([q, ...loadRecent().filter((x) => x !== q)].slice(0, 4)));
  } catch {
    /* storage off: no recents */
  }
}

const NOW_ASKS = ["What is slow right now?", "What is off normal right now?", "Which pools fill up in the next 90 days?"];

type NowRow = { key: string; s: "crit" | "warn" | "ok"; text: React.ReactNode; right?: string; ask?: string; to?: string };

/** The empty page answers the usual first questions before anyone types: live, one line each, one click to ask more. */
function RightNow({ onAsk }: { onAsk: (q: string) => void }) {
  // Same query keys as Home and the header, so these come from cache when the user arrives from there.
  const est = useQuery({ queryKey: ["estate"], queryFn: ({ signal }) => api<Estate>("/api/estate", signal), retry: false });
  const ins = useQuery({ queryKey: ["insights"], queryFn: ({ signal }) => api<Insights>("/api/insights", signal), retry: false });
  const sum = useQuery({ queryKey: ["summary"], queryFn: ({ signal }) => api<Summary>("/api/summary", signal) });
  const src = useQuery({ queryKey: ["sources"], queryFn: ({ signal }) => api<Sources>("/api/sources", signal), retry: false });
  const rows: NowRow[] = [];
  const e = est.data;
  // No VMware or no Aria: no VM latency at all, so no "No VM is slow" row.
  const pr = sum.data?.Present;
  if (e && has(pr, ["VMware"]) && has(pr, ["Aria"])) {
    const top = [...(e.Causes ?? [])].filter((c) => c.Kind !== "host").sort((a, b) => b.Count - a.Count)[0];
    // One Aria down: only its vCenters are not known or "as of".
    const part = e.StaleVCs?.length ? ` (${e.StaleVCs.length} vCenter${e.StaleVCs.length > 1 ? "s" : ""} ${e.VMsUnknown ? "not known" : `as of ${e.VMsAsOf ? fmtTime(e.VMsAsOf) : "their last answer"}`}, Aria down)` : "";
    rows.push(e.VMsUnknown && !part
      ? { key: "slow", s: "warn", to: "/sources", text: <><b>Slow VMs not known</b><span className="note"> Aria is down</span></>, right: "?" }
      : part
      ? { key: "slow", s: e.SlowTotal ? "crit" : "warn", ask: "What is slow right now?", right: `${slowCount(e)} VMs`,
          text: <><b>VMs slow</b><span className="note">{part}</span></> }
      : e.SlowTotal
      ? { key: "slow", s: "crit", ask: "What is slow right now?", right: `${slowCount(e)} VMs`,
          text: <><b>VMs slow{e.VMsAsOf ? ` as of ${fmtTime(e.VMsAsOf)}` : ""}</b>{top && <span className="note"> most on {causeName(top).join(", ")}</span>}</> }
      : { key: "slow", s: e.VMsAsOf ? "warn" : "ok", text: <b>{e.VMsAsOf ? `No VM was slow at ${fmtTime(e.VMsAsOf)}, Aria down` : "No VM is slow"}</b>, right: "0 VMs" });
  }
  const worst = ins.data?.OffNormal?.[0];
  if (worst) {
    // Same rule as Home: red only past the slow line, not on ratio alone.
    rows.push({ key: "off", s: latState(worst.NowMs, worst.NormalMs, e?.SlowMs, e?.SlowRatio) === "crit" ? "crit" : "warn", ask: "What is off normal right now?", right: `${ms(worst.NowMs)}, ${worst.NoNormal ? "normal not known yet" : ratio(worst.Ratio)}`,
      text: <><b>{num(ins.data!.OffNormalTotal)} slower than normal</b><span className="note"> worst {worst.ID}</span></> });
  }
  const pool = [...(ins.data?.FillingUp ?? [])].filter((p) => p.DaysLeft != null).sort((a, b) => a.DaysLeft! - b.DaysLeft!)[0];
  if (pool) {
    rows.push({ key: "pool", s: pool.DaysLeft! < 90 ? "crit" : "ok", ask: "Which pools fill up in the next 90 days?", right: `${Math.round(pool.DaysLeft!)} days`,
      text: <><b>Next pool to fill</b><span className="note"> {pool.Name}, {arrayLabel(pool.Array)}</span></> });
  }
  const one = sum.data?.Summary.Issues?.single_fabric;
  if (one) rows.push({ key: "fab", s: "warn", to: "/vms?problems=1", right: `${num(one)} VMs`, text: <b>Storage on one fabric only</b> });
  const bad = (src.data?.Sources ?? []).filter((x) => x.Status === "failing" || x.Status === "late");
  if (bad.length) {
    rows.push({ key: "src", s: bad.some((x) => x.Status === "failing") ? "crit" : "warn", to: "/sources", right: bad.length > 1 ? `${bad.length} sources` : bad[0].Status,
      text: <><b>{bad.length > 1 ? "Sources behind" : `Source ${bad[0].Name}`}</b><span className="note"> answers may be stale</span></> });
  }
  if (!rows.length) return est.isPending || ins.isPending ? <section className="ask-now"><h2>Right now</h2><LoadingRows what="right now" /></section> : null;
  return (
    <section className="ask-now" aria-labelledby="ask-now-h">
      <h2 id="ask-now-h">Right now</h2>
      <ul>
        {rows.map((r) => {
          // Same marks as Home: triangle critical, diamond warning; a calm row gets a quiet dot in the same box.
          const body = <>{r.s === "ok" ? <i className="ask-dot" aria-hidden="true" /> : <Sev s={r.s} compact />}<span className="ask-now-t">{r.text}</span><span className="ask-now-r">{r.right}</span></>;
          return (
            <li key={r.key}>
              {r.to ? <Link to={r.to}>{body}</Link>
                : r.ask ? <button type="button" onClick={() => onAsk(r.ask!)} title={`Ask: ${r.ask}`}>{body}<span className="ask-go" aria-hidden="true">›</span></button>
                : <div>{body}</div>}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/** The team brain Ask SANset draws on, one line; opens Settings > Brain. */
function BrainChip({ b }: { b: AIBrain }) {
  const servers = b.Servers ?? [];
  const parts = [`Brain: ${b.Project || b.Name}`, `${num(b.Skills)} skill${b.Skills === 1 ? "" : "s"}`, `${num(b.Notes)} note${b.Notes === 1 ? "" : "s"}`];
  if (servers.length) parts.push(`server${servers.length === 1 ? "" : "s"} ${servers.join(", ")}`);
  return <Link to="/settings?tab=brain" className="ask-brain" title={`The team's own skills and notes that Ask uses${b.Commit ? ` (commit ${b.Commit.slice(0, 8)})` : ""}. Opens Settings.`}>{parts.join(" · ")}</Link>;
}

/** The pages behind an answer, from the tools it called: "Open VM web-017", "Open impact". One click to the object. */
function stepLinks(steps: AskAnswer["Steps"]): { to: string; label: string }[] {
  const out: { to: string; label: string }[] = [];
  const e = encodeURIComponent;
  for (const st of steps) {
    if (st.Error) continue;
    const a = (st.Args ?? {}) as Record<string, unknown>;
    const str = (k: string) => (typeof a[k] === "string" ? (a[k] as string) : "");
    const name = str("name"), vc = str("vcenter");
    let l: { to: string; label: string } | undefined;
    switch (st.Tool) {
      case "vm": case "diagnose_vm": case "vm_latency":
        if (name) l = { to: vc ? `/vms/${e(vc)}/${e(name)}` : `/vms?q=${e(name)}`, label: `VM ${name}` };
        break;
      case "host":
        if (name) l = { to: vc ? `/hosts/${e(vc)}/${e(name)}` : `/vms?view=hosts&q=${e(name)}`, label: `Host ${name}` };
        break;
      case "lun":
        if (str("naa")) l = { to: `/luns/${e(str("naa"))}`, label: "LUN" };
        break;
      case "incident":
        if (str("id")) l = { to: `/incidents/${e(str("id"))}`, label: str("id") };
        break;
      case "impact":
        if (str("kind") && str("value")) l = { to: `/impact?kind=${e(str("kind"))}&value=${e(str("value"))}`, label: "Maintenance impact" };
        break;
      case "list_incidents": l = { to: "/incidents", label: "Incidents" }; break;
      case "reclaim": case "list_reclaim": l = { to: "/reclaim", label: "Reclaim" }; break;
      case "capacity": case "capacity_by_owner": l = { to: "/capacity", label: "Capacity" }; break;
      case "fabric_health": l = { to: "/fabric", label: "Fabrics" }; break;
      case "sources": l = { to: "/sources", label: "Sources" }; break;
    }
    if (l && !out.some((x) => x.to === l!.to)) out.push(l);
  }
  return out.slice(0, 4);
}

const STOPPED = "\u0000stopped";
const stopped = (err: Error) => err.name === "AbortError";

/** "Looking it up… 12 s" and a Stop button: a model answer can take minutes. The seconds show from 3 s on. */
function Waiting({ onStop }: { onStop: () => void }) {
  const [t0] = useState(() => Date.now());
  const [now, setNow] = useState(t0);
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  const s = Math.floor((now - t0) / 1000);
  return (
    <p className="note ask-wait" role="status">
      Looking it up<span className="ask-dots" aria-hidden="true"><i /><i /><i /></span>{s >= 3 && <span className="ask-secs"> {waitText(s)}</span>}
      <button type="button" className="btn xs" onClick={onStop}>Stop</button>
    </p>
  );
}

/** Ask SANset: questions in plain words, answered from SANset's own read-only data. */
export function AskPage() {
  const st = useQuery({ queryKey: ["ai"], queryFn: ({ signal }) => api<AIStatus>("/api/ai", signal), staleTime: Infinity });
  const [log, setLog] = useState<Entry[]>([]);
  const [q, setQ] = useState("");
  const end = useRef<HTMLDivElement>(null);
  // A model can take up to 3 minutes: the wait shows the seconds and can be stopped.
  const stop = useRef<AbortController | null>(null);
  const ask = useMutation({
    mutationFn: (question: string) => {
      const history: ChatTurn[] = log.filter((e) => e.a).flatMap((e) => [{ Role: "user", Text: e.q }, { Role: "assistant", Text: e.a!.Answer }] as ChatTurn[]);
      stop.current = new AbortController();
      return postJSON<AskAnswer>("/api/ai/ask", { Question: question, History: history.slice(-8) }, stop.current.signal);
    },
    onSuccess: (a, question) => setLog((l) => l.map((e) => (e.q === question && !e.a && !e.err ? { ...e, a } : e))),
    onError: (err, question) => setLog((l) => l.map((e) => (e.q === question && !e.a && !e.err ? { ...e, err: stopped(err) ? STOPPED : err.message } : e))),
  });
  // /ask?q=... (links from other pages) asks that question once on arrival, then clears it from the URL.
  const [sp, setSp] = useSearchParams();
  const asked = useRef(false);
  useEffect(() => {
    const pre = sp.get("q")?.trim();
    if (!pre || asked.current) return;
    asked.current = true;
    setSp({}, { replace: true });
    send(pre);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sp]);
  useEffect(() => {
    end.current?.scrollIntoView({ block: "end", behavior: smooth() });
  }, [log]);
  const send = (text: string) => {
    const t = text.trim();
    if (!t || ask.isPending) return;
    setLog((l) => [...l, { q: t }]);
    saveRecent(t);
    setQ("");
    ask.mutate(t);
  };
  const model = st.data?.Model || undefined;
  // Recent questions first, then the server's examples; one row of chips, no repeats.
  const [recent] = useState(loadRecent);
  // The "Right now" rows already ask these, so they are not offered twice as chips.
  const chips = [...new Set([...recent, ...(st.data?.Examples ?? [])])].filter((c) => !NOW_ASKS.includes(c)).slice(0, 6);
  const empty = log.length === 0;
  const form = (
    <form className="ask-form" onSubmit={(ev) => { ev.preventDefault(); send(q); }}>
      <label htmlFor="ask-input" className="sr-only">Your question</label>
      <input id="ask-input" value={q} onChange={(ev) => setQ(ev.target.value)} placeholder="Ask about a VM, host, LUN, pool or fabric" maxLength={2000} autoComplete="off" autoFocus={empty} />
      <button type="submit" className="btn primary" disabled={ask.isPending}>Ask</button>
    </form>
  );
  return (
    <div className={`ask-wrap${empty ? " fresh" : ""}`}>
      <div className="pagehead">
        <div>
          <h1>Ask SANset<small title={model ? `Answers by ${model}` : "No AI model set up: SANset answers common questions itself"}>{model ?? "built-in answers"}</small></h1>
          {empty && <Purpose />}
          {st.data?.Brain && <BrainChip b={st.data.Brain} />}
        </div>
        {!empty && <button type="button" className="btn sm" onClick={() => { setLog([]); setQ(""); }} disabled={ask.isPending}>New question</button>}
      </div>
      {empty ? (
        <>
          {form}
          <div className="ask-sugg">
            {chips.map((e) => (
              <button key={e} type="button" className={`ask-chip${recent.includes(e) ? " recent" : ""}`} title={recent.includes(e) ? "Asked before" : undefined} onClick={() => send(e)}>{e}</button>
            ))}
          </div>
          <RightNow onAsk={send} />
        </>
      ) : (
        <section className="pn ask">
          <div className="pb">
            <ol className="ask-log" aria-live="polite">
              {log.map((e, i) => (
                <li key={i}>
                  <div className="ask-q">{e.q}</div>
                  <div className={e.a?.Table || e.a?.Chart ? "ask-a ask-wide" : "ask-a"}>
                    {e.err === STOPPED ? <p className="note">Stopped.</p> : e.err ? <div className="err">Could not answer: {e.err}</div> : !e.a ? <Waiting onStop={() => stop.current?.abort()} /> : (
                      <>
                        <Answer text={e.a.Answer} guard={e.a.Guard} />
                        <GuardNote guard={e.a.Guard} />
                        {e.a.Investigation && <p><Link to={`/investigations/${e.a.Investigation}`}>Open investigation {e.a.Investigation}</Link></p>}
                        {e.a.Table && <AskTableView t={e.a.Table} />}
                        {e.a.Chart && <QueryChart c={e.a.Chart} />}
                        {e.a.Note && <p className="note">{e.a.Note}</p>}
                        {stepLinks(e.a.Steps).length > 0 && (
                          <p className="ask-open">Open: {stepLinks(e.a.Steps).map((l, j) => <span key={l.to}>{j ? " · " : ""}<Link to={l.to}>{l.label}</Link></span>)}</p>
                        )}
                        {e.a.Steps.length > 0 && (
                          <details className="ask-steps">
                            <summary>{e.a.Recipe && <>Followed the {e.a.Recipe.replaceAll("_", " ")} plan · </>}Looked at {[...new Set(e.a.Steps.map((s) => toolName[s.Tool] ?? s.Tool))].join(", ")}</summary>
                            <ul>{e.a.Steps.map((s, j) => <li key={j}><code>{s.Tool}</code> {s.Args ? JSON.stringify(s.Args) : ""} <span className="note">{s.Ms} ms{s.Error ? ", no answer" : ""}</span></li>)}</ul>
                          </details>
                        )}
                      </>
                    )}
                  </div>
                </li>
              ))}
            </ol>
            <div ref={end} />
            {form}
          </div>
        </section>
      )}
    </div>
  );
}
