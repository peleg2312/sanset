import "./storage.css";
import "./tuner.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, fmtDateTime, num, postJSON, type TunerRule, type TunerState } from "../api";
import { Purpose } from "../components/Purpose";
import { ErrLine, Failed, LoadingRows } from "../components/Status";

const statusTag: Record<TunerRule["Status"], [string, string]> = {
  proposal: ["warn", "Proposal"], rejected: ["info", "Rejected"], never: ["ok", "Never fired"], "few-verdicts": ["info", "Too few verdicts"],
  "no-confirmed": ["info", "No confirmed case"], "no-noise": ["ok", "No noise"], "no-change": ["ok", "Keep"], error: ["crit", "Could not replay"],
};

const val = (v: number, unit: string) => `${v}${unit === "%" ? " %" : ` ${unit}`}`;
const dur = (s: number) => (s >= 3600 ? `${(s / 3600).toFixed(1)} h` : `${Math.max(5, Math.round(s / 60) + 5)} min`);

function Backtest({ r }: { r: TunerRule }) {
  const rows = [{ ...r.Now, KeepsAll: true, today: true }, ...r.Grid.map((g) => ({ ...g, today: false }))];
  return (
    <div className="scroll">
      <table className="st-tbl fixed st-1l tu-grid">
        <colgroup><col style={{ width: "22%" }} /><col /><col /><col /><col /><col style={{ width: "26%" }} /></colgroup>
        <thead><tr><th>At</th><th className="n">Fires</th><th className="n">Noise</th><th className="n">Nothing said</th><th className="n">Objects</th><th>Confirmed incidents caught</th></tr></thead>
        <tbody>
          {rows.map((g) => (
            <tr key={(g.today ? "t" : "") + g.Value} className={g.Value === r.Proposed && !g.today ? "sel" : undefined}>
              <td>{val(g.Value, r.Unit)}{g.today ? <span className="sub">today</span> : g.Value === r.Proposed ? <span className="sub">proposed</span> : null}</td>
              <td className="n">{num(g.Fires)}</td>
              <td className="n">{num(g.Noise)}</td>
              <td className="n">{num(g.Unknown)}</td>
              <td className="n">{num(g.Objects)}</td>
              <td className={g.KeepsAll ? undefined : "tu-lost"}>{g.Cases} of {r.Now.Cases}{g.KeepsAll ? "" : " (misses one: never proposed)"}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function Decide({ r, canEdit, why }: { r: TunerRule; canEdit: boolean; why?: string }) {
  const qc = useQueryClient();
  const [note, setNote] = useState("");
  const act = useMutation({
    mutationFn: (action: "accept" | "reject") => postJSON<TunerState>(`/api/tuner/${action}`, { Rule: r.Rule, Value: r.Proposed, From: r.Current, Note: note }),
    onSuccess: (d) => { qc.setQueryData(["tuner"], d); setNote(""); },
  });
  if (r.Proposed === undefined) return null;
  return (
    <div className="tu-decide">
      <b>{val(r.Current, r.Unit)} → {val(r.Proposed, r.Unit)}</b>
      {r.Decision && <span className="note">Rejected by {r.Decision.by ?? "someone"}{r.Decision.at ? ` on ${fmtDateTime(r.Decision.at)}` : ""}{r.Decision.note ? `: ${r.Decision.note}` : ""}</span>}
      {canEdit ? (
        <>
          <input className="inp" aria-label="Note (optional)" placeholder="Note (optional)" value={note} maxLength={300} onChange={(e) => setNote(e.target.value)} />
          <button type="button" className="btn xs primary" disabled={act.isPending} onClick={() => act.mutate("accept")}>Accept</button>
          {r.Status !== "rejected" && <button type="button" className="btn xs" disabled={act.isPending} onClick={() => act.mutate("reject")}>Reject</button>}
        </>
      ) : <span className="note">{why ?? "Only admins can accept or reject."}</span>}
      {act.isError && <ErrLine inline onRetry={() => act.mutate(act.variables!)}>Could not save: {act.error.message}</ErrLine>}
    </div>
  );
}

function RulePanel({ r, s }: { r: TunerRule; s: TunerState }) {
  const [open, setOpen] = useState(false);
  const [tag, label] = statusTag[r.Status] ?? ["", r.Status];
  const has = r.Now.Fires > 0;
  return (
    <section className="pn tu-rule">
      <div className="ph">
        <h2>{r.Label}<span className="count">{r.Rule} = {val(r.Current, r.Unit)}</span></h2>
        <span className={`tag ${tag}`}>{label}</span>
      </div>
      <div className="pb">
        <p className="note">{r.What}</p>
        <p>{r.Why}</p>
        {(r.Status === "proposal" || r.Status === "rejected") && <Decide r={r} canEdit={s.CanEdit} why={s.Why} />}
      </div>
      {has && r.Grid.length > 0 && <Backtest r={r} />}
      {r.Cases.length > 0 && (
        <div className="pb">
          <h3 className="tu-h3">Confirmed incidents</h3>
          <ul className="tu-cases">
            {r.Cases.map((c) => (
              <li key={c.ID}>
                <Link to={`/incidents/${encodeURIComponent(c.ID)}`}>{c.ID}</Link> worst {val(c.Peak, r.Unit)}
                {r.Proposed !== undefined && <span className={`tag ${c.Caught ? "ok" : "crit"}`}>{c.Caught ? "still caught" : "missed"}</span>}
                <span className="sub">{c.Why}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {has && r.Firings.length > 0 && (
        <div className="pb">
          <button type="button" className="btn xs" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide" : "Show"} the newest {r.Firings.length} firings</button>
        </div>
      )}
      {open && (
        <div className="scroll al-fire">
          <table className="st-tbl fixed st-1l">
            <colgroup><col style={{ width: "22%" }} /><col style={{ width: "16%" }} /><col style={{ width: "9%" }} /><col style={{ width: "9%" }} /><col /><col style={{ width: "12%" }} /></colgroup>
            <thead><tr><th>Object</th><th>Fired</th><th className="n">Lasted</th><th className="n">Worst</th><th>What people said</th><th>At proposed</th></tr></thead>
            <tbody>
              {r.Firings.map((f, i) => (
                <tr key={i}>
                  <td>{f.Link ? <Link to={f.Link}>{f.Object}</Link> : f.Object}</td>
                  <td>{fmtDateTime(f.Start * 1000)}</td>
                  <td className="n">{dur(f.End - f.Start)}</td>
                  <td className="n">{f.Peak}</td>
                  <td title={f.Why}>{f.Verdict === "noise" ? <span className="tag info">noise</span> : f.Verdict === "real" ? <span className="tag crit">confirmed</span> : <span className="note">nothing</span>} {f.Why && <span className="sub">{f.Why}</span>}</td>
                  <td>{r.Proposed === undefined ? "–" : f.StillFires ? "fires" : "quiet"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** Tune rules: thresholds the team keeps snoozing, with a backtested value that still catches every confirmed incident. */
export function TunerPage() {
  const q = useQuery({
    queryKey: ["tuner"], queryFn: ({ signal }) => api<TunerState>("/api/tuner", signal),
    refetchInterval: (x) => (x.state.data?.Running || !x.state.data?.At ? 2000 : false),
  });
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const s = q.data;
  return (
    <>
      <div className="st-head"><div><h1>Tune rules{s?.At && <small>replayed {fmtDateTime(s.At)}</small>}</h1><Purpose /></div></div>
      <section className="pn tu-intro">
        <div className="pb">
          <p className="note">
            Each threshold is replayed over the last {s?.Days ?? 30} days of stored history at 5-minute steps, as SANset judges it. A firing someone
            snoozed or acknowledged as expected counts as <b>noise</b>; one on an incident closed out as real or fixed is <b>confirmed</b>.
            SANset proposes the smallest change that drops the most noise and still catches every confirmed incident, and only with
            at least {s?.MinVerdicts ?? 5} verdicts and {s?.MinConfirmed ?? 1} confirmed {s?.MinConfirmed === 1 ? "incident" : "incidents"}.
            Accept writes the threshold to Settings (with history); reject is remembered.
          </p>
          {s?.Note && <p className="note">{s.Note}</p>}
          {s?.Running && <p className="note" role="status">Replaying 30 days…</p>}
        </div>
      </section>
      {!s || (!s.At && s.Rules.length === 0) ? <LoadingRows what="rule replays" /> : s.Rules.map((r) => <RulePanel key={r.Rule} r={r} s={s} />)}
      {s && s.Decisions.length > 0 && (
        <section className="pn">
          <div className="ph"><h2>Decisions<span className="count">{num(s.Decisions.length)}</span></h2></div>
          <div className="scroll">
            <table className="st-tbl fixed st-1l">
              <thead><tr><th>When</th><th>Who</th><th>Rule</th><th>Change</th><th>Note</th></tr></thead>
              <tbody>
                {s.Decisions.map((d, i) => (
                  <tr key={i}>
                    <td>{d.at ? fmtDateTime(d.at) : ""}</td>
                    <td>{d.by}</td>
                    <td>{d.rule}</td>
                    <td><span className={`tag ${d.action === "accepted" ? "ok" : "info"}`}>{d.action}</span> {d.from} → {d.value}</td>
                    <td>{d.note}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </>
  );
}
