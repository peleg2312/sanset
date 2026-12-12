import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { fetchAIDuty, fmtWhen, num, saveView, type AIDuty, type TeamView, type WatchSeen } from "../api";
import "./aiduty.css";

export const aiDutyQuery = { queryKey: ["ai-duty"], queryFn: ({ signal }: { signal: AbortSignal }) => fetchAIDuty(signal), staleTime: 60_000, refetchInterval: 120_000, retry: false };

/** What changed in a watched list at its last change, in words. */
export function seenText(w?: WatchSeen): string {
  if (!w) return "first count within 15 minutes";
  if (w.Err && !w.Changed) return w.Err;
  const parts: string[] = [];
  const added = w.New?.length ?? 0;
  if (added) parts.push(`${num(added)} joined: ${w.New!.slice(0, 3).join(", ")}${added > 3 ? "…" : ""}`);
  if (w.Gone) parts.push(`${num(w.Gone)} left`);
  if (!parts.length && w.Prev !== undefined && w.Prev !== w.Count) parts.push(`was ${num(w.Prev)}`);
  if (!parts.length) return w.Changed ? `no change since ${fmtWhen(w.Changed)}` : "";
  return `${parts.join(" · ")} (${w.Changed ? fmtWhen(w.Changed) : ""})`;
}

const recentChange = (v: TeamView) => !!v.Seen?.Changed && Date.now() - Date.parse(v.Seen.Changed) < 24 * 3600_000 && ((v.Seen.New?.length ?? 0) > 0 || !!v.Seen.Gone || (v.Seen.Prev ?? v.Seen.Count) !== v.Seen.Count);

/** Home: what the AI on duty prepared (investigations of new incidents) and the watched lists SANset counts. Hidden when empty. */
export function AIOnDuty() {
  const q = useQuery(aiDutyQuery);
  const d = q.data;
  if (!d || (d.Watches.length === 0 && d.Recent.length === 0)) return null;
  const changed = d.Watches.filter(recentChange).length;
  return (
    <section className="pn aid" aria-labelledby="h-aiduty">
      <div className="ph"><h2 id="h-aiduty">AI on duty<span className="count">{changed ? `${num(changed)} changed` : num(d.Watches.length + d.Recent.length)}</span></h2>
        <span className="note" title={d.Why || undefined}>{d.BackgroundOn ? `background on · ${d.BackgroundModel}` : d.Why ? "background paused" : ""}</span></div>
      {d.Recent.length > 0 && (
        <ul className="hm-rows">
          {d.Recent.slice(0, 3).map((r) => (
            <li key={r.ID}>
              <span className="hm-pt"><Link to={`/investigations/${r.ID}`}>{r.Title}</Link><small className="note aid-what">{r.LeadingCause ? `${r.LeadingCause} · ` : ""}investigated {fmtWhen(r.Created)}</small></span>
              <span className={`tag ${r.State === "done" ? "ok" : "info"}`}>{r.State === "done" ? "ready" : r.State}</span>
            </li>
          ))}
        </ul>
      )}
      {d.Watches.length > 0 && (
        <ul className="hm-rows">
          {d.Watches.slice(0, 6).map((v) => (
            <li key={v.ID} className={recentChange(v) ? "aid-chg" : undefined}>
              <span className="hm-pt"><span className="aid-eye" aria-label="watched" title="SANset counts this list every 15 minutes">◉ </span><Link to={v.Open}>{v.Name}</Link><small className="note aid-what">{seenText(v.Seen)}</small></span>
              <b className="hm-r">{v.Seen ? num(v.Seen.Count) : "…"}</b>
            </li>
          ))}
        </ul>
      )}
      <p className="note pad aid-foot">Investigations of new incidents are ready before you open them; watched lists are counted by SANset, no model.{" "}<Link to="/settings?tab=ai">Settings</Link></p>
    </section>
  );
}

/** Ask: keep watching the list this question compiled to (a team view SANset counts every 15 minutes). */
export function WatchButton({ title, open }: { title: string; open: string }) {
  const qc = useQueryClient();
  const [done, setDone] = useState(false);
  const [path, query = ""] = open.split("?");
  const m = useMutation({
    mutationFn: () => saveView({ Name: title.slice(0, 80), Path: path, Query: query, Watch: true }),
    onSuccess: () => { setDone(true); void qc.invalidateQueries({ queryKey: ["views"] }); void qc.invalidateQueries({ queryKey: ["ai-duty"] }); },
  });
  if (!["/vms", "/luns", "/ocp", "/reclaim"].includes(path)) return null;
  return <button type="button" className="btn xs" disabled={done || m.isPending} aria-pressed={done} onClick={() => m.mutate()}
    title={m.error ? m.error.message : "SANset counts this list every 15 minutes and shows on Home what joined or left (team view, no model)"}>{done ? "Watching" : m.isError ? "Watch failed" : "Watch"}</button>;
}

export type { AIDuty };
