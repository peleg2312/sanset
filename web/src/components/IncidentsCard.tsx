import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, serialsShort, elemName, fmtWhen, minutes, num, type IncidentsResp } from "../api";
import { Sev } from "./Sev";
import { LoadingRows } from "./Status";

const ROWS = 5;

/** Home: open incidents, then those closed in the last 24 hours. */
export function IncidentsCard() {
  const q = useQuery({ queryKey: ["incidents", "home"], queryFn: ({ signal }) => api<IncidentsResp>(`/api/incidents?since=24h&limit=${ROWS}`, signal), retry: false, refetchInterval: 60_000 });
  const d = q.data;
  if (q.isError || (d && !d.Configured)) return null;
  const closed = d ? d.Total - d.Open : 0;
  return (
    <section className="pn hm-pn hm-inc" aria-labelledby="h-inc">
      <div className="ph">
        <h2 id="h-inc">Incidents<span className="count">{d ? (d.Open ? `${num(d.Open)} open` : "none open") : ""}</span></h2>
        <span className="note">Problems that started together, grouped by where on the SAN</span>
      </div>
      {!d ? <LoadingRows what="incidents" rows={3} /> : d.Incidents.length === 0 ? <div className="empty">No incident in the last 24 hours.</div> : (
        <>
          <ul className="hm-rows">
            {d.Incidents.map((r) => {
              const [kind, name] = elemName(r.Element);
              const title = serialsShort(r.Title);
              return (
                <li key={r.ID} className="hm-one">
                  {r.Open ? <Sev s={r.Severity === "crit" ? "crit" : "warn"} compact /> : <span className="tag ok">closed</span>}
                  <span className="hm-pt" title={`${title} · ${kind} ${name}`}>
                    <Link to={`/incidents/${r.ID}`}><b>{title}</b></Link>
                    {!title.includes(name.split(" on ")[0]) && <span className="note"> {kind} {name}</span>}
                  </span>
                  <span className="hm-r">{r.Open ? `since ${fmtWhen(r.Start)}` : `${fmtWhen(r.Start)}, ${minutes(r.Minutes)}`}{r.VMs ? ` · ${num(r.VMs)} VMs` : ""}</span>
                </li>
              );
            })}
          </ul>
          <div className="hm-foot"><Link className="more" to="/incidents">{d.Total > d.Incidents.length ? `All ${num(d.Total)}` : "All incidents"}{closed > 0 ? ` (${num(closed)} closed in 24 h)` : ""}</Link></div>
        </>
      )}
    </section>
  );
}
