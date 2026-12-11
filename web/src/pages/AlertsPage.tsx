import "./storage.css";
import "./security.css";
import { useEffect, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useMutation, useQuery } from "@tanstack/react-query";
import { api, copyText, fmtDateTime, num, postJSON, type AlertDraft, type AlertsInfo, type DraftAnswer, type NoiseState } from "../api";
import { Purpose } from "../components/Purpose";
import { ErrLine, Failed } from "../components/Status";
import { GuardNote, Marked } from "../components/Guard";

const verdictTag: Record<string, [string, string]> = {
  never: ["info", "Never fired"], quiet: ["ok", "Quiet"], ok: ["ok", "OK"], noisy: ["crit", "Too noisy"], error: ["warn", "Could not run"],
};

const dur = (s: number) => (s >= 86400 ? `${(s / 86400).toFixed(1)} d` : s >= 3600 ? `${(s / 3600).toFixed(1)} h` : `${Math.max(1, Math.round(s / 60))} min`);
const labelText = (l: Record<string, string>) => Object.entries(l).filter(([k]) => k !== "instance" || Object.keys(l).length < 3).map(([, v]) => v).join(" ");

function Copy({ text }: { text: string }) {
  const [done, setDone] = useState(false);
  return (
    <button type="button" className="btn xs" onClick={() => void copyText(text).then((ok) => { if (ok) { setDone(true); setTimeout(() => setDone(false), 1500); } })}>
      {done ? "Copied" : "Copy"}
    </button>
  );
}

function Result({ a, onRetest, busy }: { a: DraftAnswer; onRetest: (d: AlertDraft) => void; busy: boolean }) {
  const [d, setD] = useState(a.Draft);
  const [fmt, setFmt] = useState<"grafana" | "prom">("grafana");
  useEffect(() => setD(a.Draft), [a.Draft]);
  const bt = a.Backtest;
  const changed = d.Value !== a.Draft.Value || d.For !== a.Draft.For || d.Op !== a.Draft.Op;
  return (
    <>
      <section className="pn">
        <div className="ph"><h2>Draft<span className="count">{a.By === "sanset" ? "SANset's own" : `by ${a.By}`}</span></h2></div>
        <div className="pb al-draft">
          <code className="ask-q-code">{d.Query}</code>
          <form className="al-row" onSubmit={(e) => { e.preventDefault(); onRetest(d); }}>
            <label>Fires when <select className="sel" value={d.Op} onChange={(e) => setD({ ...d, Op: e.target.value as ">" | "<" })}><option value=">">over</option><option value="<">under</option></select></label>
            <input className="inp al-num" type="number" step="any" aria-label="Threshold" value={d.Value} onChange={(e) => setD({ ...d, Value: Number(e.target.value) })} />
            <span className="note">{d.Unit}</span>
            <label>for <input className="inp al-num" aria-label="For" value={d.For} onChange={(e) => setD({ ...d, For: e.target.value })} /></label>
            <span className="note">{d.Severity}</span>
            <button type="submit" className="btn xs" disabled={busy || !changed}>Backtest again</button>
          </form>
          {d.Summary && a.By !== "sanset" && <p className="note">Summary: <Marked text={d.Summary} guard={a.Guard} /></p>}
          <GuardNote guard={a.Guard} />
          {a.Note && <p className="note">{a.Note}</p>}
        </div>
      </section>
      {bt && (
        <section className="pn">
          <div className="ph">
            <h2>Would have fired {num(bt.Fired)} {bt.Fired === 1 ? "time" : "times"} in {bt.Days} days</h2>
            <span className={`tag ${verdictTag[bt.Verdict]?.[0] ?? ""}`}>{verdictTag[bt.Verdict]?.[1] ?? bt.Verdict}</span>
          </div>
          <p className="note al-pad">{num(bt.Series)} {bt.Series === 1 ? "object" : "objects"}, about {bt.PerDay.toFixed(1)} a day. Replayed at {bt.Step} steps: <code>{bt.Expr}</code> held for {bt.For}.</p>
          {bt.Firings.length > 0 && (
            <div className="scroll al-fire">
              <table className="st-tbl fixed st-1l">
                <colgroup><col style={{ width: "38%" }} /><col /><col /><col style={{ width: "12%" }} /><col style={{ width: "12%" }} /></colgroup>
                <thead><tr><th>Object</th><th>Fired</th><th>Until</th><th className="n">Lasted</th><th className="n">Worst</th></tr></thead>
                <tbody>
                  {bt.Firings.map((f, i) => (
                    <tr key={i}>
                      <td title={f.DefChange ?? JSON.stringify(f.Labels)}>{f.Link ? <Link to={f.Link}>{labelText(f.Labels)}</Link> : labelText(f.Labels)}{f.DefChange && <span className="tag info">not counted: definition changed</span>}</td>
                      <td>{fmtDateTime(f.Start * 1000)}</td>
                      <td>{fmtDateTime(f.End * 1000)}</td>
                      <td className="n">{dur(Math.max(0, f.End - f.Start))}</td>
                      <td className="n">{f.Peak.toFixed(f.Peak >= 100 ? 0 : 1)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {bt.Truncate && <p className="note al-pad">The first 100 firings are listed.</p>}
          {(bt.DefChanged ?? 0) > 0 && <p className="note al-pad">{num(bt.DefChanged!)} more started at a step from a new definition at an upgrade and are not counted (<Link to="/defchanges">Definition changes</Link>).</p>}
        </section>
      )}
      <section className="pn">
        <div className="ph">
          <h2>Rule to copy</h2>
          <div className="tools">
            <div className="seg sm" role="group" aria-label="Format">
              <button type="button" aria-pressed={fmt === "grafana"} onClick={() => setFmt("grafana")}>Grafana</button>
              <button type="button" aria-pressed={fmt === "prom"} onClick={() => setFmt("prom")}>Prometheus / vmalert</button>
            </div>
            <Copy text={fmt === "grafana" ? a.Grafana : a.Prom} />
          </div>
        </div>
        <pre className="al-yaml">{fmt === "grafana" ? a.Grafana : a.Prom}</pre>
        <p className="note al-pad">Same shape as SANset's Grafana pack (deploy/grafana/alerts). SANset writes nothing to Grafana: add it to your provisioning files.</p>
      </section>
    </>
  );
}

function NoiseReview() {
  const st = useQuery({
    queryKey: ["alert-noise"], queryFn: ({ signal }) => api<NoiseState>("/api/alerts/noise", signal),
    refetchInterval: (q) => (q.state.data?.Running ? 2000 : false),
  });
  const run = useMutation({ mutationFn: () => postJSON<NoiseState>("/api/alerts/noise", {}), onSuccess: () => st.refetch() });
  const s = st.data;
  const bad = (s?.Rules ?? []).filter((r) => r.Verdict === "noisy" || r.Verdict === "never" || r.Verdict === "error");
  return (
    <section className="pn">
      <div className="ph">
        <h2>Noise review of SANset's Grafana rules{s?.At && <span className="count">{fmtDateTime(s.At)}</span>}</h2>
        <button type="button" className="btn xs" disabled={s?.Running || run.isPending} onClick={() => run.mutate()}>{s?.Running ? `Replaying ${s.Done} of ${s.Total}…` : s?.At ? "Run again" : "Run review"}</button>
      </div>
      {run.isError && <ErrLine onRetry={() => run.mutate()}>Could not run the review: {run.error.message}</ErrLine>}
      {!s?.Rules.length ? (
        <p className="note al-noise">Not run yet. Replays every rule in SANset's Grafana pack over 30 days and lists the ones that fire more than once a day (noisy) or never. Takes a minute or two; nothing changes in Grafana.</p>
      ) : (
        <div className="scroll">
          <table className="st-tbl fixed st-1l">
            <colgroup><col style={{ width: "34%" }} /><col /><col style={{ width: "12%" }} /><col style={{ width: "12%" }} /><col style={{ width: "16%" }} /></colgroup>
            <thead><tr><th>Rule</th><th>Group</th><th className="n">Fired</th><th className="n">A day</th><th>Verdict</th></tr></thead>
            <tbody>
              {(bad.length && !s.Running ? [...bad, ...s.Rules.filter((r) => !bad.includes(r))] : s.Rules).map((r) => (
                <tr key={r.Name}>
                  <td title={r.Expr}><b>{r.Name}</b><span className="sub">{r.Severity}{r.For && r.For !== "0m" ? `, for ${r.For}` : ""}</span></td>
                  <td>{r.Group}</td>
                  <td className="n">{r.Error ? "–" : num(r.Fired)}</td>
                  <td className="n">{r.Error ? "–" : r.PerDay.toFixed(1)}</td>
                  <td title={r.Error}><span className={`tag ${verdictTag[r.Verdict]?.[0] ?? ""}`}>{verdictTag[r.Verdict]?.[1] ?? r.Verdict}</span></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** Alert drafts: a sentence or a form becomes a rule, replayed over 30 days, ready to copy into Grafana. */
export function AlertsPage() {
  const info = useQuery({ queryKey: ["alerts"], queryFn: ({ signal }) => api<AlertsInfo>("/api/alerts", signal), staleTime: Infinity });
  const [sentence, setSentence] = useState("");
  const [tpl, setTpl] = useState("");
  const [value, setValue] = useState("");
  const [forDur, setFor] = useState("15m");
  const [lbl, setLbl] = useState("");
  const [lval, setLval] = useState("");
  const draft = useMutation({ mutationFn: (body: unknown) => postJSON<DraftAnswer>("/api/alerts/draft", body) });
  const t = info.data?.Templates.find((x) => x.Key === tpl);
  // /alerts?sentence=... (Replay on Settings, AI activity) drafts that sentence once on arrival.
  const [sp, setSp] = useSearchParams();
  const replayed = useRef(false);
  useEffect(() => {
    const pre = sp.get("sentence")?.trim();
    if (!pre || replayed.current) return;
    replayed.current = true;
    setSp({}, { replace: true });
    setSentence(pre);
    draft.mutate({ Sentence: pre });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sp]);
  useEffect(() => { if (t) { setValue(String(t.Value)); setLbl(""); setLval(""); } }, [t]);
  if (info.isError) return <Failed error={info.error} onRetry={() => info.refetch()} />;
  const model = info.data?.Model;
  return (
    <>
      <div className="st-head"><div><h1>Alert drafts<small title={model ? "The on-site AI model turns your sentence into a rule." : "No AI model is set: SANset reads the sentence with its own rules. Settings > AI sets a model."}>{model ? `drafts by ${model}` : "built-in drafts"}</small></h1><Purpose /></div></div>
      <section className="pn">
        <div className="pb">
          <form className="ask-form al-form" onSubmit={(e) => { e.preventDefault(); if (sentence.trim()) draft.mutate({ Sentence: sentence }); }}>
            <label htmlFor="al-s" className="sr-only">The alert in plain words</label>
            <input id="al-s" value={sentence} onChange={(e) => setSentence(e.target.value)} maxLength={500} placeholder="e.g. storage group write latency over 5 ms for 15 minutes" autoComplete="off" />
            <button type="submit" className="btn primary" disabled={draft.isPending || !sentence.trim()}>Draft</button>
          </form>
          <div className="ask-sugg al-sugg">{info.isPending && <span className="note">Loading examples…</span>}
            {(info.data?.Examples ?? []).map((x) => <button key={x} type="button" className="ask-chip" onClick={() => { setSentence(x); draft.mutate({ Sentence: x }); }}>{x}</button>)}
          </div>
          <form className="al-row" onSubmit={(e) => { e.preventDefault(); if (tpl) draft.mutate({ Template: tpl, Value: Number(value), For: forDur, Match: lbl && lval ? { [lbl]: lval } : {} }); }}>
            <span className="note">Or pick:</span>
            <select className="sel" aria-label="Metric" value={tpl} onChange={(e) => setTpl(e.target.value)}>
              <option value="">Metric…</option>
              {(info.data?.Templates ?? []).map((x) => <option key={x.Key} value={x.Key}>{x.Label}</option>)}
            </select>
            {t && <>
              <span className="note">{t.Op === ">" ? "over" : "under"}</span>
              <input className="inp al-num" type="number" step="any" aria-label="Threshold" value={value} onChange={(e) => setValue(e.target.value)} />
              <span className="note">{t.Unit}, for</span>
              <input className="inp al-num" aria-label="For" value={forDur} onChange={(e) => setFor(e.target.value)} />
              <select className="sel" aria-label="Only where" value={lbl} onChange={(e) => setLbl(e.target.value)}>
                <option value="">Everywhere</option>
                {t.Labels.map((l) => <option key={l} value={l}>Only {l} =</option>)}
              </select>
              {lbl && <input className="inp" aria-label={`${lbl} value`} value={lval} onChange={(e) => setLval(e.target.value)} placeholder={lbl} />}
            </>}
            <button type="submit" className="btn xs" disabled={!tpl || draft.isPending}>Draft</button>
          </form>
          {draft.isPending && <p className="note" role="status">Drafting and replaying 30 days…</p>}
          {draft.isError && <ErrLine onRetry={() => draft.mutate(draft.variables)}>Could not draft: {draft.error.message}</ErrLine>}
        </div>
      </section>
      {draft.data && !draft.isPending && <Result a={draft.data} busy={draft.isPending} onRetest={(d) => draft.mutate({ Draft: d })} />}
      <NoiseReview />
    </>
  );
}
