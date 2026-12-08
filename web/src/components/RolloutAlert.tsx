import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, type RolloutsResp } from "../api";
import { Sev } from "./Sev";

/** Home: one line in the status band when a rollout should stop (the Rollouts page has the numbers).
 * Asked once the page's own answers are in (ready): it reads 14 days of fault hours. */
export function RolloutAlert({ ready }: { ready: boolean }) {
  const q = useQuery({ queryKey: ["rollouts"], queryFn: ({ signal }) => api<RolloutsResp>("/api/rollouts", signal), retry: false, refetchInterval: 300_000, enabled: ready });
  const stops = q.data?.Rollouts.filter((r) => r.Verdict === "stop") ?? [];
  if (!stops.length) return null;
  return (
    <ul className="hm-ro" aria-label="Rollouts to stop">
      {stops.map((r) => (
        <li key={r.ID} title="Faults after the change against the old version">
          <Sev s="crit" compact />
          <b className="hm-ro-q">Stop a rollout?</b>
          <Link to={`/rollouts?id=${enc(r.ID)}`}><b>{r.Component} {r.To}</b></Link>
          <span className="note">{r.Upgraded} of {r.Total} {r.Noun}</span>
          <span className="hm-ro-why">{r.Reason.replace(/^stop: /, "")}</span>
        </li>
      ))}
    </ul>
  );
}
