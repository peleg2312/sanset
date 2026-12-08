import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, type RolloutsResp } from "../api";
import { Sev } from "./Sev";

/** Home: a card only when a rollout should stop (the Rollouts page has the numbers).
 * Asked once the page's own answers are in (ready): it reads 14 days of fault hours. */
export function RolloutAlert({ ready }: { ready: boolean }) {
  const q = useQuery({ queryKey: ["rollouts"], queryFn: ({ signal }) => api<RolloutsResp>("/api/rollouts", signal), retry: false, refetchInterval: 300_000, enabled: ready });
  const stops = q.data?.Rollouts.filter((r) => r.Verdict === "stop") ?? [];
  if (!stops.length) return null;
  return (
    <section className="pn hm-pn ro-alert" aria-labelledby="h-ro">
      <div className="ph"><h2 id="h-ro">Stop a rollout?</h2><span className="note">Faults after the change vs the old version</span></div>
      <ul className="hm-rows">
        {stops.map((r) => (
          <li key={r.ID}>
            <Sev s="crit" compact />
            <span className="hm-pt"><Link to={`/rollouts?id=${enc(r.ID)}`}><b>{r.Component} {r.To}</b></Link> <span className="note">{r.Upgraded} of {r.Total} {r.Noun}</span></span>
            <span className="hm-r crit">{r.Reason.replace(/^stop: /, "")}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}
