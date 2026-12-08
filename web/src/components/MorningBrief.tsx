import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, fmtTime, num, type Brief, type BriefItem } from "../api";
import { LoadingRows } from "./Status";

const KEY = "sanset.brief.open";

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
      <span className="br-t">{it.Text}</span>
      {t && <span className="br-w">{t}</span>}
    </>
  );
  return <li className={`br-r ${it.Level}`}>{it.Link ? <Link to={it.Link}>{body}</Link> : body}</li>;
}

function Part({ title, items, empty, time, more, link }: { title: string; items: BriefItem[]; empty: string; time?: "span" | "at"; more?: number; link?: string }) {
  return (
    <div className="br-part">
      <h3>{title}{more != null && more > 0 && <span className="note"> {num(more)}</span>}</h3>
      {items.length === 0 ? <p className="br-calm">{empty}</p> : <ul>{items.map((it, i) => <Row key={i} it={it} time={time} />)}</ul>}
      {link && more != null && more > items.length && <Link className="br-more" to={link}>All {num(more)}</Link>}
    </div>
  );
}

/** "Since yesterday": the morning brief, folded into its title line once read. */
export function MorningBrief() {
  const [open, setOpen] = useState(() => localStorage.getItem(KEY) !== "0");
  const q = useQuery({ queryKey: ["brief", 12], queryFn: ({ signal }) => api<Brief>("/api/brief?hours=12", signal), retry: false, refetchInterval: 300_000 });
  const b = q.data;
  const bad = b ? b.Todo.some((t) => t.Level === "crit") : false;
  return (
    <details className="pn pn-fold hm-brief" open={open} onToggle={(e) => {
      const o = (e.currentTarget as HTMLDetailsElement).open;
      setOpen(o);
      localStorage.setItem(KEY, o ? "1" : "0");
    }}>
      <summary>
        <h2>Since yesterday</h2>
        <span className={`br-head${bad ? " crit" : ""}`}>{b ? b.Headline : q.isError ? "Not available." : "Reading the last 12 hours…"}</span>
      </summary>
      {q.isPending ? <LoadingRows what="the morning brief" rows={3} /> : q.isError || !b ? <p className="br-calm br-pad">The brief could not be read: {String(q.error)}</p> : (
        <div className="br-body">
          <div className="br-todo">
            <h3>To do today</h3>
            <ol>{b.Todo.map((it, i) => <li key={i} className={it.Level}>{it.Link ? <Link to={it.Link}>{it.Text}</Link> : it.Text}</li>)}</ol>
          </div>
          <div className="br-grid">
            <Part title="What broke" items={b.Broke} empty="Nothing broke." time="span" />
            <Part title="Stale sources" items={b.Stale} empty="Every source answered." time="span" />
            <Part title="Full within 30 days" items={b.Runway} empty="No pool fills within 30 days." />
            <Part title="New findings" items={b.Checks} empty="No new findings." more={b.ChecksN} link="/checks" />
            <Part title="What changed" items={b.Changes} empty="No changes." time="at" more={b.ChangesN} link={`/history?since=${b.Hours}h`} />
          </div>
          {b.Notes && b.Notes.length > 0 && <p className="note br-pad">Not read: {b.Notes.join("; ")}</p>}
        </div>
      )}
    </details>
  );
}
