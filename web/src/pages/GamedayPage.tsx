import "./storage.css";
import "./gameday.css";
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { api, postJSON, qs, enc, copyText, fmtDateTime, fmtTime, errorText, type GameHome, type GamePlan, type GameView, type GameCheck, type GameStep, type GameChoice, type GameScenario, type GameClue, type GamePoint, type Hit, type IncidentsResp } from "../api";
import { useUrlState } from "../components/urlState";
import { Select } from "../components/Select";
import { Purpose } from "../components/Purpose";
import { ErrLine, Failed, Loading } from "../components/Status";
import { practice, setPractice } from "../practice";

// Game days (docs/gamedays.md): practise storage problems, simulated (only this tab sees it) or for real on test
// gear (the page fills in the commands, a person runs them; SANset runs nothing).

const levelText: Record<string, string> = { easy: "Easy", medium: "Medium", hard: "Hard" };
const platText: Record<string, string> = { netapp: "NetApp", fc: "MDS fabric", pmax: "PowerMax", pflex: "PowerFlex", ucs: "UCS FI" };
const statusText: Record<string, string> = { running: "Playing", solved: "Solved", "gave-up": "Gave up", stopped: "Stopped" };
/** "Solved" only when every part was right; a partly right answer says so. */
function statusOf(r: { status: string; score?: { cause_ok: boolean; where_ok: boolean; fix_ok: boolean; root_ok?: boolean } | null; roots?: unknown[] | null }): string {
  const g = r.score;
  if (r.status !== "solved" || !g) return statusText[r.status] ?? r.status;
  const full = g.cause_ok && g.where_ok && g.fix_ok && (!(r.roots ?? []).length || g.root_ok);
  return full ? "Solved" : g.cause_ok ? "Partly solved" : "Answered, cause missed";
}

export function GamedayPage() {
  const [{ run, tab }, set] = useUrlState({ run: "", tab: "" });
  const home = useQuery({ queryKey: ["gameday"], queryFn: ({ signal }) => api<GameHome>("/api/gameday", signal), refetchInterval: 30_000 });
  if (home.isPending) return <Loading what="game days" />;
  if (home.isError) return <Failed error={home.error} onRetry={() => void home.refetch()} />;
  const h = home.data;
  const active = h.runs.filter((r) => !r.run.end);
  const t = run ? "play" : tab || (active.length ? "mine" : "new");
  return (
    <>
      <div className="st-head">
        <div><h1>Game days<small>a made-up ticket, the real SANset pages: find the root</small></h1><Purpose /></div>
      </div>
      {h.practice.length > 0 && (
        <p className="gd-note" role="status">Practice in progress (real lab): {h.practice.map((n) => `${n.objects.join(", ")} by ${n.player} since ${fmtTime(new Date(n.start))}`).join("; ")}.</p>
      )}
      <div className="gd-tabs" role="tablist">
        {([["new", "New game"], ["mine", `My games${active.length ? ` (${active.length} playing)` : ""}`], ["replay", "Replay a past incident"]] as const).map(([k, l]) => (
          <button key={k} type="button" role="tab" aria-selected={t === k} className={`btn sm${t === k ? " primary" : ""}`} onClick={() => set({ tab: k, run: "" })}>{l}</button>
        ))}
        {run && <button type="button" role="tab" aria-selected className="btn sm primary">The game</button>}
      </div>
      {t === "new" && <NewGame home={h} onStarted={(id) => set({ run: id, tab: "" })} />}
      {t === "mine" && <MyGames home={h} open={(id) => set({ run: id })} />}
      {t === "replay" && <Replay />}
      {t === "play" && <Play id={run} home={h} />}
    </>
  );
}

// ---------- New game ----------

function NewGame({ home, onStarted }: { home: GameHome; onStarted: (id: string) => void }) {
  const qc = useQueryClient();
  const nav = useNavigate();
  const [mode, setMode] = useState<"sim" | "lab">("sim");
  const [vm, setVm] = useState("");
  const [scenario, setScenario] = useState("random");
  const [level, setLevel] = useState("");
  const [player, setPlayer] = useState("");
  const [forOther, setForOther] = useState(false);
  const [blind, setBlind] = useState(true);
  const [naa, setNaa] = useState("");
  const [fabric, setFabric] = useState("");
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const sc = scenario === "random" ? undefined : home.scenarios.find((s) => s.id === scenario);
  const fitsMode = (s: GameScenario) => (mode === "sim" ? s.has_sim : !!s.lab);
  useEffect(() => {
    if (mode === "lab" && scenario === "random") setScenario(""); // the lab: the master picks one that fits the gear
  }, [mode, scenario, home.scenarios]);
  const varQs = Object.fromEntries(Object.entries(typed).map(([k, v]) => ["var." + k, v]));
  const plan = useQuery({
    queryKey: ["gameday-plan", scenario, vm, mode, naa, fabric, typed],
    queryFn: ({ signal }) => api<GamePlan>(`/api/gameday/plan${qs({ scenario, vm, mode, naa, fabric, ...varQs })}`, signal),
    enabled: !!vm && !!sc,
  });
  const p = plan.data;
  const start = async () => {
    setBusy(true);
    setErr("");
    try {
      const v = await postJSON<GameView>("/api/gameday/runs", { scenario, level, mode, vm, naa, fabric, vars: typed, player: forOther ? player.trim() : "", blind });
      void qc.invalidateQueries({ queryKey: ["gameday"] });
      if (v.run.mode === "sim" && !v.is_master) {
        setPractice({ id: v.run.id, title: v.title, vm: v.run.vm, vc: v.run.vc });
        void qc.resetQueries(); // every page re-reads through the practice view
        nav(`/gameday?run=${enc(v.run.id)}`);
      }
      onStarted(v.run.id);
    } catch (e) {
      setErr(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  const canStart = !!vm && (mode === "sim" || (p?.fits && !(p.missing ?? []).length)) && (!sc || !p || p.fits);
  return (
    <div className="gd-new">
      <section className="pn gd-pad">
        <h2>1. How do you want to play?</h2>
        <div className="gd-modes">
          <button type="button" className="tile" aria-pressed={mode === "sim"} onClick={() => setMode("sim")}>
            <b>Simulated</b><span>SANset lays a made-up problem over its real numbers. Nothing is touched. Only you, in this browser tab, see it: other people, alerts, incidents and reports stay normal.</span>
          </button>
          <button type="button" className="tile" aria-pressed={mode === "lab"} onClick={() => setMode("lab")}>
            <b>Real lab</b><span>You, or a colleague as game master, make the problem for real on test gear with the commands SANset fills in. SANset runs nothing. Everyone sees a short &quot;practice in progress&quot; note.</span>
          </button>
        </div>
      </section>
      <section className="pn gd-pad">
        <h2>2. The test VM</h2>
        <p className="muted">The VM the complaint is about. Its path decides the games that fit: NetApp, MDS, PowerMax, PowerFlex.{mode === "lab" && " In the lab pick a test VM on your test ESXi host, test LUN and test switch."}</p>
        <VmPicker value={vm} onChange={(v) => { setVm(v); setNaa(""); setFabric(""); setTyped({}); }} />
      </section>
      <section className="pn gd-pad">
        <h2>3. The game</h2>
        {mode === "sim" && (
          <div className="gd-row">
            <button type="button" className="tile gd-surprise" aria-pressed={scenario === "random"} onClick={() => setScenario("random")}><b>Surprise me</b><span>A game that fits this VM, picked at random. You see only the complaint.</span></button>
            {scenario === "random" && <Select size="sm" label="Level" prefix="Level" value={level} onChange={setLevel} options={[{ value: "", label: "Any" }, { value: "easy", label: "Easy" }, { value: "medium", label: "Medium" }, { value: "hard", label: "Hard" }]} />}
          </div>
        )}
        <label className="gd-check"><input type="checkbox" checked={blind} onChange={(e) => setBlind(e.target.checked)} /> Detective (on by default): SANset hides its own verdict while you play, so you read the evidence yourself (+20 points). Untick for an easier game where SANset says what it thinks.</label>
        <label className="gd-check"><input type="checkbox" checked={forOther} onChange={(e) => setForOther(e.target.checked)} /> Game master: set this up for a colleague (you play it yourself, as {home.user}, unless you tick this)</label>
        {forOther && <>
          <label className="gd-field">Colleague's sign-in name<input value={player} onChange={(e) => setPlayer(e.target.value)} placeholder="their AD user name" /></label>
          <p className="muted">They see the game under Game days &gt; My games when they sign in; you see the answer and the commands.{mode === "sim" && " A simulated game shows only in their own tab once they open it."}</p>
        </>}
        {mode === "lab" && <p className="muted">In the lab the game master picks the game and sees the commands. Playing alone, you see them too: for a blind game, let a colleague set it up for you (below).</p>}
        {mode === "sim" && home.scenarios.some((s) => !s.has_sim) && <p className="muted">{home.scenarios.filter((s) => !s.has_sim).length} games exist only in the lab: they change zoning or paths, which a simulation cannot fake.</p>}
        <div className="gd-cards">
          {home.scenarios.filter(fitsMode).map((s) => (
            <button key={s.id} type="button" className="tile gd-card" aria-pressed={scenario === s.id} onClick={() => setScenario(s.id)}>
              <b>{s.title}</b>
              <span className="gd-teaser">{s.story.replaceAll("{{vm}}", "the VM").replaceAll(/\{\{[a-z_]+\}\}/g, "…")}</span>
              <span className="gd-tags"><span className={`gd-lvl ${s.level}`}>{levelText[s.level]}</span>{!(blind && mode === "sim") && s.platforms.map((x) => <span key={x} className="chip">{platText[x] ?? x}</span>)}<span className="muted">about {s.minutes} min</span></span>
            </button>
          ))}
        </div>
      </section>
      {vm && sc && (plan.isPending ? <Loading what="the plan" /> : plan.isError ? <ErrLine onRetry={() => void plan.refetch()}>{errorText(plan.error)}</ErrLine> : p && (
        <PlanView p={p} mode={mode} typed={typed} setTyped={setTyped} naa={naa} setNaa={setNaa} fabric={fabric} setFabric={setFabric} />
      ))}
      <div className="gd-go">
        {err && <ErrLine>{err}</ErrLine>}
        <button type="button" className="btn primary" disabled={!canStart || busy} onClick={() => void start()}>{busy ? "Starting…" : mode === "sim" ? "Start the game" : "Start: mark the practice window"}</button>
        {mode === "lab" && <span className="muted">Start before you run the Do steps: SANset times its detection from here.</span>}
      </div>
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
      {value && <span className="chip">{value}</span>}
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

function PlanView({ p, mode, typed, setTyped, naa, setNaa, fabric, setFabric }: {
  p: GamePlan; mode: string; typed: Record<string, string>; setTyped: (v: Record<string, string>) => void; naa: string; setNaa: (v: string) => void; fabric: string; setFabric: (v: string) => void;
}) {
  return (
    <section className="pn gd-pad gd-plan">
      <h2>{mode === "lab" ? "4. The commands, filled in for your gear" : "4. The game on this VM"}</h2>
      {!p.fits && <p className="gd-warn">{p.why}</p>}
      {mode === "lab" && <div className="gd-row">
        {p.devices.length > 1 && <Select size="sm" label="Device" prefix="Device" value={naa || p.naa} onChange={setNaa} options={p.devices.map((d) => ({ value: d.naa, label: d.label }))} />}
        {p.fabrics.length > 1 && <Select size="sm" label="Fabric" prefix="Fabric" value={fabric || p.fabric} onChange={setFabric} options={p.fabrics.map((f) => ({ value: f, label: f }))} />}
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
    setPractice({ id: r.id, title: v.title, vm: r.vm, vc: r.vc });
    void qc.resetQueries();
  };
  const secs = Math.max(0, ((over ? Date.parse(r.end!) : Date.now()) - Date.parse(r.start)) / 1000);
  const isPlayer = r.player === home.user;
  return (
    <div className="gd-play">
      <section className="pn gd-pad gd-story">
        <div className="gd-meta">
          <span className={`gd-lvl ${v.level}`}>{levelText[v.level] ?? v.level}</span>
          <span className="chip">{r.mode === "sim" ? "Simulated: only the player's tab" : "Real lab"}</span>
          <span className="chip">{statusText[r.status]}</span>
          <span className="gd-clock" aria-label="time played">{Math.floor(secs / 60)}:{String(Math.floor(secs % 60)).padStart(2, "0")} <small>par {v.par} min</small></span>
        </div>
        <h2>{v.title}</h2>
        <blockquote>{v.story}</blockquote>
        <p className="muted">Test objects: {r.objects.join(", ")}. Started {fmtDateTime(new Date(r.start))}{r.master ? `, set up by ${r.master} for ${r.player}` : ""}.</p>
        {!over && (r.mode === "sim" || r.blind) && isPlayer && (
          mine ? <p>Investigate anywhere: start at the <Link to={`/vms/${enc(r.vc)}/${enc(r.vm)}`}>VM page of {r.vm}</Link>. The red bar at the top says you are in the practice view.</p>
            : <p><button type="button" className="btn primary sm" onClick={playView}>Play in this tab</button> <span className="muted">{r.mode === "sim" ? "This tab then shows the simulated problem; other tabs stay normal." : "This tab then hides SANset's verdict while you investigate; other tabs stay normal."}</span></p>
        )}
        {!over && r.mode === "lab" && (v.is_master || !r.master) && v.lab && (
          <details className="gd-labd" open={!r.master}>
            <summary>{r.master ? "Game master: the commands" : "The commands (you are playing alone)"}</summary>
            <LabSteps lab={v.lab} />
          </details>
        )}
        {!over && r.mode === "lab" && r.master && !v.is_master && <p className="muted">{r.master} makes the problem on the test gear. Investigate in SANset as you would on a real day; the numbers take a few minutes to show.</p>}
      </section>

      {!over && isPlayer && (
        <section className="pn gd-pad">
          <h2>Hints <small className="muted">{(v.hints ?? []).length} of {v.hints_max}, 10 points each</small></h2>
          <ol className="gd-hintlist">{(v.hints ?? []).map((h, i) => <li key={i}><ClueStep c={h} onOpen={r.mode === "sim" && !mine ? playView : undefined} /></li>)}</ol>
          {(v.hints ?? []).length < v.hints_max ? <button type="button" className="btn sm" disabled={busy} onClick={() => void act("hint", {})}>Give me a hint</button> : <span className="muted">No hints left</span>}
        </section>
      )}

      {!over && isPlayer && (
        <section className="pn gd-pad gd-answer">
          <h2>Your answer</h2>
          <div className="gd-row">
            <Select label="Cause" prefix="Cause" value={cause} onChange={setCause} options={[{ value: "", label: "Pick the cause" }, ...home.causes.map((c: GameChoice) => ({ value: c.value, label: c.label }))]} search />
            <Select label="Where" prefix="Where" value={where} onChange={setWhere} options={[{ value: "", label: "Pick where" }, ...home.layers.map((c) => ({ value: c.value, label: c.label }))]} />
          </div>
          {v.root_ask && (r.roots ?? []).length > 0 && (
            <Select label="The exact root" prefix="Root" value={root} onChange={setRoot} options={[{ value: "", label: v.root_ask }, ...(r.roots ?? []).map((c) => ({ value: c.value, label: c.label }))]} search />
          )}
          <fieldset className="gd-fix"><legend>The fix</legend>
            {v.fix_options.map((o) => (
              <label key={o.value}><input type="radio" name="fix" value={o.value} checked={fix === o.value} onChange={() => setFix(o.value)} /> {o.label}</label>
            ))}
          </fieldset>
          {err && <ErrLine>{err}</ErrLine>}
          <div className="gd-row">
            <button type="button" className="btn primary" disabled={busy || !cause || !where || !fix || (!!v.root_ask && (r.roots ?? []).length > 0 && !root)} onClick={() => void act("answer", { cause, where, fix, root })}>Solve: send my answer</button>
            <button type="button" className="btn" disabled={busy} onClick={() => void act("stop", { status: "gave-up" })}>Give up and show the answer</button>
          </div>
        </section>
      )}

      {!over && (
        <section className="pn gd-pad gd-stop">
          {r.mode === "lab" && v.lab?.undo?.length ? (
            stopping ? (
              <>
                <h2>Stop: undo first</h2>
                <LabSteps lab={v.lab} undoOnly />
                <button type="button" className="btn danger" disabled={busy} onClick={() => void act("stop", { status: "stopped" })}>I ran the undo steps: stop the game</button>
              </>
            ) : <button type="button" className="btn danger" onClick={() => setStopping(true)}>Stop the game</button>
          ) : <button type="button" className="btn danger" disabled={busy} onClick={() => void act("stop", { status: "stopped" })}>Stop the game</button>}
          <span className="muted">{r.mode === "sim" ? "Stop ends the simulated problem at once." : "Stop shows the undo steps, then checks from SANset's reads that things are back to normal."}</span>
        </section>
      )}

      {over && <Result v={v} home={home} />}
    </div>
  );
}

function Result({ v, home }: { v: GameView; home: GameHome }) {
  const r = v.run;
  const ck = useQuery({ queryKey: ["gameday-check", r.id], queryFn: ({ signal }) => api<GameCheck>(`/api/gameday/runs/${enc(r.id)}/check`, signal), staleTime: 60_000 });
  const label = (list: GameChoice[], k?: string) => list.find((c) => c.value === k)?.label ?? k ?? "";
  return (
    <>
      <section className="pn gd-pad gd-result">
        {r.score ? (
          <>
            <h2>Score: {r.score.points} <small className="muted">of {r.score.max}</small></h2>
            <ul className="gd-lines">{r.score.lines.map((l) => <li key={l} className={l.startsWith("+0") || l.startsWith("-") ? "bad" : "ok"}>{l}</li>)}</ul>
            {r.answer && <p className="muted">You said: {label(home.causes, r.answer.cause)}; {label(home.layers, r.answer.where)}{r.answer.root ? `; ${r.answer.root}` : ""}.</p>}
          </>
        ) : <h2>{statusText[r.status]}</h2>}
        {v.reveal && (
          <div className="gd-reveal">
            <h3>What it was</h3>
            <p><b>{v.reveal.title}:</b> {v.reveal.cause_text} · {label(home.layers, v.reveal.where)}{v.reveal.root && <> · the root: <b>{v.reveal.root}</b></>}</p>
            <p>{v.reveal.explain}</p>
            <p><b>Fix:</b> {v.reveal.fix}</p>
            {(v.reveal.herrings ?? []).length > 0 && <p className="muted"><b>Red herring:</b> {v.reveal.herrings!.join(" ")}</p>}
            {(v.reveal.walkthrough ?? []).length > 0 && <>
              <h3>How to find it, step by step</h3>
              <ol className="gd-hintlist">{v.reveal.walkthrough!.map((c, i) => <li key={i}><ClueStep c={c} /></li>)}</ol>
              {r.mode === "sim" && <p className="muted">The simulated numbers are gone now that the game is over. Start the same game again to follow these steps yourself.</p>}
            </>}
          </div>
        )}
        {r.mode === "lab" && v.lab?.undo?.length ? <details className="gd-labd"><summary>Undo steps</summary><LabSteps lab={v.lab} undoOnly /></details> : null}
      </section>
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
  if (!home.runs.length) return <section className="pn gd-pad"><div className="empty">No games yet. Start one under New game.</div></section>;
  return (
    <section className="pn">
      <table className="gd-mine">
        <thead><tr><th>Game</th><th>Mode</th><th>VM</th><th>Started</th><th>Status</th><th>Score</th></tr></thead>
        <tbody>
          {home.runs.map((v) => (
            <tr key={v.run.id}>
              <td><button type="button" className="linkish" onClick={() => open(v.run.id)}>{v.run.end || v.is_master ? v.title : "A mystery"}</button>{v.is_master && <small className="muted"> for {v.run.player}</small>}</td>
              <td>{v.run.mode === "sim" ? "Simulated" : "Real lab"}</td>
              <td>{v.run.vm}</td>
              <td>{fmtDateTime(new Date(v.run.start))}</td>
              <td>{statusOf(v.run)}</td>
              <td>{v.run.score ? `${v.run.score.points} / ${v.run.score.max}` : ""}</td>
            </tr>
          ))}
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
function ClueStep({ c, onOpen }: { c: GameClue; onOpen?: () => void }) {
  return (
    <div className="gd-clue">
      <p>{c.do}{c.page && <> <Link to={c.page} onClick={onOpen}>Open it</Link></>}</p>
      <p><b>Look at:</b> {c.look}</p>
      {c.means && <p className="muted"><b>It tells you:</b> {c.means}</p>}
    </div>
  );
}
