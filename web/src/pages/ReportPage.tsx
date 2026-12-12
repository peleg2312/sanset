import { smooth } from "../base";
import { nameList } from "../namelist";
import "./report.css";
import { useEffect, useState, type MouseEvent } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { objectHref, poolHref } from "../links";
import { api, lists, arrayHref, arrayLabel, browserTimeZone, fmtDate, fmtDateTime, localDate, num, qs, type PeriodReport, type Report, type ReportCount, type ReportSection, type ReportTable } from "../api";
import { Chips } from "../components/Chips";
import { withSite } from "../site";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { pageFor } from "../components/pages";
import { useOpenProblems } from "../components/openProblems";
import { usePresent } from "../components/present";

function countText(c: ReportCount) {
  if (c.Text) return c.Text; // "500+", "unknown" (its source is down)
  if (c.Unit === "GB" && c.N >= 1024) return `${(c.N / 1024).toFixed(1)} TB`;
  if (c.Unit) return `${c.N >= 100 ? num(Math.round(c.N)) : c.N.toFixed(1)} ${c.Unit}`;
  return num(c.N);
}

// The previous period's number (weekly and monthly report), "" when there is none.
function prevText(c: ReportCount) {
  if (c.PrevText) return c.PrevText;
  if (c.Prev == null) return "";
  return countText({ ...c, N: c.Prev, Text: undefined });
}

// "Storage groups slow now" reads "9 storage groups slow now"; acronyms (VMs, SRDF) keep their case.
// One of a kind reads singular: "1 link spreading congestion", not "1 links".
const one: Record<string, string> = { links: "link", ports: "port", pools: "pool", changes: "change", findings: "finding", checks: "check", VMs: "VM", groups: "group", culprits: "culprit", warnings: "warning", pairs: "pair", relationships: "relationship", objects: "object", volumes: "volume" };
function label(s: string, n = 2, unit = "") {
  // "3,832 TB TB with no copy": the unit is already on the number.
  if (unit && s.startsWith(unit + " ")) s = s.slice(unit.length + 1);
  // "1,509 with no copy" names no subject.
  // ("55,165 TB with no copy" keeps its unit: it is not a count of objects.)
  if (s === "with no copy" && !unit) s = n === 1 ? "object with no copy" : "objects with no copy";
  if (chgWord[s]) return chgWord[s][n === 1 ? 1 : 0];
  if (words[s]) return words[s];
  // "Storage groups" reads "storage groups"; brand names (PowerFlex, NetApp) keep their capitals.
  const t = /^[A-Z][a-z]+\b/.test(s) && !/^[A-Z][a-z]+[A-Z]/.test(s) ? s[0].toLowerCase() + s.slice(1) : s;
  return n === 1 ? t.replace(/\b(links|ports|pools|changes|findings|checks|VMs|groups|culprits|warnings|pairs|relationships|objects|volumes)\b/, (w) => one[w]) : t;
}

// What changed kinds as words ("5 ems" reads "5 ONTAP events"), plural and singular.
const chgWord: Record<string, [string, string]> = {
  ems: ["ONTAP events", "ONTAP event"], sg: ["storage group changes", "storage group change"], rdm: ["RDM changes", "RDM change"],
  config: ["switch config changes", "switch config change"], problem: ["problems raised or cleared", "problem raised or cleared"],
  login: ["logins", "login"], masking: ["masking changes", "masking change"], zone: ["zoning changes", "zoning change"],
  port: ["port changes", "port change"], device: ["LUN changes", "LUN change"], datastore: ["datastore changes", "datastore change"],
  vm: ["VM changes", "VM change"], host: ["host changes", "host change"], version: ["version changes", "version change"], source: ["source changes", "source change"],
  portchannel: ["port-channel member changes", "port-channel member change"],
  vcevent: ["vCenter events", "vCenter event"],
};

// Change kinds in a Kind column, short.
const kindCell: Record<string, string> = { ems: "ONTAP event", vcevent: "vCenter event", sg: "storage group", rdm: "RDM", config: "switch config", zone: "zoning", device: "LUN" };

// A count to look at: not zero, or not known because its source is down.
const open = (c: ReportCount) => c.N > 0 || c.Level === "unknown";

// Headline counts jump to the section that explains them (section id from the matching section count).
function Counts({ cs, jump }: { cs: ReportCount[]; jump?: (c: ReportCount) => string }) {
  return (
    <ul className="dr-counts">
      {/* Non-zero first: the eye lands on what is open; zeros stay as reassurance at the end. */}
      {[...cs].sort((a, b) => Number(open(b)) - Number(open(a))).map((c) => {
        const prev = prevText(c);
        const body = <><b>{countText(c)}</b> {label(c.Label, c.N, c.Unit)}{prev && <small className="dr-prev"> (was {prev})</small>}</>;
        const to = jump?.(c);
        return (
          <li key={c.Label} className={c.Level === "unknown" ? "warn" : c.N > 0 ? c.Level : "zero"}>
            {to ? <a className="dr-jump" href={`#${to}`} onClick={(e) => { e.preventDefault(); document.getElementById(to)?.scrollIntoView({ block: "start", behavior: smooth() }); }}>{body}</a> : body}
          </li>
        );
      })}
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
  if (v === "slow-drain") return "slow drain";
  // Pools read "ntap-01 aggr1_01", not "ontap ntap-01 aggr1_01" (the PowerMax form keeps its product name).
  if (/^(ontap|netapp|powerflex) \S+ \S/i.test(v)) return v.replace(/^\S+ /, "");
  // 1,621.3 not 1621.3.
  if (numCol && /^\d{4,}\.\d+$/.test(v)) { const dp = v.split(".")[1].length; return Number(v).toLocaleString("en-US", { minimumFractionDigits: dp, maximumFractionDigits: dp }); }
  return v.replace(/\bpowermax (\d{9,})\b/gi, (_, a: string) => arrayLabel(a));
}
// Short cells (dates, kinds, names) never break mid-word; long unbroken ids (NAA, WWN lists) may.
const sevWord: Record<string, string> = { crit: "Critical", warn: "Warning" };
const cellClass = (v: string) => (v.length <= 18 ? "nw" : /\S{26,}/.test(v) ? "brk" : undefined);
const longText = (t: ReportTable) => (t.Rows ?? []).some((r) => r.some((v) => v.length > 60));
const narrow = (t?: ReportTable) => !!t && t.Cols.length <= 4 && !longText(t);

const enc = encodeURIComponent;
// The API links one cell per row (the first, or the VM or host it names). Every other name links to its own page too:
// arrays, storage groups, hosts, switches, pools and LUNs.
function cellLinks(t: ReportTable, r: string[], i: number): string[] {
  const cols = t.Cols.map((c) => c.toLowerCase());
  const at = (name: string) => cols.indexOf(name);
  const sys = at("array") >= 0 ? at("array") : at("system");
  const out = r.map(() => "");
  r.forEach((v, j) => {
    if (!v || v === "–") return;
    const c = cols[j];
    if ((c === "array" || c === "system") && /^(\d{9,}|[a-z][\w.-]*)$/i.test(v)) out[j] = arrayHref(v);
    else if (c === "storage group" && sys >= 0 && r[sys]) out[j] = objectHref("sg", { array: r[sys], sg: v });
    else if (c === "vcenter · host" && v.includes(" · ")) { const [vc, h] = v.split(" · "); out[j] = `/hosts/${enc(vc)}/${enc(h)}`; }
    else if ((c === "port" || c === "switch") && /^mds-|^[\w-]+ fc\d/i.test(v)) out[j] = `/fabric/${enc(v.split(" ")[0])}`;
    else if (c === "pool") { const m = /^(\S+) (\S+) (.+)$/.exec(v); if (m) out[j] = poolHref(m[1], m[2], m[3]) || `/capacity?pool=${enc(`${m[1].toLowerCase()}/${m[2]}/${m[3]}`)}`; }
    else if (c === "object" && /^naa\.[0-9a-f]+$/i.test(v)) out[j] = `/luns/${enc(v)}`;
  });
  // The API's object link (Setup checks: the host, VM or LUN of the finding) goes on the Object cell.
  const obj = t.ObjectLinks?.[i];
  if (obj && at("object") >= 0) out[at("object")] = obj;
  // The API's row link goes on the cell it names ("esx-r18-02" under Attached), else on the first cell.
  const api = t.Links?.[i];
  if (api) {
    const last = decodeURIComponent(api.split("?")[0].split("/").pop() ?? "");
    const k = r.findIndex((v) => v === last);
    out[k >= 0 ? k : 0] = api;
  }
  return out;
}

function Table({ t, half }: { t: ReportTable; half: boolean }) {
  const rows = t.Rows ?? [];
  const right = t.Cols.map((_, j) => rows.length > 0 && rows.every((r) => !r[j] || isNum(r[j])));
  return (
    <div className={`dr-tbl${half ? " half" : ""}`}>
      <h3>{t.Title}<small>{t.Total > rows.length ? `top ${rows.length} of ${num(t.Total)}` : num(t.Total)}</small></h3>
      <table>
        <thead><tr>{t.Cols.map((c, j) => <th key={j} className={right[j] ? "r" : undefined}>{c}</th>)}</tr></thead>
        <tbody>
          {rows.map((r, i) => {
            const links = cellLinks(t, r, i);
            return (
            <tr key={i}>
              {r.map((v, j) => {
                const sev = j === 0 && /^(crit|warn)/.test(v) ? v.split(" ")[0] : "";
                if (sev) {
                  // "crit new": the severity word, then a small NEW mark on the same line (never two stacked words).
                  const isNew = /\bnew\b/.test(v);
                  const body = <>{sevWord[sev]}{isNew && <small className="dr-new">new</small>}</>;
                  return <td key={j} className={`dr-sev ${sev}`}>{links[j] ? <Link to={links[j]}>{body}</Link> : body}</td>;
                }
                const text = t.Cols[j] === "Kind" && kindCell[v] ? kindCell[v] : cell(v, right[j]);
                // Long details keep their full text on screen; on paper they clamp to two lines (full text in the hover title).
                const long = v.length > 90;
                const inner = long ? <span className="dr-clamp">{text}</span> : text;
                return (
                  <td key={j} className={right[j] ? "r" : cellClass(v)} title={serial.test(v) || long ? v : undefined}>
                    {links[j] ? <Link to={links[j]}>{inner}</Link> : inner}
                  </td>
                );
              })}
            </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

const sameCount = (a: ReportCount, b: ReportCount) => a.Label === b.Label && a.N === b.N;

function Section({ s, headline }: { s: ReportSection; headline: ReportCount[] }) {
  const ts = s.Tables ?? [];
  const counts = !s.OnlyToday && (s.Counts?.length ?? 0) > 0;
  // Counts already in the headline at the top are not repeated here (the headline links down to this section).
  const own = (s.Counts ?? []).filter((c) => !headline.some((h) => sameCount(h, c)));
  const page = pageFor(s.Link.split(/[?#]/)[0])?.label ?? s.Title;
  return (
    <section className="dr-sec" id={`dr-${s.ID}`} aria-label={s.Title}>
      <div className="dr-sh">
        <h2>{s.Title}</h2>
        <Link className="dr-open" to={s.Link} aria-label={`Open ${page}`}>Open {page}<span aria-hidden="true"> →</span></Link>
      </div>
      {/* The summary sentence repeats the counts; show it only when there are no counts. */}
      {/* A section whose counts are all in the headline and that has no table says its sentence instead of nothing ("No changes since …"). */}
      {counts && (own.length > 0 || ts.length > 0) ? own.length > 0 && <Counts cs={own} /> : <p className={s.OnlyToday ? "note" : "dr-sum"}>{s.Summary}</p>}
      {ts.length > 0 && (
        <div className="dr-tbls">
          {ts.map((t, i) => <Table key={t.Title} t={t} half={narrow(t) && (narrow(ts[i - 1]) || narrow(ts[i + 1]))} />)}
        </div>
      )}
      {s.Note && <p className="note dr-note">{s.Note}</p>}
    </section>
  );
}

// The headline grouped by the section that explains each count, one line per area ("Fabric: 30 congestion culprits, 2 weak optics"),
// instead of 18 equal-weight counts in one wrapped block. Areas with something open come first.
function Headline({ r }: { r: Pick<Report, "Headline" | "Sections"> }) {
  const secOf = (c: ReportCount) => r.Sections.find((x) => !x.OnlyToday && x.Counts?.some((y) => sameCount(y, c)));
  const groups: { id: string; title: string; cs: ReportCount[] }[] = [];
  for (const c of r.Headline) {
    const s = secOf(c);
    const id = s?.ID ?? "";
    let g = groups.find((x) => x.id === id);
    if (!g) groups.push((g = { id, title: s?.Title ?? "Other", cs: [] }));
    g.cs.push(c);
  }
  const rank = (g: { cs: ReportCount[] }) => (g.cs.some((c) => open(c) && (c.Level === "crit" || c.Level === "unknown")) ? 0 : g.cs.some(open) ? 1 : 2);
  const sorted = groups.map((g, i) => ({ g, i })).sort((a, b) => rank(a.g) - rank(b.g) || a.i - b.i).map((x) => x.g);
  const jump = (id: string) => (e: MouseEvent) => { e.preventDefault(); document.getElementById(id)?.scrollIntoView({ block: "start", behavior: smooth() }); };
  return (
    <dl className="dr-hl">
      {sorted.map((g) => (
        <div key={g.id || "other"} className={rank(g) === 2 ? "zero" : undefined}>
          <dt>{g.id ? <a className="dr-jump" href={`#dr-${g.id}`} onClick={jump(`dr-${g.id}`)}>{g.title}</a> : g.title}</dt>
          <dd><Counts cs={g.cs} jump={g.id ? () => `dr-${g.id}` : undefined} /></dd>
        </div>
      ))}
    </dl>
  );
}

// Estate export: the whole estate as an Excel workbook. Fetched, then saved, so it also works in the browser demo.
function EstateExport() {
  const [st, setSt] = useState<{ busy?: boolean; err?: string }>({});
  const run = async () => {
    setSt({ busy: true });
    try {
      const r = await fetch(withSite("/api/export/estate.xlsx"));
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
const periodOpts = [{ value: "day", label: "Day" }, { value: "week", label: "Week" }, { value: "month", label: "Month" }];

// Day, week or month. A click on the active chip clears it, which is the day.
function PeriodPick({ period, set }: { period: string; set: (v: { period: string; date?: string }) => void }) {
  return <Chips label="Period" value={period || "day"} onChange={(v) => set({ period: v === "day" ? "" : v, date: "" })} options={periodOpts} />;
}

// Weekly or monthly report: a manager summary of the last 7 or 30 days against the period before. Printable like the day.
function PeriodView({ period, set }: { period: string; set: (v: { period: string; date?: string }) => void }) {
  const q = useQuery({ queryKey: ["report", "period", period], queryFn: ({ signal }) => api<PeriodReport>(`/api/report${qs({ period })}`, signal).then((d) => lists(d, "Headline", "Sections")), staleTime: 300_000 });
  const name = period === "month" ? "Monthly report" : "Weekly report";
  const head = (sub: string) => (
    <div className="st-head dr-head">
      <div><h1>{name}{sub && <small>{sub}</small>}</h1><Purpose /></div>
      <div className="st-act dr-noprint">
        <PeriodPick period={period} set={set} />
        <a className="btn sm" href={`/api/report${qs({ period, format: "md" })}`} target="_blank" rel="noreferrer" title="The same report as Markdown text, to paste in a mail">Markdown</a>
        <a className="btn sm" href={`/api/report${qs({ period, format: "csv" })}`} download title="Every number and table as one CSV file, for a spreadsheet">CSV</a>
        <button type="button" className="btn sm" onClick={() => window.print()} disabled={!q.data} title="Print, or save as PDF">Print</button>
      </div>
    </div>
  );
  if (q.isPending) return <div className="dr">{head("")}<Loading what={`the ${name.toLowerCase()}`} /></div>;
  if (q.isError) return <div className="dr">{head("")}<Failed error={q.error} onRetry={() => q.refetch()} /></div>;
  const r = q.data;
  return (
    <div className="dr">
      {head(`${fmtDate(r.From)} to ${fmtDate(r.To)}`)}
      <article className="pn dr-doc">
        <section className="dr-sec dr-top" aria-label="Headline">
          <p className="dr-verdict"><span className="note">The {r.Days} days to {fmtDateTime(r.To)}, compared with the {r.Days} days before ({fmtDate(r.PrevFrom)} to {fmtDate(r.PrevTo)}). &ldquo;was&rdquo; is the previous period.</span></p>
          <Headline r={r} />
        </section>
        {r.Sections.map((s) => <Section key={s.ID} s={s} headline={r.Headline} />)}
      </article>
      <p className="note dr-foot">
        SANset, read-only. Built {fmtDateTime(r.At)}{r.BuiltAt ? `, topology ${fmtDateTime(r.BuiltAt)}` : ""}. An hour is slow when its average write latency is at least {r.SlowMs} ms.
      </p>
    </div>
  );
}

export function ReportPage() {
  const [{ date, period }, set] = useUrlState({ date: "", period: "" });
  // A past day is a calendar day in the browser's time zone (the server runs in UTC).
  const tz = date ? browserTimeZone() || undefined : undefined;
  const q = useQuery({ queryKey: ["report", date], enabled: !period, queryFn: ({ signal }) => api<Report>(`/api/report${qs({ date, tz })}`, signal).then((d) => lists(d, "Stale")), staleTime: 300_000 });
  useEffect(() => {
    document.body.classList.add("print-report");
    return () => document.body.classList.remove("print-report");
  }, []);
  // The header pill's count (components/openProblems.ts), so the report's first line agrees with it and with Home.
  const live = useOpenProblems(usePresent());
  const today = localDate();
  if (period) return <PeriodView period={period} set={set} />;
  const head = (sub: string) => (
    <div className="st-head dr-head">
      <div><h1>Daily report{sub && <small>{sub}</small>}</h1><Purpose /></div>
      <div className="st-act dr-noprint">
        <PeriodPick period="" set={set} />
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
      ? `${num(r.Stale.length)} of ${num(r.Fresh + r.Stale.length)} sources stale: ${nameList(r.Stale)}`
      : r.Unreported?.length
        ? `${r.Fresh ? `${num(r.Fresh)} sources fresh, ` : ""}${num(r.Unreported.length)} not reported yet: ${nameList(r.Unreported)}`
        : r.Fresh ? `All ${num(r.Fresh)} sources fresh` : "No source has reported yet";
  return (
    <div className="dr">
      {head(r.Today ? `last 24 h to ${fmtDateTime(r.To)}` : r.Date)}
      <article className="pn dr-doc">
        <section className="dr-sec dr-top" aria-label="Headline">
          <p className="dr-verdict">
            {/* The total is the header's (dr-now below), not the API's own count: one number for "open problems" everywhere. */}
            <b className={r.Problems ? "crit" : "ok"}>{r.Problems ? "Open problems" : "Nothing open"}</b>
            <span className={r.Stale.length || r.Unreported?.length ? "dr-stale" : "note"}>{fresh}</span>
          </p>
          {r.Today && live.est.data && (
            <p className="dr-now">
              <Link to="/#problems"><b>{num(live.parts.total)}</b> open problem{live.parts.total === 1 ? "" : "s"} now</Link>
              {(live.incs?.Open ?? 0) > 0 && <> · <Link to="/incidents"><b>{num(live.incs!.Open)}</b> incident{live.incs!.Open === 1 ? "" : "s"} open</Link></>}
              <span className="note"> (as on Home and the header). The counts below are from {fmtDateTime(r.At)}.</span>
            </p>
          )}
          <Headline r={r} />
          {!r.Today && <p className="note">A past day shows slow storage, new check findings and changes. The rest is today only.</p>}
        </section>
        {r.Sections.map((s) => <Section key={s.ID} s={s} headline={r.Headline} />)}
        {!r.Sections.length && <p className="note">Nothing to report yet: no source that SANset reports on has data. Add vCenters, arrays or switches in Settings, Sources.</p>}
      </article>
      <p className="note dr-foot">
        SANset, read-only. Built {fmtDateTime(r.At)}{r.BuiltAt ? `, topology ${fmtDateTime(r.BuiltAt)}` : ""}. Slow = write latency at least {r.SlowMs} ms and {r.SlowRatio}× its 4-week normal.
      </p>
    </div>
  );
}
