import "./fabric.css";
import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, changeRefLink, enc, num, postJSON, type Rollout, type RolloutMember, type RolloutScore, type RolloutsResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { when } from "../components/ChangeList";
import { ratio } from "../format";

const verdictTag: Record<Rollout["Verdict"], [string, string]> = { stop: ["crit", "Stop"], watch: ["warn", "Watch"], fine: ["ok", "Looks fine"] };
const verdictHelp: Record<Rollout["Verdict"], string> = {
  stop: "Pause the rollout: the new version brings clearly more faults than the old one",
  watch: "Keep going with care: faults are up a little, or it is too early to tell",
  fine: "No fault rate is up on the new version",
};

// The API reason repeats the verdict ("stop: …") that the tag already shows and writes ratios "6.2x":
// drop the prefix, start with a capital and write ratios like the rest of the UI (×6.2).
function reasonText(s: string): string {
  const t = s.replace(/^(stop|watch|looks fine):\s*/i, "").replace(/\b(\d+(?:\.\d+)?)x\b/g, "×$1");
  return t.charAt(0).toUpperCase() + t.slice(1);
}

function hours(h: number): string {
  if (h < 1) return "under an hour";
  return h < 48 ? `${Math.round(h)} h` : `${Math.round(h / 24)} days`;
}

function fmtN(x: number): string {
  return x >= 10 || Number.isInteger(x) ? num(Math.round(x)) : x.toFixed(1);
}

function pText(p: number): string {
  if (p >= 0.995) return "–";
  return p < 0.001 ? "< 0.001" : p.toFixed(3);
}

function ScoreRow({ s, noun }: { s: RolloutScore; noun: string }) {
  if (!s.Measured) {
    return <tr><td>{s.Label}</td><td colSpan={5} className="note">{s.Note}</td></tr>;
  }
  const [cls, label] = verdictTag[s.Verdict];
  return (
    <tr className={s.Verdict === "stop" ? "hot" : undefined}>
      <td>{s.Label}</td>
      <td title={`${num(Math.round(s.NewHours))} ${noun}-hours on the new version; ${s.NewObjects} ${noun} had at least one`}>{s.Votes ? <b>{num(s.Votes)}</b> : 0}</td>
      <td>{fmtN(s.Expected)}</td>
      <td title={`${num(Math.round(s.OldHours))} ${noun}-hours on the old version; ${s.OldObjects} ${noun} had at least one`}>{num(s.Vetoes)}</td>
      <td>{s.Votes ? ratio(s.Ratio) : "–"}</td>
      <td>{pText(s.P)}</td>
      <td>{s.Verdict === "fine" ? <span className="note">fine</span> : <span className={`tag ${cls}`}>{label}</span>}</td>
    </tr>
  );
}

function Members({ title, rows, more, upgraded }: { title: string; rows: RolloutMember[]; more: number; upgraded: boolean }) {
  if (!rows.length) return null;
  return (
    <details className="ro-members">
      <summary>{title} ({num(rows.length + more)})</summary>
      <table className="fixed cg-tbl">
        <thead><tr><th>Name</th><th>Where</th>{upgraded && <th>Changed</th>}<th>Faults counted</th></tr></thead>
        <tbody>
          {rows.map((m) => {
            const to = changeRefLink(m.Ref);
            return (
              <tr key={m.Ref}>
                <td>{to ? <Link to={to}>{m.Name}</Link> : m.Name}</td>
                <td className="note">{m.Place}</td>
                {upgraded && <td>{when(m.At)}</td>}
                <td>{m.Faults ? <b>{num(m.Faults)}</b> : <span className="note">0</span>}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {more > 0 && <p className="note">and {num(more)} more</p>}
    </details>
  );
}

function Note({ id }: { id: string }) {
  const [note, setNote] = useState<{ Note: string; By: string } | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const write = () => {
    setBusy(true);
    setErr("");
    postJSON<{ Note: string; By: string }>("/api/rollouts/note", { ID: id })
      .then(setNote, (e: Error) => setErr(e.message))
      .finally(() => setBusy(false));
  };
  return (
    <div className="ro-note">
      {!note && <button className="btn sm" onClick={write} disabled={busy}>{busy ? "Writing…" : "Write a stop/continue note"}</button>}
      {err && <p className="note warn">{err}</p>}
      {note && <><pre>{note.Note}</pre><p className="note">Written by {note.By}{note.By !== "SANset" ? " from SANset's numbers" : ""}.</p></>}
    </div>
  );
}

function RolloutCard({ r, open }: { r: Rollout; open: boolean }) {
  const [cls, label] = verdictTag[r.Verdict];
  const pct = r.Total ? (r.Upgraded / r.Total) * 100 : 0;
  const scores = r.Scores ?? [];
  // A rollout that looks fine folds its fault table, so the next rollout shows on the first screen.
  const table = (
    <table className="fixed cg-tbl ro-scores">
      <thead><tr><th>Fault</th><th title="Faults on upgraded objects after their change (votes)">After the change</th><th title="What the old version's rate predicts for the same hours">Expected</th><th title="Faults on objects on the old version in the same window (vetoes)">Old version</th><th title="After the change ÷ Expected">Ratio</th><th title="Chance of this many or more if the version changed nothing (binomial). Small means the rise is real.">p</th><th /></tr></thead>
      <tbody>{scores.map((s) => <ScoreRow key={s.Kind} s={s} noun={r.Noun} />)}</tbody>
    </table>
  );
  return (
    <section className={`pn cg-sec fadein ro-card${open ? " ro-open" : ""}`} aria-label={`${r.Component} ${r.From} to ${r.To}`} id={`ro-${r.ID}`}>
      <div className="ph">
        <h2>{r.Component} {r.From} → {r.To}{r.Downgrade && <span className="note"> (downgrade)</span>}<span className="count">{num(r.Upgraded)} of {num(r.Total)} {r.Noun}</span></h2>
        <span className={`tag ${cls}`} title={verdictHelp[r.Verdict]}>{label}</span>
      </div>
      <div className="ro-body">
        <div className="bar ro-bar" role="img" aria-label={`${Math.round(pct)}% done`}><span style={{ width: `${pct}%`, background: "var(--ink)" }} /></div>
        <p className="ro-reason">{reasonText(r.Reason)}.{r.Verdict === "stop" && <span className="note"> Pause the rollout until this is explained.</span>}</p>
        <p className="note">First change seen {when(r.Started)} ({hours(r.Hours)} ago), last {when(r.Last)}. <Link to={`/history?kind=version&since=90d&q=${enc(`${r.Component} ${r.From} → ${r.To}`)}`}>Each change</Link></p>
        {scores.length > 0 && (r.Verdict === "fine" && !open ? (
          <details className="ro-members"><summary>Fault counts ({num(scores.length)}, all fine)</summary>{table}</details>
        ) : table)}
        <Note id={r.ID} />
        <Members title={`On ${r.To}`} rows={r.Members ?? []} more={r.MembersMore} upgraded />
        <Members title={`Still on ${r.From}`} rows={r.Pending ?? []} more={r.PendMore} upgraded={false} />
      </div>
    </section>
  );
}

// Rollouts: version changes grouped by component and from -> to, with a
// vote/veto comparison of fault rates on each side (Microsoft's Gandalf method).
export function RolloutsPage() {
  const [sp] = useSearchParams();
  const id = sp.get("id") ?? "";
  const q = useQuery({ queryKey: ["rollouts"], queryFn: ({ signal }) => api<RolloutsResp>("/api/rollouts", signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="rollouts" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const list = id ? [...d.Rollouts.filter((r) => r.ID === id), ...d.Rollouts.filter((r) => r.ID !== id)] : d.Rollouts;
  const missing = Object.entries(d.Measured).filter(([, why]) => why && !why.startsWith("not collected"));
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Rollouts<small>{d.Rollouts.length ? `${num(d.Rollouts.length)} rollout${d.Rollouts.length > 1 ? "s" : ""}${d.Stops ? `, ${d.Stops} to stop` : ""}` : "none seen yet"}</small></h1><Purpose everySite /></div>
      </div>
      <details className="fz-how">
        <summary>How to read it</summary>
        <ul className="fz-expl">
          <li>A rollout is one component (ESXi, HBA driver, NX-OS, PowerMaxOS, PowerFlex, UCS) moving from one version to another, as the version history saw it.</li>
          <li><b>After the change</b>: faults on objects once they run the new version. <b>Old version</b>: faults on objects still on the old one in the same days, and on upgraded ones before their change. A fault seen on both sides is not the version's fault.</li>
          <li>Faults in the hour after each change (the reboot itself) are not counted. One object counts at most 4 faults a day.</li>
          <li><b>Stop</b> (pause the rollout): at least ×2 the old rate, 5 faults, p below 0.01, 3 objects and 6 hours in. <b>Watch</b>: ×1.5, 3 faults, p below 0.05, or too early to tell.</li>
        </ul>
      </details>
      {d.Errors?.length ? <p className="note warn">Some fault counts are missing: {d.Errors.join("; ")}</p> : null}
      {missing.length > 0 && <p className="note">Not counted: {missing.map(([k, why]) => `${d.Labels[k] ?? k} (${why})`).join(", ")}.</p>}
      {!d.Rollouts.length && (
        <section className="pn cg-empty">
          <p>{d.Versions ? `SANset knows the version of ${num(d.Versions)} objects and has seen no change yet.` : "No versions known yet."} A rollout shows here once objects change version between two inventory reads.</p>
        </section>
      )}
      {list.map((r) => <RolloutCard key={r.ID} r={r} open={r.ID === id} />)}
    </div>
  );
}
