import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, errorText, fmtTime, num, serialsShort, type Brief, type BriefItem } from "../api";
import { LoadingRows } from "./Status";

const KEY = "sanset.brief.open";
// What broke shows this many lines; on a bad day the rest are the open problems on Home below.
const BROKE_ROWS = 6;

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

function Part({ title, items, empty, time, more, link, linkText, note }: { title: string; items: BriefItem[]; empty: string; time?: "span" | "at"; more?: number; link?: string; linkText?: string; note?: string }) {
  return (
    <div className="br-part">
      <h3>{title}{more != null && more > 0 && <span className="note"> {num(more)}</span>}</h3>
      {items.length === 0 ? <p className="br-calm">{empty}</p> : <ul>{items.map((it, i) => <Row key={i} it={it} time={time} />)}</ul>}
      {note && <p className="note">{note}</p>}
      {link && more != null && more > items.length && <Link className="br-more" to={link}>{linkText ?? `All ${num(more)}`}</Link>}
    </div>
  );
}

// Every open root cause (the server lists the first ones) plus the fixed ones it lists.
const brokeN = (b: Brief) => Math.max(b.BrokeN ?? 0, (b.Broke ?? []).filter((x) => x.Open).length) + (b.Broke ?? []).filter((x) => !x.Open).length;

/** "Since yesterday": the morning brief, one line in Home's status band; opens to the full brief (remembered). */
export function MorningBrief() {
  const [open, setOpen] = useState(() => localStorage.getItem(KEY) === "1");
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
        <span className={`br-head${bad ? " crit" : ""}`}>{b ? serialsShort(b.Headline) : q.isError ? "Not available." : "Reading the last 12 hours…"}</span>
      </summary>
      {q.isPending ? <LoadingRows what="the morning brief" rows={3} /> : q.isError || !b ? <p className="br-calm br-pad">The brief could not be read: {errorText(q.error)}.</p> : (
        <div className="br-body">
          <div className="br-todo">
            <h3>To do today</h3>
            <ol>{b.Todo.map((it, i) => <li key={i} className={it.Level}>{it.Link ? <Link to={it.Link}>{serialsShort(it.Text)}</Link> : serialsShort(it.Text)}</li>)}</ol>
          </div>
          <div className="br-grid">
            <Part title="What broke" items={(b.Broke ?? []).slice(0, BROKE_ROWS)} empty="Nothing broke." time="span" more={brokeN(b)} link="/#problems" linkText="All open problems" />
            <Part title="Stale sources" items={b.Stale} empty="Every source answered." time="span" />
            {!b.NoRunway && <Part title="Full within 30 days" items={b.Runway} empty="No pool fills within 30 days." note={b.RunwayNote} />}
            {(b.Surges?.length ?? 0) > 0 && <Part title="Sudden growth (3 h)" items={b.Surges!} empty="" />}
            {(b.Expiring?.length ?? 0) > 0 && <Part title="Ending within 30 days" items={b.Expiring!} empty="" />}
            <Part title="New findings" items={b.Checks} empty="No new findings." more={b.ChecksN} link="/checks" />
            <Part title="What changed" items={b.Changes} empty="No changes." time="at" more={b.ChangesN} link={`/history?since=${b.Hours}h`} />
            {(b.EventsN ?? 0) > 0 && <Part title="ONTAP events" items={b.Events ?? []} empty="" time="span" more={b.EventsN} link="/history?kind=ems" />}
            {b.Logs && b.Logs.length > 0 && <Part title="From the logs" items={b.Logs} empty="" time="at" />}
          </div>
          {(b.Muted ?? 0) > 0 && <p className="note br-pad">{num(b.Muted!)} problem{b.Muted === 1 ? "" : "s"} in maintenance or snoozed, not counted. <Link to="/checks">Windows</Link></p>}
          {b.Notes && b.Notes.length > 0 && <p className="note br-pad">Not read: {b.Notes.join("; ")}</p>}
        </div>
      )}
    </details>
  );
}
