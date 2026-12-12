import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, errorText, fmtTime, num, serialsShort, type Brief, type BriefItem } from "../api";
import { LoadingRows } from "./Status";

const KEY = "sanset.brief.open";
// Each part shows this many lines on Home (the rest behind its "All N" link); What broke's rest are the open
// problems on Home below. Four keeps the brief within a 1280 x 720 laptop screen on a bad day.
const ROWS = 4;

// "since 02:10", "02:10–03:40", "now".
function when(it: BriefItem): string {
  if (it.Open) return it.Start ? `since ${fmtTime(it.Start)}` : "now";
  if (it.Start && it.End) return `${fmtTime(it.Start)}–${fmtTime(it.End)}`;
  return it.End ? `until ${fmtTime(it.End)}` : "";
}

function Row({ it, time }: { it: BriefItem; time?: "span" | "at" }) {
  const t = time === "span" ? when(it) : time === "at" && it.Start ? fmtTime(it.Start) : "";
  const body = (
    <>
      {time === "span" && <span className={`br-st ${it.Open ? "open" : "fixed"}`}>{it.Open ? "open" : "fixed"}</span>}
      <span className="br-t" title={it.Text}>{serialsShort(it.Text)}</span>
      {t && <span className="br-w">{t}</span>}
    </>
  );
  return <li className={`br-r ${it.Level}`}>{it.Link ? <Link to={it.Link}>{body}</Link> : body}</li>;
}

// Lines are one row each (the whole text on hover), except What broke, which keeps two: on a 1280 x 720
// laptop the brief was taller than the screen and pushed the open problems out of sight.
function Part({ title, items, empty, time, more, link, linkText, two, note }: { title: string; items: BriefItem[]; empty: string; time?: "span" | "at"; more?: number; link?: string; linkText?: string; two?: boolean; note?: string }) {
  return (
    <div className={`br-part${two ? " two" : ""}`}>
      <h3>{title}{more != null && more > 0 && <span className="note"> {num(more)}</span>}</h3>
      {items.length === 0 ? <p className="br-calm">{empty}</p> : <ul>{items.map((it, i) => <Row key={i} it={it} time={time} />)}</ul>}
      {note && <p className="note">{note}</p>}
      {link && more != null && more > items.length && <Link className="br-more" to={link}>{linkText ?? `All ${num(more)}`}</Link>}
    </div>
  );
}

// Every open root cause (the server lists the first ones) plus the fixed ones it lists.
const brokeN = (b: Brief) => Math.max(b.BrokeN ?? 0, (b.Broke ?? []).filter((x) => x.Open).length) + (b.Broke ?? []).filter((x) => !x.Open).length;

/**
 * The brief's parts side by side. Calm parts ("Nothing broke.", "No pool fills within 30 days.") are one line
 * together under the grid, not a grid cell each: an empty cell is as tall as the busy one next to it.
 */
type BriefPart = [string, BriefItem[], string, Omit<Parameters<typeof Part>[0], "title" | "items" | "empty">?];

function BriefGrid({ b, full, onFull }: { b: Brief; full: boolean; onFull: () => void }) {
  const parts: BriefPart[] = [
    ["Slow storage", (b.Broke ?? []).slice(0, ROWS), "Nothing broke.", { time: "span", more: brokeN(b), link: "/#problems", linkText: "All open problems", two: true }],
    ["Stale sources", b.Stale ?? [], "Every source answered.", { time: "span", more: b.StaleN ?? b.Stale?.length, link: "/sources" }],
    ...(b.NoRunway ? [] : [["Full within 30 days", b.Runway ?? [], "No pool fills within 30 days.", { note: b.RunwayNote }] as BriefPart]),
    ["Sudden growth (3 h)", b.Surges ?? [], "", { link: "/capacity" }],
    ["Ending within 30 days", b.Expiring ?? [], ""],
    ["New findings", b.Checks ?? [], "No new findings.", { more: b.ChecksN, link: "/checks" }],
    ["What changed", b.Changes ?? [], "No changes.", { time: "at", more: b.ChangesN, link: `/history?since=${b.Hours}h` }],
    ["ONTAP events", b.Events ?? [], "", { time: "span", more: b.EventsN, link: "/history?kind=ems" }],
    ["From the logs", b.Logs ?? [], "", { time: "at", link: "/events" }],
  ];
  // A part with a note (why the runway is not known) keeps its cell, so the note is not lost.
  const busy = parts.filter(([, items, , o]) => items.length > 0 || o?.note);
  const calm = parts.filter(([, items, empty, o]) => items.length === 0 && !o?.note && empty).map(([, , empty]) => empty);
  // Calm (Dec 12, Gilad: "too much data"): one row of counts first; the item lists one click deeper.
  if (!full) return (
    <div className="br-counts">
      {busy.map(([title, items, , o]) => <Link key={title} to={o?.link ?? "/report"}>{title} <b>{num(o?.more ?? items.length)}</b></Link>)}
      <button type="button" className="linkish" onClick={onFull}>Show the lists</button>
      <Link to="/report">Daily report</Link>
    </div>
  );
  return (
    <>
      {busy.length > 0 && <div className="br-grid">{busy.map(([title, items, empty, o]) => <Part key={title} title={title} items={items.slice(0, ROWS)} empty={empty} more={o?.more ?? items.length} {...o} />)}</div>}
      {calm.length > 0 && <p className="br-calm">{calm.join(" ")}</p>}
    </>
  );
}

/**
 * The brief's headline counts slow-storage root causes only. On Home the open-problem count is the page's own
 * (components/openProblems.ts: also sources, HBAs, expiries, health criticals, incidents), so the headline says
 * that number: one count on the page, not two.
 */
export function headline(text: string, open?: number): string {
  if (open == null) return text;
  // Home's verdict right above already says how many problems are open: the brief line says only what is new.
  const rest = text.replace(/^[\d,]+ problems? open now[.,]?\s*/, "").replace(/^Quiet night: nothing broke\.\s*/, open ? "" : "Nothing broke overnight. ").trim();
  if (!rest) return open ? "Nothing new since yesterday." : "Nothing broke overnight.";
  // Two things at most on the line (Dec 12): the rest is one click away. "N root causes open now" repeats the verdict.
  const said = rest.split(/(?<=\.)\s+/).filter((x) => !/open now\.?$/.test(x));
  if (!said.length) return "Nothing new since yesterday.";
  return said.length > 2 ? `${said.slice(0, 2).join(" ")} And ${said.length - 2} more.` : said.join(" ");
}

/** "Since yesterday": the morning brief, one line in Home's status band; opens to the full brief (remembered).
 * open: Home's count of open problems, said in the headline in place of the brief's own storage-only count. */
export function MorningBrief({ open: openN }: { open?: number }) {
  const [open, setOpen] = useState(() => localStorage.getItem(KEY) === "1");
  const [full, setFull] = useState(false);
  const q = useQuery({ queryKey: ["brief", 12], queryFn: ({ signal }) => api<Brief>("/api/brief?hours=12", signal), retry: false, refetchInterval: 300_000 });
  const b = q.data;
  const bad = b ? b.Todo.some((t) => t.Level === "crit") : false;
  return (
    <details className="hm-brief" open={open} onToggle={(e) => {
      const o = (e.currentTarget as HTMLDetailsElement).open;
      setOpen(o);
      localStorage.setItem(KEY, o ? "1" : "0");
    }}>
      <summary>
        <h2>Since yesterday</h2>
        <span className={`br-head${bad ? " crit" : ""}`}>{b ? serialsShort(headline(b.Headline, openN)) || "Nothing new." : q.isError ? "Not available." : "Reading the last 12 hours…"}</span>
      </summary>
      {q.isPending ? <LoadingRows what="the morning brief" rows={3} /> : q.isError || !b ? <p className="br-calm br-pad">The brief could not be read: {errorText(q.error)}.{q.isError && <> <button type="button" className="btn xs" onClick={() => void q.refetch()}>Retry</button></>}</p> : (
        <div className="br-body">
          <div className="br-todo">
            <h3>To do today</h3>
            <ol>{b.Todo.map((it, i) => <li key={i} className={it.Level}>{it.Link ? <Link to={it.Link}>{serialsShort(it.Text)}</Link> : serialsShort(it.Text)}</li>)}</ol>
          </div>
          <BriefGrid b={b} full={full} onFull={() => setFull(true)} />
          {(b.Muted ?? 0) > 0 && <p className="note br-pad">{num(b.Muted!)} problem{b.Muted === 1 ? "" : "s"} in maintenance or snoozed, not counted. <Link to="/checks">Windows</Link></p>}
          {b.Notes && b.Notes.length > 0 && <p className="note br-pad">Not read: {b.Notes.join("; ")}</p>}
        </div>
      )}
    </details>
  );
}
