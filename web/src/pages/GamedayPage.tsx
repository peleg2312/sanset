import "./storage.css";
import "./gameday.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, postJSON, qs, enc, copyText, fmtDateTime, fmtTime, errorText, type GameHome, type GamePlan, type GameView, type GameCheck, type GameStep, type GameChoice, type GameScenario, type GameClue, type GamePoint, type Hit, type IncidentsResp } from "../api";
import { useUrlState } from "../components/urlState";
import { Select } from "../components/Select";
import { Purpose } from "../components/Purpose";
import { ErrLine, Failed, Loading } from "../components/Status";
import { clientId, practice, practiceHeaders, setPractice, type Practice } from "../practice";
import { withSite } from "../site";
import { busyAnswer, caseNo, clock, filterGroups, groupCauses, groupFixes, storyPreview, waitsForInventory, type Busy, type Group } from "../gdtext";
import { LabMode } from "./GamedayLab";
import { EmptyIcon } from "../components/PagedTable";

// Game days (docs/gamedays.md): practise storage problems, simulated (only this tab sees it) or for real on test
// gear (the page fills in the commands, a person runs them; SANset runs nothing).

const levelText: Record<string, string> = { easy: "Easy", medium: "Medium", hard: "Hard" };
const platText: Record<string, string> = { netapp: "NetApp", fc: "MDS fabric", pmax: "PowerMax", pflex: "PowerFlex", ucs: "UCS FI" };
const statusText: Record<string, string> = { running: "Playing", solved: "Solved", "gave-up": "Gave up", stopped: "Stopped" };
/** "Solved" only when every part was right; a partly right answer says so. */
type RunLike = { status: string; score?: { cause_ok: boolean; cause_near?: boolean; where_ok: boolean; fix_ok: boolean; root_ok?: boolean } | null; roots?: unknown[] | null };
function statusKind(r: RunLike): string {
  const g = r.score;
  if (r.status !== "solved" || !g) return r.status;
  const full = g.cause_ok && g.where_ok && g.fix_ok && (!(r.roots ?? []).length || g.root_ok);
  return full ? "solved" : g.cause_ok || g.cause_near ? "partly" : "missed";
}
function statusOf(r: RunLike): string {
  const k = statusKind(r);
  return k === "partly" ? "Partly solved" : k === "missed" ? "Answered, cause missed" : statusText[k] ?? k;
}

export function GamedayPage() {
  const [{ run, tab }, set] = useUrlState({ run: "", tab: "" });
  const home = useQuery({ queryKey: ["gameday"], queryFn: ({ signal }) => api<GameHome>("/api/gameday", signal), refetchInterval: 30_000 });
  if (home.isPending) return <Loading what="game days" />;
  if (home.isError) return <Failed error={home.error} onRetry={() => void home.refetch()} />;
  const h = { ...home.data, runs: home.data.runs.filter(ownRun) };
  const active = h.runs.filter((r) => !r.run.end);
  const t = run ? "play" : tab || (active.length ? "mine" : "new");
  const mine = h.runs.filter((v) => v.run.player === h.user);
  const done = mine.filter((v) => v.run.score);
  const solved = done.filter((v) => v.run.score!.cause_ok).length;
  const best = Math.max(0, ...done.map((v) => v.run.score!.points));
  const tabs: [string, string][] = [["new", "New game"], ["mine", `My games${active.length ? ` · ${active.length} playing` : ""}`], ["replay", "Replay an incident"]];
  if (run) tabs.push(["play", "The game"]);
  return (
    <div className="gd">
      <header className="gd-hero">
        <div className="gd-hero-l">
          <h1>Game days</h1>
          <p className="gd-tag">A made-up ticket. The real SANset pages. Find the root.</p>
          <Purpose />
        </div>
        <dl className="gd-stats" aria-label="Your games">
          <div><dt>Played</dt><dd>{mine.length}</dd></div>
          <div><dt>Cause found</dt><dd>{solved}</dd></div>
          <div><dt>Best score</dt><dd>{best || "–"}</dd></div>
        </dl>
        <nav className="gd-seg" role="tablist" aria-label="Game days">
          {tabs.map(([k, l]) => (
            <button key={k} type="button" role="tab" aria-selected={t === k} onClick={() => k !== "play" && set({ tab: k, run: "" })}>{l}</button>
          ))}
        </nav>
      </header>
      {h.practice.length > 0 && (
        <p className="gd-note" role="status"><b>Practice in progress (real lab):</b> {h.practice.map((n) => `${n.objects.join(", ")} by ${n.player} since ${fmtTime(new Date(n.start))}`).join("; ")}.</p>
      )}
      {t === "new" && <NewGame home={h} onStarted={(id) => set({ run: id, tab: "" })} />}
      {t === "mine" && <MyGames home={h} open={(id) => set({ run: id })} />}
      {t === "replay" && <Replay />}
      {t === "play" && <Play id={run} home={h} />}
    </div>
  );
}

/** A run this tab may list: the API sends only the caller's own runs; one that names another tab's client id is not ours. */
function ownRun(v: GameView): boolean {
  const c = (v.run as { client?: string }).client;
  return !c || c === clientId() || v.is_master;
}

/** What this tab remembers of the game it plays (the practice bar shows the case number and the clock). */
function practiceOf(v: GameView): Practice {
  return { id: v.run.id, title: v.title, vm: v.run.vm, vc: v.run.vc, no: caseNo(v.title), start: v.run.start, par: v.par, blind: v.run.blind };
}

/** POST a new game. A 409 keeps its whole answer: the game in the way, when the API names it. */
class BusyError extends Error {
  busy: Busy;
  constructor(b: Busy) {
    super(b.text);
    this.busy = b;
  }
}
async function startRun(body: unknown): Promise<GameView> {
  const path = "/api/gameday/runs";
  const r = await fetch(withSite(path), { method: "POST", headers: { Accept: "application/json", "Content-Type": "application/json", ...practiceHeaders(path) }, body: JSON.stringify(body) });
  if (r.status === 409) throw new BusyError(busyAnswer(await r.json().catch(() => ({})), (d) => fmtTime(d)));
  if (r.ok) return r.json() as Promise<GameView>;
  return postJSON<GameView>(path, body); // other errors: the API client's own words (one retry, as before)
}

/** Detective mode for the player: what SANset hides, what stays real, what is made up. */
function DetectiveHelp({ open }: { open?: boolean }) {
  return (
    <details className="gd-detective" open={open}>
      <summary>What Detective mode hides, and what is real</summary>
      <ul>
        <li><b>Hidden:</b> SANset's own verdict. No "the cause is…" on the VM page, no suspect step, no ranked candidates, no notes that explain a number (like "slow drain" or "reads miss the cache"), no health text that names the cause.</li>
        <li><b>Shown, as always:</b> every number, chart, table, path, log line and setting on every page. You read them and decide.</li>
        <li><b>Made up (simulated games):</b> the problem's numbers on the test objects and on what shares them (the same host, LUN, volume, pool or port). Everything else is the real estate, as it is now.</li>
        <li><b>Only in this tab:</b> other tabs and other people see the normal SANset. Nothing is changed anywhere.</li>
      </ul>
    </details>
  );
}

/** A list of choices in named groups, with a filter box: the cause list (by layer and platform) and the root's choices. */
function PickList({ name, label, groups, value, onChange, filter }: { name: string; label: string; groups: Group<GameChoice>[]; value: string; onChange: (v: string) => void; filter?: boolean }) {
  const [text, setText] = useState("");
  const shown = filterGroups(groups, text);
  const cur = groups.flatMap((g) => g.items).find((c) => c.value === value);
  return (
    <div className="gd-pick" role="radiogroup" aria-label={label}>
      {filter && <input className="gd-pick-f" type="search" value={text} onChange={(e) => setText(e.target.value)} placeholder="Type to filter" aria-label={`Filter: ${label}`} />}
      <div className="gd-pick-l">
        {shown.map((g) => (
          <div key={g.group} className="gd-pick-g">
            {groups.length > 1 && <div className="gd-pick-h">{g.group}</div>}
            {g.items.map((c) => (
              <label key={c.value} className={value === c.value ? "on" : ""}>
                <input type="radio" name={name} value={c.value} checked={value === c.value} onChange={() => onChange(c.value)} /><span>{c.label}</span>
              </label>
            ))}
          </div>
        ))}
        {!shown.length && <p className="muted gd-small">Nothing matches “{text}”.</p>}
      </div>
      <p className="gd-pick-cur">{cur ? <>Picked: <b>{cur.label}</b></> : <span className="muted">Nothing picked yet</span>}</p>
    </div>
  );
}

/** Difficulty as three dots: one for easy, two for medium, three for hard. */
function Level({ l }: { l: string }) {
  const n = l === "hard" ? 3 : l === "medium" ? 2 : 1;
  return <span className={`gd-lv ${l}`} title={levelText[l] ?? l}>{[0, 1, 2].map((i) => <i key={i} className={i < n ? "on" : ""} />)}<span>{levelText[l] ?? l}</span></span>;
}

function Num({ n }: { n: number }) {
  return <span className="gd-num" aria-hidden="true">{n}</span>;
}

const icoSim = <svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><path d="M3 12s3.5-6 9-6 9 6 9 6-3.5 6-9 6-9-6-9-6Z" fill="none" stroke="currentColor" strokeWidth="1.7" /><circle cx="12" cy="12" r="2.6" fill="currentColor" /></svg>;
const icoLab = <svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><path d="M9 3h6M10 3v6l-5 9a2 2 0 0 0 1.8 3h10.4a2 2 0 0 0 1.8-3l-5-9V3" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinejoin="round" /><path d="M7.5 15h9" stroke="currentColor" strokeWidth="1.7" /></svg>;

// ---------- New game ----------

function NewGame({ home, onStarted }: { home: GameHome; onStarted: (id: string) => void }) {
  const qc = useQueryClient();
  const nav = useNavigate();
  const [mode, setMode] = useState<"sim" | "lab">("sim");
  const [scenario, setScenario] = useState("random");
  const [lv, setLv] = useState(""); // a level filter on the cards, and the level of "Surprise me"
  const [tech, setTech] = useState(""); // a technology filter on the cards
  const [player, setPlayer] = useState("");
  const [forOther, setForOther] = useState(false);
  const [blind, setBlind] = useState(true);
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [blocked, setBlocked] = useState<Busy | null>(null);
  const [waiting, setWaiting] = useState(false);
  // Where SANset looks for the VM: any site and vCenter by default, or one the player names.
  const [site, setSite] = useState("");
  const [vc, setVc] = useState("");
  const [own, setOwn] = useState(false); // "Choose the VM myself": off = SANset picks it
  const [ownVm, setOwnVm] = useState("");
  const vcs = home.vcenters ?? [];
  const sites = [...new Set(vcs.map((v) => v.site).filter(Boolean))].sort();
  const vcOpts = vcs.filter((v) => !site || v.site === site);
  useEffect(() => {
    if (vc && !vcOpts.some((v) => v.name === vc)) setVc(""); // a vCenter of another site
  }, [site, vc, vcOpts]);
  const sc = scenario === "random" ? undefined : home.scenarios.find((s) => s.id === scenario);
  const fitsMode = (s: GameScenario) => (mode === "sim" ? s.has_sim : !!s.lab);
  useEffect(() => {
    if (mode === "lab" && scenario === "random") setScenario(""); // the lab: the master picks one that fits the gear
  }, [mode, scenario, home.scenarios]);
  const varQs = Object.fromEntries(Object.entries(typed).map(([k, v]) => ["var." + k, v]));
  const plan = useQuery({
    // No vm: SANset picks the best matching VM for the case (and keeps it for this tab a while).
    queryKey: ["gameday-plan", scenario, mode, typed, own ? ownVm : "", own ? "" : site, own ? "" : vc],
    queryFn: ({ signal }) => api<GamePlan>(`/api/gameday/plan${qs({ scenario, mode, ...varQs, ...(own ? { vm: ownVm } : { site, vc }), ...(mode === "lab" ? { master: "1" } : {}) })}`, signal),
    enabled: !!sc && (!own || !!ownVm),
    staleTime: 10 * 60_000,
    retry: 2, // a case few VMs fit can miss in one random draw: draw again
  });
  const p = plan.data;
  const vm = sc ? (own ? ownVm : p?.vm ?? "") : "";
  const start = async () => {
    setBusy(true);
    setErr("");
    try {
      const v = await startRun({ scenario, level: lv, mode, vm, site: own ? "" : site, vc: own ? "" : vc, naa: "", fabric: "", vars: typed, player: forOther ? player.trim() : "", blind });
      setBlocked(null);
      setWaiting(false);
      void qc.invalidateQueries({ queryKey: ["gameday"] });
      if (v.run.mode === "sim" && !v.is_master) {
        setPractice(practiceOf(v));
        void qc.resetQueries(); // every page re-reads through the practice view
        nav(`/gameday?run=${enc(v.run.id)}`);
      }
      onStarted(v.run.id);
    } catch (e) {
      if (e instanceof BusyError) setBlocked(e.busy);
      else setErr(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  // "Start mine when it ends": try again every 20 s while the other game runs (the API answers 409 until then).
  const startRef = useRef(start);
  useEffect(() => { startRef.current = start; });
  const isBlocked = !!blocked;
  useEffect(() => {
    if (!waiting || !isBlocked) return;
    const t = setInterval(() => void startRef.current(), 20_000);
    return () => clearInterval(t);
  }, [waiting, isBlocked]);
  const canStart = scenario === "random" ? mode === "sim" : !!vm && !!p?.fits && (mode === "sim" || !(p.missing ?? []).length);
  const fitting = home.scenarios.filter(fitsMode);
  const techList = [...new Set(fitting.flatMap((s) => s.techs ?? []))];
  const cards = fitting.filter((s) => (!lv || s.level === lv) && (!tech || (s.techs ?? []).includes(tech)));
  const wherePick = vcs.length > 0 && <WherePick sites={sites} site={site} setSite={setSite} vcs={vcOpts} vc={vc} setVc={setVc} />;
  return (
    <div className="gd-setup">
      <div className="gd-main">
        <section className="pn gd-pad">
          <h2><Num n={1} />How do you want to play?</h2>
          <div className="gd-modes">
            <button type="button" className="gd-mode" aria-pressed={mode === "sim"} onClick={() => setMode("sim")}>
              <span className="gd-ico">{icoSim}</span>
              <b>Simulated</b><span>SANset lays a made-up problem over its real numbers. Only your browser tab sees it. Nothing is touched.</span>
            </button>
            <button type="button" className="gd-mode" aria-pressed={mode === "lab"} onClick={() => setMode("lab")}>
              <span className="gd-ico">{icoLab}</span>
              <b>Real lab</b><span>Make the problem for real on test gear with the commands SANset fills in. SANset runs nothing.</span>
            </button>
          </div>
        </section>
        <section className="pn gd-pad">
          <div className="gd-h2row">
            <h2><Num n={2} />Pick a case <small className="muted">{cards.length}</small></h2>
            <div className="gd-filt" role="group" aria-label="Level">
              {[["", "All levels"], ["easy", "Easy"], ["medium", "Medium"], ["hard", "Hard"]].map(([k, l]) => (
                <button key={k} type="button" aria-pressed={lv === k} onClick={() => setLv(k)}>{l}</button>
              ))}
            </div>
          </div>
          {techList.length > 1 && (
            <div className="gd-techf" role="group" aria-label="Technology">
              {["", ...techList].map((k) => (
                <button key={k || "all"} type="button" aria-pressed={tech === k} onClick={() => setTech(k)}>{k || "Every technology"}</button>
              ))}
            </div>
          )}
          <div className="gd-cards">
            {mode === "sim" && !tech && (
              <button type="button" className="gd-card gd-surprise" aria-pressed={scenario === "random"} onClick={() => setScenario("random")}>
                <span className="gd-chead"><span className="gd-cno">?</span></span>
                <b>Surprise me</b>
                <span className="gd-teaser">A random case on a VM SANset picks{lv ? `, ${levelText[lv].toLowerCase()}` : ""}.</span>
              </button>
            )}
            {cards.map((s) => (
              <button key={s.id} type="button" className="gd-card" aria-pressed={scenario === s.id} onClick={() => setScenario(s.id)}>
                <span className="gd-chead"><span className="gd-cno">{s.title.replace(/^Case\s*/, "")}</span><Level l={s.level} /></span>
                <span className="gd-teaser">{storyPreview(s.story)}</span>
                <span className="gd-cfoot">
                  <span className="gd-tags" title="Technologies this case works through">{(s.techs ?? []).map((x) => <i key={x}>{x}</i>)}</span>
                  {!(blind && mode === "sim") && s.platforms.map((x) => <span key={x} className="chip">{platText[x] ?? x}</span>)}
                  <span className="muted">~{s.minutes} min</span>
                </span>
              </button>
            ))}
            {!cards.length && <p className="muted">No case fits these filters.</p>}
          </div>
          {mode === "sim" && home.scenarios.some((s) => !s.has_sim) && <p className="muted gd-sub">{home.scenarios.filter((s) => !s.has_sim).length} more cases exist only in the lab: they change zoning or paths, which a simulation cannot fake.</p>}
        </section>
        {mode === "lab" && vm && sc && p && <PlanView p={p} mode={mode} typed={typed} setTyped={setTyped} />}
      </div>
      <aside className="gd-side">
        <div className="pn gd-sum">
          <h2>Your game</h2>
          <div className="gd-chosen">
            {sc ? <>
              <div className="gd-chosen-h"><span className="gd-cno">{sc.title.replace(/^Case\s*/, "")}</span><Level l={sc.level} /><span className="muted">~{sc.minutes} min · {mode === "sim" ? "Simulated" : "Real lab"}</span></div>
              <p className="gd-chosen-story">{storyPreview(sc.story)}</p>
              {(sc.techs ?? []).length > 0 && <span className="gd-tags">{sc.techs!.map((x) => <i key={x}>{x}</i>)}</span>}
              {sc.teaches && <Teaches text={sc.teaches} />}
            </> : scenario === "random" ? <>
              <div className="gd-chosen-h"><span className="gd-cno">?</span><b>Surprise me</b><span className="muted">{lv ? levelText[lv] : "any level"} · Simulated</span></div>
              <p className="gd-chosen-story muted">SANset picks the case and the VM.</p>
            </> : <p className="muted">Pick a case on the left.</p>}
          </div>
          {(sc || (scenario === "random" && mode === "sim")) && (
            <div className="gd-vmbox">
              <h3>The test VM</h3>
              {!own && wherePick}
              {sc && <label className="gd-check"><input type="checkbox" checked={own} onChange={(e) => setOwn(e.target.checked)} /> Choose the VM myself</label>}
              {own && <VmPicker value={ownVm} onChange={setOwnVm} />}
              {!sc ? null : own && !ownVm ? null : plan.isPending ? <Loading what={own ? "the case on this VM" : "the best matching VM"} /> : plan.isError ? <ErrLine onRetry={() => void plan.refetch()}>{errorText(plan.error)}</ErrLine> : vm && <p className={own && !p?.fits ? "gd-warn" : "gd-ready"}>{own ? (p?.fits ? "Fits: " : `Does not fit: ${p?.why ?? ""} `) : "Picked: "}<b>{vm.split("/").pop()}</b> <span className="muted">in {vm.split("/")[0]}</span></p>}
              {sc && !own && <p className="muted gd-small">Its disk is on the case's platform, its path has what the case needs and nothing on it is off already{mode === "lab" ? "; it looks like test gear (test, lab, dev… or a lab vCenter)" : ""}.</p>}
            </div>
          )}
          <label className="gd-sw"><input type="checkbox" checked={blind} onChange={(e) => setBlind(e.target.checked)} /><span className="gd-knob" aria-hidden="true" />
            <span><b>Detective</b> <em>+20</em><small>SANset hides its own verdict: you read the evidence.</small></span></label>
          {blind && <DetectiveHelp />}
          <label className="gd-sw"><input type="checkbox" checked={forOther} onChange={(e) => setForOther(e.target.checked)} /><span className="gd-knob" aria-hidden="true" />
            <span><b>Game master</b><small>Set it up for a colleague. Off: you play, as {home.user}.</small></span></label>
          {forOther && <>
            <label className="gd-field">Colleague's sign-in name<input value={player} onChange={(e) => setPlayer(e.target.value)} placeholder="their AD user name" /></label>
            <p className="muted gd-small">They find it under My games. You see the answer{mode === "lab" ? " and the commands" : ""}.</p>
          </>}
          {mode === "lab" && !forOther && <p className="muted gd-small">Playing a lab game alone you see the commands too. For a blind game, let a colleague be game master.</p>}
          {mode === "sim" && vm && sc && p && !p.fits && !own && <p className="gd-warn">{p.why}</p>}
          {err && <ErrLine>{err}</ErrLine>}
          {blocked && (
            <div className="gd-busy" role="status">
              <p>{blocked.text}</p>
              <div className="gd-row">
                {blocked.run && <Link className="btn xs" to={`/gameday?run=${enc(blocked.run)}`}>Open that game</Link>}
                <label className="gd-check"><input type="checkbox" checked={waiting} onChange={(e) => setWaiting(e.target.checked)} /> Start mine when it ends</label>
              </div>
              {waiting && <p className="muted gd-small">SANset tries again every 20 seconds while this page is open.</p>}
            </div>
          )}
          <button type="button" className="btn primary gd-start" disabled={!canStart || busy} onClick={() => void start()}>{busy ? "Starting…" : mode === "sim" ? "Start the game" : "Start: mark the practice window"}</button>
          {mode === "lab" && <p className="muted gd-small">Start before the Do steps: SANset times its detection from here.{waitsForInventory(sc?.lab?.wait) && " This case shows only after SANset's next inventory read: start the clock after that sync, not when you make the change."}</p>}
        </div>
      </aside>
    </div>
  );
}

// Optional site and vCenter for SANset's VM pick. "Any" leaves the whole estate open.
function WherePick({ sites, site, setSite, vcs, vc, setVc }: { sites: string[]; site: string; setSite: (v: string) => void; vcs: { name: string; site: string }[]; vc: string; setVc: (v: string) => void }) {
  return (
    <div className="gd-row gd-where">
      {sites.length > 0 && <Select label="Site" prefix="Site" size="sm" value={site} onChange={setSite} options={[{ value: "", label: "Any" }, ...sites.map((x) => ({ value: x, label: x }))]} />}
      <Select label="vCenter" prefix="vCenter" size="sm" value={vc} onChange={setVc} search options={[{ value: "", label: "Any" }, ...vcs.map((x) => ({ value: x.name, label: x.name, hint: x.site || undefined }))]} />
    </div>
  );
}

function VmPicker({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const [q, setQ] = useState(value);
  const [dq, setDq] = useState("");
  useEffect(() => { const t = setTimeout(() => setDq(q.trim()), 250); return () => clearTimeout(t); }, [q]);
  const hits = useQuery({
    queryKey: ["gameday-vm", dq],
    queryFn: ({ signal }) => api<{ Hits: Hit[] | null }>(`/api/search${qs({ q: dq, limit: 12 })}`, signal),
    enabled: dq.length >= 2 && dq !== value,
  });
  const vms = (hits.data?.Hits ?? []).filter((h) => h.Kind === "vm" && h.Ref.includes("/"));
  return (
    <div className="gd-vm">
      <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="Type a VM name (e.g. test-vm-01)" aria-label="Test VM" />
      {value && value !== q && <span className="chip">{value}</span>}
      {dq !== value && vms.length > 0 && (
        <ul className="gd-hits">
          {vms.map((h) => {
            const v = h.Ref; // vc/name
            return <li key={h.Ref}><button type="button" className="linkish" onClick={() => { onChange(v); setQ(v); }}>{h.Name}<small> {h.Where}</small></button></li>;
          })}
        </ul>
      )}
    </div>
  );
}

function PlanView({ p, mode, typed, setTyped }: {
  p: GamePlan; mode: string; typed: Record<string, string>; setTyped: (v: Record<string, string>) => void;
}) {
  return (
    <section className="pn gd-pad gd-plan">
      <h2><Num n={4} />{mode === "lab" ? "The commands, filled in for your gear" : "The game on this VM"}</h2>
      {!p.fits && <p className="gd-warn">{p.why}</p>}
      {mode === "lab" && <div className="gd-row">
      </div>}
      {mode === "lab" && (
        <>
          {(p.warnings ?? []).map((w) => <p key={w} className="gd-warn">{w}</p>)}
          {(p.releases ?? []).map((r) => <p key={r} className="muted gd-rel">{r}</p>)}
          <details className="gd-vars" open={(p.missing ?? []).length > 0}>
            <summary>Values used ({p.vars.length}): read by SANset, or typed by you{(p.missing ?? []).length > 0 && <b className="gd-miss"> · fill in: {(p.missing ?? []).join(", ")}</b>}</summary>
            <table className="gd-vt"><tbody>
              {p.vars.map((v) => (
                <tr key={v.key}>
                  <th>{v.label}</th>
                  <td><input value={typed[v.key] ?? v.value} onChange={(e) => setTyped({ ...typed, [v.key]: e.target.value })} aria-label={v.label} /></td>
                  <td className="muted">{v.from === "sanset" ? "from SANset" : v.hint ?? "typed"}</td>
                </tr>
              ))}
              {(p.missing ?? []).filter((k) => !p.vars.some((v) => v.key === k)).map((k) => (
                <tr key={k}><th>{k}</th><td><input value={typed[k] ?? ""} onChange={(e) => setTyped({ ...typed, [k]: e.target.value })} aria-label={k} /></td><td className="gd-miss">SANset does not know it: type it</td></tr>
              ))}
            </tbody></table>
          </details>
          {p.lab && <LabSteps lab={p.lab} />}
        </>
      )}
      {mode === "sim" && p.fits && <p className="muted">Ready. The complaint will name {p.objects[0]}. Investigate anywhere in SANset; this tab shows the problem until you stop or answer.</p>}
    </section>
  );
}

function LabSteps({ lab, undoOnly }: { lab: { before?: GameStep[]; do?: GameStep[]; undo?: GameStep[]; safety?: string[]; wait?: string }; undoOnly?: boolean }) {
  return (
    <div className="gd-lab">
      {!undoOnly && (lab.safety ?? []).length > 0 && <ul className="gd-safety">{(lab.safety ?? []).map((x) => <li key={x}>{x}</li>)}</ul>}
      {!undoOnly && <Steps title="Before: write down what is set now" steps={lab.before} />}
      {!undoOnly && <Steps title="Do: make the problem" steps={lab.do} />}
      <Steps title="Undo: put everything back" steps={lab.undo} />
      {!undoOnly && lab.wait && <p className="muted">{lab.wait}</p>}
      {!undoOnly && waitsForInventory(lab.wait) && <p className="gd-note">Inventory case: SANset sees this change only after its next inventory sync. Start the clock (or tell the player to start looking) after that sync, not when you run the Do steps.</p>}
    </div>
  );
}

function Steps({ title, steps }: { title: string; steps?: GameStep[] }) {
  if (!steps?.length) return null;
  return (
    <div className="gd-steps">
      <h3>{title}</h3>
      <ol>
        {steps.map((s, i) => (
          <li key={i}>
            <div className="gd-say"><span className="chip">{s.where}</span> {s.say}</div>
            {s.cmd && <CmdBox cmd={s.cmd} />}
          </li>
        ))}
      </ol>
    </div>
  );
}

function CmdBox({ cmd }: { cmd: string }) {
  const [done, setDone] = useState(false);
  return (
    <div className="gd-cmd">
      <pre>{cmd}</pre>
      <button type="button" className="btn xs" onClick={() => void copyText(cmd).then((ok) => { setDone(ok); setTimeout(() => setDone(false), 1500); })}>{done ? "Copied" : "Copy"}</button>
    </div>
  );
}

// ---------- Playing ----------

function Play({ id, home }: { id: string; home: GameHome }) {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["gameday-run", id], queryFn: ({ signal }) => api<GameView>(`/api/gameday/runs/${enc(id)}`, signal), refetchInterval: 20_000 });
  const [cause, setCause] = useState("");
  const [where, setWhere] = useState("");
  const [fix, setFix] = useState("");
  const [root, setRoot] = useState("");
  const [rootVM, setRootVM] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [stopping, setStopping] = useState(false);
  const [, tick] = useState(0);
  useEffect(() => { const t = setInterval(() => tick((n) => n + 1), 1000); return () => clearInterval(t); }, []);
  if (q.isPending) return <Loading what="the game" />;
  if (q.isError) return <Failed error={q.error} />;
  const v = q.data;
  const r = v.run;
  const over = !!r.end;
  const mine = practice()?.id === r.id;
  const act = async (path: string, body: unknown) => {
    setBusy(true);
    setErr("");
    try {
      const nv = await postJSON<GameView>(`/api/gameday/runs/${enc(r.id)}/${path}`, body);
      qc.setQueryData(["gameday-run", id], nv);
      void qc.invalidateQueries({ queryKey: ["gameday"] });
      if (nv.run.end && practice()?.id === r.id) {
        setPractice(null);
        void qc.resetQueries();
      }
    } catch (e) {
      setErr(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  const playView = () => {
    setPractice(practiceOf(v));
    void qc.resetQueries();
  };
  const secs = Math.max(0, ((over ? Date.parse(r.end!) : Date.now()) - Date.parse(r.start)) / 1000);
  const isPlayer = r.player === home.user;
  const used = (v.hints ?? []).length;
  const late = secs / 60 > v.par;
  const needRoot = !!v.root_ask && (r.roots ?? []).length > 0;
  const causeList = groupCauses(home.causes);
  return (
    <div className={`gd-play${over ? " over" : ""}`}>
      <div className="gd-main">
        <section className="pn gd-file">
          <div className="gd-fhead">
            <span className="gd-cno big">{v.title.replace(/^Case\s*/, "")}</span>
            <div className="gd-fmeta">
              <span className="gd-flabel">The ticket</span>
              <span className="gd-meta"><Level l={v.level} /><span className="chip">{r.mode === "sim" ? "Simulated" : "Real lab"}</span>{r.blind && <span className="chip">Detective</span>}<span className={`gd-pill ${statusKind(r)}`}>{statusOf(r)}</span></span>
            </div>
            <div className={`gd-clock${late && !over ? " late" : ""}`} aria-label={`time played ${clock(secs)}, par ${v.par} minutes`}><small className="gd-clock-l">{over ? "time played" : "elapsed"} (m:ss)</small>{clock(secs)}<small>par {v.par} min{!over && (late ? ` · ${Math.floor(secs / 60 - v.par)} min over` : ` · ${Math.ceil(v.par - secs / 60)} min left`)}</small></div>
          </div>
          <blockquote className="gd-quote">{v.story.replace(/^"|"$/g, "")}</blockquote>
          {needRoot && !over && <p className="gd-small gd-answerwhat">You answer: the cause, where it is, the exact root ({(r.roots ?? []).length} choices){(r.root_vms ?? []).length > 0 ? ", and the VM behind that root" : ""}, and the fix.</p>}
          <p className="muted gd-small">Test objects: {r.objects.join(", ")} · started {fmtDateTime(new Date(r.start))}{r.master ? ` · set up by ${r.master} for ${r.player}` : ""}</p>
          {!over && (r.mode === "sim" || r.blind) && isPlayer && (
            mine ? <div className="gd-cta"><span>You are in the practice view (the dark bar at the top).</span><Link className="btn primary sm" to={`/vms/${enc(r.vc)}/${enc(r.vm)}`}>Start at the VM page of {r.vm}</Link></div>
              : <div className="gd-cta"><span>{r.mode === "sim" ? "This tab then shows the simulated problem; other tabs stay normal." : "This tab then hides SANset's verdict; other tabs stay normal."}</span><button type="button" className="btn primary sm" onClick={playView}>Play in this tab</button></div>
          )}
          {!over && r.blind && isPlayer && <DetectiveHelp />}
          {!over && r.mode === "lab" && (v.is_master || !r.master) && <LabMode id={r.id} over={false} />}
          {!over && r.mode === "lab" && (v.is_master || !r.master) && v.lab && (
            <details className="gd-labd" open={!r.master}>
              <summary>{r.master ? "Game master: the commands" : "The commands (you are playing alone)"}</summary>
              <LabSteps lab={v.lab} />
            </details>
          )}
          {!over && r.mode === "lab" && r.master && !v.is_master && <p className="muted">{r.master} makes the problem on the test gear. Investigate in SANset as on a real day; the numbers take a few minutes to show.</p>}
        </section>

        {!over && isPlayer && (
          <section className="pn gd-pad gd-hints">
            <div className="gd-h2row">
              <h2>Hints</h2>
              <span className="gd-dots" aria-label={`${used} of ${v.hints_max} hints used`}>{Array.from({ length: v.hints_max }, (_, i) => <i key={i} className={i < used ? "on" : ""} />)}<small>−10 points each</small></span>
            </div>
            {used > 0 ? <ol className="gd-trail">{(v.hints ?? []).map((h, i) => <li key={i}><ClueStep c={h} onOpen={r.mode === "sim" && !mine ? playView : undefined} /></li>)}</ol>
              : <p className="muted gd-small">Stuck? Each hint shows where to look next.</p>}
            {used < v.hints_max ? <button type="button" className="btn sm" disabled={busy} onClick={() => void act("hint", {})}>{used ? "Next hint" : "Give me a hint"}</button> : <span className="muted gd-small">No hints left.</span>}
          </section>
        )}
        {over && <Result v={v} home={home} />}
        {over && r.mode === "lab" && <LabMode id={r.id} over />}
      </div>

      {!over && (
        <aside className="gd-side">
          {isPlayer && (
            <div className="pn gd-sheet">
              <h2>Your answer</h2>
              <ol className="gd-qs">
                <li>
                  <span className="gd-lbl">What is the cause?</span>
                  <PickList name="cause" label="The cause" groups={causeList} value={cause} onChange={setCause} filter />
                </li>
                <li>
                  <span className="gd-lbl">Where is it?</span>
                  <Select label="Where" value={where} onChange={setWhere} options={[{ value: "", label: "Pick where" }, ...home.layers.map((c) => ({ value: c.value, label: c.label }))]} />
                </li>
                {needRoot && (
                  <li className="gd-rootq">
                    <span className="gd-lbl">The root: which one exactly?</span>
                    <p className="gd-small gd-rootask">{v.root_ask && !v.root_ask.startsWith("Pick the exact root") ? v.root_ask : "The cause says what kind of problem it is. The root names the one object behind it: pick it from these."}{(r.root_vms ?? []).length > 0 ? " Then pick the VM behind it (second list below)." : ""} <span className="muted">({(r.roots ?? []).length} choices)</span></p>
                    <PickList name="root" label="The exact root" groups={[{ group: "", items: r.roots ?? [] }]} value={root} onChange={setRoot} filter={(r.roots ?? []).length > 8} />
                    {(r.root_vms ?? []).length > 0 && (
                      <>
                        <span className="gd-lbl">And the VM behind it?</span>
                        <PickList name="root_vm" label="The VM behind the root" groups={[{ group: "", items: r.root_vms ?? [] }]} value={rootVM} onChange={setRootVM} />
                      </>
                    )}
                  </li>
                )}
                <li>
                  <fieldset className="gd-fix"><legend className="gd-lbl">The fix</legend>
                    {groupFixes(v.fix_options).map((g) => (
                      <div key={g.group} className="gd-fixg">
                        <div className="gd-pick-h">{g.group}</div>
                        {g.items.map((o) => (
                          <label key={o.value} className={fix === o.value ? "on" : ""}><input type="radio" name="fix" value={o.value} checked={fix === o.value} onChange={() => setFix(o.value)} /><span>{o.label}</span></label>
                        ))}
                      </div>
                    ))}
                  </fieldset>
                </li>
              </ol>
              {err && <ErrLine>{err}</ErrLine>}
              <button type="button" className="btn primary gd-start" disabled={busy || !cause || !where || !fix || (needRoot && !root) || (needRoot && (r.root_vms ?? []).length > 0 && !rootVM)} onClick={() => void act("answer", { cause, where, fix, root, root_vm: rootVM })}>Solve: send my answer</button>
              <button type="button" className="linkish gd-giveup" disabled={busy} onClick={() => void act("stop", { status: "gave-up" })}>Give up and show the answer</button>
            </div>
          )}
          <div className="pn gd-stopbox">
            {r.mode === "lab" && v.lab?.undo?.length ? (
              stopping ? (
                <>
                  <h3>Stop: undo first</h3>
                  <LabSteps lab={v.lab} undoOnly />
                  <button type="button" className="btn danger sm" disabled={busy} onClick={() => void act("stop", { status: "stopped" })}>I ran the undo steps: stop</button>
                  <span className="muted gd-small">Changes lab mode made are undone by SANset when you stop.</span>
                </>
              ) : <button type="button" className="btn danger sm" onClick={() => setStopping(true)}>Stop the game</button>
            ) : <button type="button" className="btn danger sm" disabled={busy} onClick={() => void act("stop", { status: "stopped" })}>Stop the game</button>}
            <span className="muted gd-small">{r.mode === "sim" ? "Ends the simulated problem at once." : "Shows the undo steps, then checks things are back to normal."}</span>
          </div>
        </aside>
      )}
    </div>
  );
}

function Result({ v, home }: { v: GameView; home: GameHome }) {
  const r = v.run;
  const qc = useQueryClient();
  const nav = useNavigate();
  const [again, setAgain] = useState("");
  const playAgain = async () => {
    setAgain("…");
    try {
      const nv = await startRun({ scenario: r.scenario, mode: "sim", vm: `${r.vc}/${r.vm}`, naa: r.naa ?? "", fabric: r.fabric ?? "", vars: {}, player: "", blind: !!r.blind });
      void qc.invalidateQueries({ queryKey: ["gameday"] });
      setPractice(practiceOf(nv));
      void qc.resetQueries();
      nav(`/gameday?run=${enc(nv.run.id)}`);
      setAgain("");
    } catch (e) {
      setAgain(e instanceof BusyError ? e.busy.text : errorText(e));
    }
  };
  const ck = useQuery({ queryKey: ["gameday-check", r.id], queryFn: ({ signal }) => api<GameCheck>(`/api/gameday/runs/${enc(r.id)}/check`, signal), staleTime: 60_000 });
  const label = (list: GameChoice[], k?: string) => list.find((c) => c.value === k)?.label ?? k ?? "";
  const g = r.score;
  const pct = g ? Math.max(0, Math.min(1, g.points / g.max)) : 0;
  return (
    <>
      <section className="pn gd-pad gd-result">
        {g ? (
          <div className="gd-score">
            <svg viewBox="0 0 120 120" className="gd-ring" aria-hidden="true">
              <defs><linearGradient id="gdsun" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stopColor="#f5a524" /><stop offset=".5" stopColor="#e4572e" /><stop offset="1" stopColor="#9c2f6b" /></linearGradient></defs>
              <circle cx="60" cy="60" r="50" className="bg" />
              <circle cx="60" cy="60" r="50" className="fg" strokeDasharray={`${pct * 314.2} 314.2`} transform="rotate(-90 60 60)" />
              <text x="60" y="58" textAnchor="middle" className="pts">{g.points}</text>
              <text x="60" y="78" textAnchor="middle" className="max">of {g.max}</text>
            </svg>
            <div>
              <h2>{statusOf(r)}</h2>
              <ul className="gd-lines">{g.lines.map((l) => {
                const bad = l.startsWith("+0") || l.startsWith("-");
                const half = l.includes(" close:");
                return <li key={l} className={bad ? "bad" : half ? "half" : "ok"}><span className="mk">{bad ? "✕" : half ? "½" : "✓"}</span>{l}</li>;
              })}</ul>
              {r.answer && <p className="muted gd-small">You said: {label(home.causes, r.answer.cause)} · {label(home.layers, r.answer.where)}{r.answer.root ? ` · ${r.answer.root}` : ""}{r.answer.root_vm ? ` · ${r.answer.root_vm.replace(/^.*\//, "")}` : ""}</p>}
            </div>
          </div>
        ) : <h2>{statusText[r.status]}</h2>}
      </section>
      {v.reveal && (
        <section className="pn gd-pad gd-reveal">
          <span className="gd-stamp">Case closed</span>
          <h2>{v.reveal.title}</h2>
          <div className="gd-facts">
            <div><span>Cause</span><b>{v.reveal.cause_text}</b></div>
            <div><span>Where</span><b>{label(home.layers, v.reveal.where)}</b></div>
            {v.reveal.root && <div><span>The root</span><b>{v.reveal.root}</b></div>}
          </div>
          <p>{v.reveal.explain}</p>
          {v.reveal.teaches && <p className="gd-teach"><b>What this case teaches:</b> {v.reveal.teaches}{(v.reveal.techs ?? []).length > 0 && <> ({v.reveal.techs!.join(", ")})</>}</p>}
          <p className="gd-fixline"><b>Fix:</b> {v.reveal.fix}</p>
          {(v.reveal.herrings ?? []).length > 0 && <p className="muted"><b>Red herring:</b> {v.reveal.herrings!.join(" ")}</p>}
          {(v.reveal.walkthrough ?? []).length > 0 && <>
            <h3>How to find it, step by step</h3>
            {r.mode === "sim" && (
              <div className="gd-simnote">
                <p><b>The numbers in this case were simulated.</b> The game is over, so the &quot;Open it&quot; links show today&apos;s real numbers, not the problem. To follow these steps with the problem on the pages, play the case again on the same VM.</p>
                <button type="button" className="btn sm" disabled={again === "…"} onClick={() => void playAgain()}>{again === "…" ? "Starting…" : "Play this case again"}</button>
                {again && again !== "…" && <ErrLine>{again}</ErrLine>}
              </div>
            )}
            <ol className="gd-trail">{v.reveal.walkthrough!.map((c, i) => <li key={i}><ClueStep c={c} note={r.mode === "sim" ? "real numbers now" : undefined} /></li>)}</ol>
          </>}
          {r.mode === "lab" && v.lab?.undo?.length ? <details className="gd-labd"><summary>Undo steps</summary><LabSteps lab={v.lab} undoOnly /></details> : null}
        </section>
      )}
      <section className="pn gd-pad">
        <h2>SANset's own scorecard</h2>
        {ck.isPending ? <Loading what="SANset's view of the game window" /> : ck.isError ? <ErrLine onRetry={() => void ck.refetch()}>{errorText(ck.error)}</ErrLine> : (
          <>
            <p className={ck.data.detected ? "gd-ok" : "gd-warn"}>{ck.data.lines.join(" ")}</p>
            <Timeline pts={ck.data.points} />
            <p className="gd-pages">Where it showed: {ck.data.pages.map((p) => <Link key={p.path} className="chip" to={p.path}>{p.label}</Link>)}</p>
            {r.mode === "lab" && <button type="button" className="btn sm" onClick={() => void ck.refetch()}>Check again (back to normal?)</button>}
          </>
        )}
      </section>
    </>
  );
}

function Timeline({ pts, hide }: { pts: GamePoint[]; hide?: boolean }) {
  return (
    <table className="gd-tl">
      <thead><tr><th>Time</th><th>What SANset said about the VM</th></tr></thead>
      <tbody>
        {pts.map((p) => (
          <tr key={p.at} className={p.hit ? "hit" : ""}>
            <td>{fmtDateTime(new Date(p.at))}</td>
            <td>{hide ? "…" : p.state === "clean" ? "Not slow" : p.state === "nodata" ? "No data yet" : p.title || p.case}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function MyGames({ home, open }: { home: GameHome; open: (id: string) => void }) {
  if (!home.runs.length) return <section className="pn gd-pad"><div className="empty empty-row"><EmptyIcon /><span>No games yet. Start one under New game.</span></div></section>;
  return (
    <section className="pn">
      <table className="gd-mine">
        <thead><tr><th>Case</th><th>Mode</th><th>VM</th><th>Started</th><th>Status</th><th>Score</th></tr></thead>
        <tbody>
          {home.runs.map((v) => {
            const g = v.run.score;
            return (
              <tr key={v.run.id} onClick={() => open(v.run.id)}>
                <td><button type="button" className="linkish" onClick={(e) => { e.stopPropagation(); open(v.run.id); }}><b>{v.run.end || v.is_master ? v.title : "A mystery"}</b></button>{v.is_master && <small className="muted"> for {v.run.player}</small>} <Level l={v.level} /></td>
                <td>{v.run.mode === "sim" ? "Simulated" : "Real lab"}</td>
                <td>{v.run.vm}</td>
                <td>{fmtDateTime(new Date(v.run.start))}</td>
                <td><span className={`gd-pill ${statusKind(v.run)}`}>{statusOf(v.run)}</span></td>
                <td>{g ? <span className="gd-sbar"><span className="gd-tr"><span className="gd-fl" style={{ width: `${Math.max(0, Math.min(100, (100 * g.points) / g.max))}%` }} /></span><b>{g.points}</b><small>/ {g.max}</small></span> : ""}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </section>
  );
}

// ---------- Replay ----------

function isoLocal(d: Date) {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

function Replay() {
  const now = useMemo(() => new Date(), []);
  const [vm, setVm] = useState("");
  const [from, setFrom] = useState(isoLocal(new Date(now.getTime() - 6 * 3600_000)));
  const [to, setTo] = useState(isoLocal(now));
  const [guess, setGuess] = useState(true);
  const [shown, setShown] = useState(false);
  const [go, setGo] = useState(0);
  const inc = useQuery({ queryKey: ["incidents", "gameday"], queryFn: ({ signal }) => api<IncidentsResp>("/api/incidents?limit=20", signal), retry: false });
  const rp = useQuery({
    queryKey: ["gameday-replay", vm, from, to, go],
    queryFn: ({ signal }) => api<{ points: GamePoint[] }>(`/api/gameday/replay${qs({ vm, from: new Date(from).toISOString(), to: new Date(to).toISOString() })}`, signal),
    enabled: go > 0 && !!vm,
  });
  return (
    <div className="gd-new">
      <section className="pn gd-pad">
        <h2>Replay a past incident</h2>
        <p className="muted">SANset reruns its own diagnosis of a VM over a past window from stored history. Nothing is read from the sources and nothing changes. With &quot;Guess first&quot; you look at the pages for that time yourself, then reveal what SANset said.</p>
        {(inc.data?.Incidents ?? []).length > 0 && (
          <div className="gd-row gd-incs">
            <span className="muted">Pick an incident to set the window:</span>
            {inc.data!.Incidents.slice(0, 8).map((i) => (
              <button key={i.ID} type="button" className="chip linkish" onClick={() => { const s = new Date(i.Start); setFrom(isoLocal(new Date(s.getTime() - 15 * 60_000))); setTo(isoLocal(i.End ? new Date(i.End) : new Date())); setShown(false); }}>{i.Title}</button>
            ))}
          </div>
        )}
        <VmPicker value={vm} onChange={setVm} />
        <div className="gd-row">
          <label className="gd-field">From<input type="datetime-local" value={from} onChange={(e) => setFrom(e.target.value)} /></label>
          <label className="gd-field">To<input type="datetime-local" value={to} onChange={(e) => setTo(e.target.value)} /></label>
          <label className="gd-check"><input type="checkbox" checked={guess} onChange={(e) => setGuess(e.target.checked)} /> Guess first</label>
          <button type="button" className="btn primary sm" disabled={!vm} onClick={() => { setGo((n) => n + 1); setShown(false); }}>Replay</button>
        </div>
      </section>
      {go > 0 && vm && (rp.isPending ? <Loading what="the replay (a diagnosis per step)" /> : rp.isError ? <ErrLine onRetry={() => void rp.refetch()}>{errorText(rp.error)}</ErrLine> : (
        <section className="pn gd-pad">
          <Timeline pts={rp.data.points} hide={guess && !shown} />
          {guess && !shown && <button type="button" className="btn sm" onClick={() => setShown(true)}>Show what SANset said</button>}
          <p className="muted">Look at that time yourself: <Link to={`/vms/${vm.split("/").map(enc).join("/")}`}>VM page</Link>, <Link to="/events">Events</Link>, <Link to="/history">What changed</Link>.</p>
        </section>
      ))}
    </div>
  );
}

/** One clue: where to go (with a link when there is a page), what to read, what it tells. */
function ClueStep({ c, onOpen, note }: { c: GameClue; onOpen?: () => void; note?: string }) {
  return (
    <div className="gd-clue">
      <p>{c.do}{c.page && <> <Link to={c.page} onClick={onOpen}>Open it</Link>{note && <small className="muted"> ({note})</small>}</>}</p>
      <p><b>Look at:</b> {c.look}</p>
      {c.means && <p className="muted"><b>It tells you:</b> {c.means}</p>}
    </div>
  );
}

// Teaches: what a case trains, behind a click on its card. Open, it narrows
// the field a little, so it stays shut until asked for.
function Teaches({ text }: { text: string }) {
  const [open, setOpen] = useState(false);
  return (
    <span className="gd-teaches" onClick={(e) => { e.stopPropagation(); setOpen((o) => !o); }} role="button" tabIndex={0}
      onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); e.stopPropagation(); setOpen((o) => !o); } }}>
      {open ? <>What it teaches: {text}</> : "What it teaches (a small hint)"}
    </span>
  );
}
