import { useQuery } from "@tanstack/react-query";
import { ErrLine } from "./Status";
import { Link } from "react-router-dom";
import { api, fmtDateTime, num, qs, type OntapEventsResp, type OntapEvent } from "../api";

const SHOW = 8;
const severe = (e: OntapEvent) => ["emergency", "alert", "critical", "error"].includes((e.severity ?? "").toLowerCase());

function mark(e: OntapEvent) {
  if (e.active && severe(e)) return <b className="crit" aria-label="Active">✕</b>;
  if (severe(e)) return <b style={{ color: "var(--warn)" }} aria-label="Error">!</b>;
  return <span className="muted" aria-hidden="true">•</span>;
}

function when(e: OntapEvent): string {
  const at = e.before ? `before ${fmtDateTime(e.at)}` : fmtDateTime(e.at);
  if (e.active) return `${at}, still active`;
  if (e.cleared) return `${at}, cleared ${fmtDateTime(e.cleared)}`;
  return at;
}

/** ONTAP EMS events (Harvest) on a NetApp LUN, its volume, aggregate and node: last 7 days, active first. */
export function OntapEvents({ naa }: { naa: string }) {
  const q = useQuery({
    queryKey: ["ontap-events", naa],
    queryFn: ({ signal }) => api<OntapEventsResp>(`/api/ontap/events${qs({ naa, since: "7d", limit: 50 })}`, signal),
    refetchInterval: 120_000,
    retry: false,
  });
  const items = q.data?.items ?? [];
  const none = q.isSuccess && items.length === 0;
  return (
    <section className="pn" aria-labelledby="h-ems">
      <div className="ph" style={none ? { borderBottom: 0 } : undefined}>
        <h2 id="h-ems">ONTAP events<span className="count">{q.data && !none ? num(q.data.total) : ""}</span></h2>
        <span className="note">{none ? "none on this LUN, its volume, aggregate or node in 7 days" : "EMS from Harvest, on this LUN, its volume, aggregate and node, last 7 days"}</span>
      </div>
      {q.isPending ? (
        <div className="pb vmp-sk" role="status" aria-label="Loading ONTAP events"><div className="skel" style={{ height: 18, width: "60%" }} /></div>
      ) : q.isError ? <ErrLine onRetry={() => void q.refetch()}>ONTAP events not available.</ErrLine> : none ? null : (
        <>
          <ul className="st-checks">
            {items.slice(0, SHOW).map((e) => (
              <li key={`${e.name}|${e.at}|${e.volume}|${e.lun}|${e.port}`} className="ck">
                {mark(e)}
                <span><b>{e.name}</b> on {e.why ?? "it"} <small className="muted">({e.volume || e.aggr || [e.node, e.port].filter(Boolean).join(" ") || e.cluster}{e.severity ? `, ${e.severity}` : ""})</small> · {when(e)}</span>
              </li>
            ))}
          </ul>
          {q.data.total > SHOW && <div className="chg-foot"><Link className="more" to="/history?kind=ems&since=7d">All ONTAP events</Link></div>}
        </>
      )}
    </section>
  );
}
