import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, changeKinds, changeRefLink, num, qs, type Change, type ChangePage } from "../api";

const kindName = Object.fromEntries(changeKinds);

// Words a person scans for: removals and failures in red, additions calm.
function tone(c: Change): "crit" | "warn" | "info" {
  const a = c.Action.toLowerCase();
  if (c.Kind === "problem") return a === "cleared" ? "info" : "crit";
  if (/logged out|down|deleted|unpresented|removed|unmapped|shrunk/.test(a)) return "warn";
  return "info";
}

export function when(iso: string, withDay = true): string {
  const d = new Date(iso);
  return d.toLocaleString(undefined, withDay ? { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" } : { hour: "2-digit", minute: "2-digit" });
}

/** The object a change is mostly about, as a link: the first VM, host, device or switch it touches. */
function mainLink(c: Change): string {
  for (const pre of ["vm:", "host:", "lun:", "switch:", "port:", "ocp:"]) {
    const r = (c.Refs ?? []).find((x) => x.startsWith(pre));
    if (r) return changeRefLink(r);
  }
  return "";
}

/** Changes newest first, grouped by day. compact drops the kind column (used on object pages). */
export function ChangeList({ rows, compact = false, dim = false }: { rows: Change[]; compact?: boolean; dim?: boolean }) {
  let lastDay = "";
  return (
    <table className="st-tbl fixed chg-tbl" style={{ opacity: dim ? 0.5 : 1, transition: "opacity .18s" }}>
      <colgroup>
        <col style={{ width: 92 }} />
        {!compact && <col style={{ width: 128 }} />}
        <col style={{ width: compact ? 150 : 170 }} />
        <col />
      </colgroup>
      <thead><tr><th>When</th>{!compact && <th>What</th>}<th>Change</th><th>Detail</th></tr></thead>
      <tbody>
        {rows.map((c) => {
          const day = new Date(c.At).toDateString();
          const head = day !== lastDay;
          lastDay = day;
          const link = mainLink(c);
          return [
            head ? (
              <tr key={`d${c.ID}`} className="chg-day"><td colSpan={compact ? 3 : 4}>{new Date(c.At).toLocaleDateString(undefined, { weekday: "long", day: "numeric", month: "long" })}</td></tr>
            ) : null,
            <tr key={c.ID}>
              <td title={`Seen between ${when(c.Since)} and ${when(c.At)} (two topology builds)`}>{when(c.At, false)}</td>
              {!compact && <td>{kindName[c.Kind] ?? c.Kind}</td>}
              <td><span className={`tag ${tone(c)}`}>{c.Action}</span></td>
              <td className="chg-det" title={c.Detail}>
                {link ? <Link to={link}>{c.Detail}</Link> : c.Detail}
              </td>
            </tr>,
          ];
        })}
      </tbody>
    </table>
  );
}

/** Changes on one object's storage path ("vm:vc/name", "host:vc/name", "lun:naa", "switch:name"). */
export function usePathChanges(related: string, since = "30d") {
  return useQuery({
    queryKey: ["changes", { related, since }, 0],
    queryFn: ({ signal }) => api<ChangePage>(`/api/changes${qs({ related, since, limit: 50 })}`, signal),
    retry: false,
    staleTime: 60_000,
  });
}

/** Panel for object pages: the newest changes on the path, with a link to the rest. */
export function PathChanges({ related, what }: { related: string; what: string }) {
  const q = usePathChanges(related);
  const rows = q.data?.Rows ?? [];
  const SHOW = 6;
  return (
    <section className="pn" aria-labelledby="h-chg">
      <div className="ph">
        <h2 id="h-chg">What changed<span className="count">{q.data ? num(q.data.Total) : ""}</span></h2>
        <span className="note">on {what}, last 30 days</span>
      </div>
      {q.isPending ? <div className="empty" role="status">Loading…</div> : q.isError ? <div className="empty">Change history not available.</div> : rows.length === 0 ? (
        <div className="empty">Nothing changed on {what} in the last 30 days{q.data.From && new Date(q.data.From) > new Date(Date.now() - 30 * 864e5) ? ` (history starts ${when(q.data.From)})` : ""}.</div>
      ) : (
        <>
          <div className="scroll"><ChangeList rows={rows.slice(0, SHOW)} compact /></div>
          {q.data.Total > SHOW && <div className="chg-foot"><Link className="more" to={`/history${qs({ related, since: "30d" })}`}>All {num(q.data.Total)} changes</Link></div>}
        </>
      )}
    </section>
  );
}
