import "./report.css";
import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, browserTimeZone, fmtDateTime, localDate, num, qs, type Report, type ReportCount, type ReportSection, type ReportTable } from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { pageFor } from "../components/pages";

function countText(c: ReportCount) {
  if (c.Text) return c.Text; // "500+", "unknown" (its source is down)
  if (c.Unit === "GB" && c.N >= 1024) return `${(c.N / 1024).toFixed(1)} TB`;
  if (c.Unit) return `${c.N >= 100 ? num(Math.round(c.N)) : c.N.toFixed(1)} ${c.Unit}`;
  return num(c.N);
}

// "Storage groups slow now" reads "9 storage groups slow now"; acronyms (VMs, SRDF) keep their case.
// One of a kind reads singular: "1 link spreading congestion", not "1 links".
const one: Record<string, string> = { links: "link", ports: "port", pools: "pool", changes: "change", findings: "finding", checks: "check", VMs: "VM", groups: "group", culprits: "culprit", warnings: "warning", pairs: "pair", relationships: "relationship", objects: "object", volumes: "volume" };
function label(s: string, n = 2) {
  if (words[s]) return words[s];
  // "Storage groups" reads "storage groups"; brand names (PowerFlex, NetApp) keep their capitals.
  const t = /^[A-Z][a-z]+\b/.test(s) && !/^[A-Z][a-z]+[A-Z]/.test(s) ? s[0].toLowerCase() + s.slice(1) : s;
  return n === 1 ? t.replace(/\b(links|ports|pools|changes|findings|checks|VMs|groups|culprits|warnings|pairs|relationships|objects|volumes)\b/, (w) => one[w]) : t;
}

// A count to look at: not zero, or not known because its source is down.
const open = (c: ReportCount) => c.N > 0 || c.Level === "unknown";

function Counts({ cs }: { cs: ReportCount[] }) {
  return (
    <ul className="dr-counts">
      {/* Non-zero first: the eye lands on what is open; zeros stay as reassurance at the end. */}
      {[...cs].sort((a, b) => Number(open(b)) - Number(open(a))).map((c) => <li key={c.Label} className={c.Level === "unknown" ? "warn" : c.N > 0 ? c.Level : "zero"}><b>{countText(c)}</b> {label(c.Label, c.N)}</li>)}
    </ul>
  );
}

// Numbers, latencies, percentages, sizes and dates sit right-aligned in their column.
// Array serials (000197900412) are names, not numbers: they stay left.
const serial = /^\d{9,}$/;
const numeric = /^[-+−]?[\d.,]+\s?(ms|%|TB|GB|MB|days?|dB|dBm|x|×[\d.]+)?$/;
const isNum = (v: string) => !serial.test(v) && numeric.test(v);

// Platform and kind tokens as storage people write them.
const words: Record<string, string> = { powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp", srdf: "SRDF", snapmirror: "SnapMirror", rdm: "RDM" };

// Display text for one cell: short array names (full PowerMax serials), 15,699 not 15699, PowerMax not powermax.
function cell(v: string, numCol = false): string {
  if (serial.test(v)) return arrayLabel(v);
  if (numCol && /^\d{4,}$/.test(v)) return num(Number(v));
  if (words[v]) return words[v];
  return v.replace(/\bpowermax (\d{9,})\b/gi, (_, a: string) => arrayLabel(a));
}
// Short cells (dates, kinds, names) never break mid-word; long unbroken ids (NAA, WWN lists) may.
const sevWord: Record<string, string> = { crit: "Critical", warn: "Warning" };
const cellClass = (v: string) => (v.length <= 18 ? "nw" : /\S{26,}/.test(v) ? "brk" : undefined);
const longText = (t: ReportTable) => (t.Rows ?? []).some((r) => r.some((v) => v.length > 60));
const narrow = (t?: ReportTable) => !!t && t.Cols.length <= 4 && !longText(t);

function Table({ t, half }: { t: ReportTable; half: boolean }) {
  const rows = t.Rows ?? [];
  const right = t.Cols.map((_, j) => rows.length > 0 && rows.every((r) => !r[j] || isNum(r[j])));
  return (
    <div className={`dr-tbl${half ? " half" : ""}`}>
      <h3>{t.Title}<small>{t.Total > rows.length ? `top ${rows.length} of ${num(t.Total)}` : num(t.Total)}</small></h3>
      <table>
        <thead><tr>{t.Cols.map((c, j) => <th key={j} className={right[j] ? "r" : undefined}>{c}</th>)}</tr></thead>
        <tbody>
          {rows.map((r, i) => (
            <tr key={i}>
              {r.map((v, j) => {
                const sev = j === 0 && /^(crit|warn)/.test(v) ? v.split(" ")[0] : "";
                if (sev) {
                  // "crit new": the severity word, then a small NEW mark on the same line (never two stacked words).
                  const isNew = /\bnew\b/.test(v);
                  const body = <>{sevWord[sev]}{isNew && <small className="dr-new">new</small>}</>;
                  return <td key={j} className={`dr-sev ${sev}`}>{t.Links?.[i] ? <Link to={t.Links[i]}>{body}</Link> : body}</td>;
                }
                const text = cell(v, right[j]);
                // Long details keep their full text on screen; on paper they clamp to two lines (full text in the hover title).
                const long = v.length > 90;
                const inner = long ? <span className="dr-clamp">{text}</span> : text;
                return (
                  <td key={j} className={right[j] ? "r" : cellClass(v)} title={serial.test(v) || long ? v : undefined}>
                    {j === 0 && t.Links?.[i] ? <Link to={t.Links[i]}>{inner}</Link> : inner}
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function Section({ s }: { s: ReportSection }) {
  const ts = s.Tables ?? [];
  const counts = !s.OnlyToday && (s.Counts?.length ?? 0) > 0;
  return (
    <section className="dr-sec" aria-label={s.Title}>
      <div className="dr-sh">
        <h2>{s.Title}</h2>
        <Link className="dr-open" to={s.Link} aria-label={`Open ${pageFor(s.Link.split("?")[0])?.label ?? s.Title}`}>Open {pageFor(s.Link.split("?")[0])?.label ?? "page"}<span aria-hidden="true"> →</span></Link>
      </div>
      {/* The summary sentence repeats the counts; show it only when there are no counts. */}
      {counts ? <Counts cs={s.Counts!} /> : <p className={s.OnlyToday ? "note" : "dr-sum"}>{s.Summary}</p>}
      {ts.length > 0 && (
        <div className="dr-tbls">
          {ts.map((t, i) => <Table key={t.Title} t={t} half={narrow(t) && (narrow(ts[i - 1]) || narrow(ts[i + 1]))} />)}
        </div>
      )}
      {s.Note && <p className="note dr-note">{s.Note}</p>}
    </section>
  );
}

// Estate export: the whole estate as an Excel workbook. Fetched, then saved, so it also works in the browser demo.
function EstateExport() {
  const [st, setSt] = useState<{ busy?: boolean; err?: string }>({});
  const run = async () => {
    setSt({ busy: true });
    try {
      const r = await fetch("/api/export/estate.xlsx");
      if (!r.ok) throw new Error((await r.json().catch(() => null))?.Error ?? `HTTP ${r.status}`);
      const url = URL.createObjectURL(await r.blob());
      const a = document.createElement("a");
      a.href = url;
      a.download = `sanset-estate-${new Date().toLocaleDateString("sv-SE")}.xlsx`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 60_000);
      setSt({});
    } catch (e) {
      setSt({ err: (e as Error).message });
    }
  };
  return (
    <button type="button" className="btn sm" onClick={run} disabled={st.busy}
      title={st.err ?? "Every VM, host, LUN, storage group, pool and switch port, and a 30-day performance profile per array, as an Excel workbook (like RVTools or Live Optics). CSV per sheet: /api/export/estate/<sheet>.csv"}>
      {st.busy ? "Exporting…" : st.err ? "Export failed, retry" : "Estate export"}
    </button>
  );
}

// Daily health and capacity report: one printable page (A4). Print to PDF from the browser.
export function ReportPage() {
  const [{ date }, set] = useUrlState({ date: "" });
  // A past day is a calendar day in the browser's time zone (the server runs in UTC).
  const tz = date ? browserTimeZone() || undefined : undefined;
  const q = useQuery({ queryKey: ["report", date], queryFn: ({ signal }) => api<Report>(`/api/report${qs({ date, tz })}`, signal), staleTime: 300_000 });
  useEffect(() => {
    document.body.classList.add("print-report");
    return () => document.body.classList.remove("print-report");
  }, []);
  const today = localDate();
  const head = (sub: string) => (
    <div className="st-head dr-head">
      <div><h1>Daily report{sub && <small>{sub}</small>}</h1><Purpose /></div>
      <div className="st-act dr-noprint">
        <input type="date" aria-label="Day" max={today} value={date || today} onChange={(e) => set({ date: e.target.value === today ? "" : e.target.value })} />
        <a className="btn sm" href={`/api/report${qs({ date, tz, format: "md" })}`} target="_blank" rel="noreferrer" title="The same report as Markdown text, to paste in a ticket or mail">Markdown</a>
        <EstateExport />
        <button type="button" className="btn sm" onClick={() => window.print()} disabled={!q.data} title="Print, or save as PDF">Print</button>
      </div>
    </div>
  );
  if (q.isPending) return <div className="dr">{head("")}<Loading what="the daily report" /></div>;
  if (q.isError) return <div className="dr">{head("")}<Failed error={q.error} onRetry={() => q.refetch()} /></div>;
  const r = q.data;
  const fresh = r.FreshNote
    ? r.FreshNote
    : r.Stale.length
      ? `${num(r.Stale.length)} of ${num(r.Fresh + r.Stale.length)} sources stale: ${r.Stale.join(", ")}`
      : r.Unreported?.length
        ? `${r.Fresh ? `${num(r.Fresh)} sources fresh, ` : ""}${num(r.Unreported.length)} not reported yet: ${r.Unreported.join(", ")}`
        : r.Fresh ? `All ${num(r.Fresh)} sources fresh` : "No source has reported yet";
  return (
    <div className="dr">
      {head(r.Today ? `last 24 h to ${fmtDateTime(r.To)}` : r.Date)}
      <article className="pn dr-doc">
        <section className="dr-sec dr-top" aria-label="Headline">
          <p className="dr-verdict">
            {/* No total here: the header counts problems one way, this list another. The counts below are the answer. */}
            <b className={r.Problems ? "crit" : "ok"}>{r.Problems ? "Open problems" : "Nothing open"}</b>
            <span className={r.Stale.length || r.Unreported?.length ? "dr-stale" : "note"}>{fresh}</span>
          </p>
          <Counts cs={r.Headline} />
          {!r.Today && <p className="note">A past day shows slow storage, new check findings and changes. The rest is today only.</p>}
        </section>
        {r.Sections.map((s) => <Section key={s.ID} s={s} />)}
        {!r.Sections.length && <p className="note">Nothing to report yet: no source that SANset reports on has data. Add vCenters, arrays or switches in Settings, Sources.</p>}
      </article>
      <p className="note dr-foot">
        SANset, read-only. Built {fmtDateTime(r.At)}{r.BuiltAt ? `, topology ${fmtDateTime(r.BuiltAt)}` : ""}. Slow = write latency at least {r.SlowMs} ms and {r.SlowRatio}× its 4-week normal.
      </p>
    </div>
  );
}
