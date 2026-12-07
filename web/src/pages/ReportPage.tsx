import "./report.css";
import { useEffect } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, num, qs, type Report, type ReportCount, type ReportSection } from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { pageFor } from "../components/pages";

function countText(c: ReportCount) {
  if (c.Unit) return `${c.N >= 100 ? num(Math.round(c.N)) : c.N.toFixed(1)} ${c.Unit}`;
  return num(c.N);
}

function Section({ s }: { s: ReportSection }) {
  return (
    <section className="pn rp-sec" aria-label={s.Title}>
      <div className="ph">
        <h2>{s.Title}</h2>
        <Link className="rp-link rp-noprint" to={s.Link}>Open {pageFor(s.Link.split("?")[0])?.label ?? "page"}</Link>
      </div>
      <div className="rp-body">
        {/* The counts say the same as the summary sentence, in less space: show one, not both. */}
        {(s.OnlyToday || !(s.Counts?.length)) && <p className={s.OnlyToday ? "note" : "rp-sum"}>{s.Summary}</p>}
        {!s.OnlyToday && (s.Counts?.length ?? 0) > 0 && (
          <ul className="rp-counts">
            {s.Counts!.map((c) => (
              <li key={c.Label} className={c.N > 0 ? c.Level : "ok"}><b>{countText(c)}</b> {c.Label}</li>
            ))}
          </ul>
        )}
        {(s.Tables ?? []).map((t) => (
          <div key={t.Title} className="rp-tbl">
            <h3>{t.Title}<small>{t.Total > (t.Rows?.length ?? 0) ? `top ${t.Rows?.length ?? 0} of ${num(t.Total)}` : num(t.Total)}</small></h3>
            <table>
              <thead><tr>{t.Cols.map((c, i) => <th key={i}>{c}</th>)}</tr></thead>
              <tbody>
                {(t.Rows ?? []).map((r, i) => (
                  <tr key={i}>
                    {r.map((v, j) => (
                      <td key={j} className={j === 0 && /^(crit|warn)/.test(v) ? `rp-sev ${v.split(" ")[0]}` : undefined}>
                        {j === 0 && t.Links?.[i] ? <Link to={t.Links[i]}>{v}</Link> : v}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ))}
        {s.Note && <p className="note rp-note">{s.Note}</p>}
      </div>
    </section>
  );
}

// Daily health and capacity report: one printable page (A4). Print to PDF from the browser.
export function ReportPage() {
  const [{ date }, set] = useUrlState({ date: "" });
  const q = useQuery({ queryKey: ["report", date], queryFn: ({ signal }) => api<Report>(`/api/report${qs({ date })}`, signal), staleTime: 300_000 });
  useEffect(() => {
    document.body.classList.add("print-report");
    return () => document.body.classList.remove("print-report");
  }, []);
  const today = new Date().toLocaleDateString("sv-SE"); // YYYY-MM-DD, local
  if (q.isPending) return <Loading what="the daily report" />;
  if (q.isError) return <Failed error={q.error} />;
  const r = q.data;
  const fresh = r.FreshNote
    ? r.FreshNote
    : r.Stale.length
      ? `${num(r.Fresh)} sources fresh, ${r.Stale.length} stale: ${r.Stale.join(", ")}`
      : r.Fresh ? `All ${num(r.Fresh)} sources fresh` : "No source has reported yet";
  return (
    <div className="rp">
      <div className="st-head rp-head">
        <div>
          <h1>Daily report<small>{r.Today ? `last 24 hours, ${new Date(r.To).toLocaleString(undefined, { day: "numeric", month: "short", year: "numeric", hour: "2-digit", minute: "2-digit" })}` : r.Date}</small></h1>
          <Purpose />
        </div>
        <div className="st-act rp-noprint">
          <input type="date" aria-label="Day" max={today} value={date || today} onChange={(e) => set({ date: e.target.value === today ? "" : e.target.value })} />
          <a className="btn sm" href={`/api/report${qs({ date, format: "md" })}`} target="_blank" rel="noreferrer" title="The same report as Markdown text, to paste in a ticket or mail">Markdown</a>
          <button type="button" className="btn sm" onClick={() => window.print()} title="Print, or save as PDF">Print</button>
        </div>
      </div>
      <section className="pn rp-sec rp-headline" aria-label="Headline">
        <div className="rp-body">
          <p className={r.Stale.length ? "rp-stale" : "rp-sum"}>{fresh}.</p>
          <p className="rp-sum">{r.Problems ? `${r.Problems} kind${r.Problems > 1 ? "s" : ""} of problem open.` : "Nothing open."}</p>
          <ul className="rp-counts">
            {r.Headline.map((c) => <li key={c.Label} className={c.N > 0 ? c.Level : "ok"}><b>{countText(c)}</b> {c.Label}</li>)}
          </ul>
          {!r.Today && <p className="note">A past day shows slow storage, new check findings and changes. The rest is today only.</p>}
        </div>
      </section>
      {r.Sections.map((s) => <Section key={s.ID} s={s} />)}
      <p className="note rp-foot">SANset, read-only. Built {new Date(r.At).toLocaleString()}{r.BuiltAt ? `, topology from ${new Date(r.BuiltAt).toLocaleString()}` : ""}. Slow = write latency at least {r.SlowMs} ms and {r.SlowRatio}x its 4-week normal.</p>
    </div>
  );
}
