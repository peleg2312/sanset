import "../pages/events.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, fmtDateTime, num } from "../api";
import { critKinds, eventsQuery, type EventsResp } from "../events";

// A small "From syslog" card for an object page (LUN, host, switch, congestion, what changed).
// Nothing when events are off; one quiet line when the object logged nothing.
export function LogEvents({ params, title = "From syslog", what = "this", rows = 6 }: { params: Record<string, string | undefined>; title?: string; what?: string; rows?: number }) {
  const url = eventsQuery({ ...params, limit: String(rows) });
  const q = useQuery({ queryKey: ["events", url], queryFn: ({ signal }) => api<EventsResp>(url, signal), refetchInterval: 300_000, retry: false });
  const d = q.data;
  if (!d || !d.Configured) return null;
  const page = url.replace("/api/events", "/events").replace(/[?&]limit=\d+/, "").replace("/events&", "/events?");
  if (d.Error) return <section className="pn"><div className="ph"><h2>{title}</h2></div><p className="note warn pad">{d.Error}</p></section>;
  const kinds = d.Kinds.filter((k) => d.Totals[k.Kind]);
  return (
    <section className="pn fadein" aria-label={title}>
      <div className="ph">
        {/* The count says how many lines show of how many logged, so "12" over 6 lines does not read as missing lines. */}
        <h2>{title}<span className="count" title={d.Recent.length < d.RecentN ? "Newest lines shown; the Events page has them all" : undefined}>{d.Recent.length < d.RecentN ? `${num(d.Recent.length)} of ${num(d.RecentN)}` : num(d.RecentN)}</span></h2>
        <span className="note">last {d.Since}{d.Truncated ? " (read capped: at least these)" : ""} · <Link to={page}>Events page</Link></span>
      </div>
      {d.RecentN === 0 ? <p className="note pad">No storage events logged for {what} in the last {d.Since}.</p> : (
        <>
          <p className="ev-kinds pad">
            {kinds.map((k) => <span key={k.Kind} className={`ev-chip${critKinds.has(k.Kind) ? " crit" : ""}`}>{k.Label} <b>{num(d.Totals[k.Kind])}</b></span>)}
          </p>
          <ul className="ev-lines">
            {d.Recent.map((e, i) => (
              <li key={i} title={e.Line}><span className="ev-t">{fmtDateTime(e.Time)}</span> <span className="ev-h">{e.Host}</span> <span className="mono">{e.Line}</span></li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}
