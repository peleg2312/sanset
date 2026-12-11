// Settings > System: where the team's triage state is kept and how full (docs/triage.md).
import { useQuery } from "@tanstack/react-query";
import { api, bytes, fmtDateTime, type TeamUsage } from "../api";

export function TeamStoreSection() {
  const q = useQuery({ queryKey: ["triage-store"], queryFn: ({ signal }) => api<TeamUsage>("/api/triage/store", signal), retry: false });
  const u = q.data;
  if (!u) return null;
  const full = u.fullest_pct >= 80 ? "crit" : u.fullest_pct >= 50 ? "warn" : "";
  return (
    <section className="pn">
      <div className="ph"><h2>Team state</h2></div>
      <p className="muted">Acknowledged, assigned and snoozed findings and maintenance windows. Kept apart from the settings, so a rollback never brings back an old copy.</p>
      <table className="set-sys">
        <tbody>
          <tr><th scope="row">Kept in</th><td colSpan={2} className="mono">{u.where}</td></tr>
          {!u.ready && <tr><th scope="row">State</th><td colSpan={2}><span className="tag warn">Not moved yet</span> Still in the settings overlay: the move to its own store has not finished{u.error ? ` (${u.error})` : ""}.</td></tr>}
          <tr><th scope="row">Holds</th><td colSpan={2}>{u.marks.toLocaleString()} marks, {u.windows} maintenance windows, {u.audit.toLocaleString()} audit lines{u.gone > 0 ? `; ${u.gone} on findings that are gone (dropped after ${u.keep_days} days)` : ""}</td></tr>
          <tr><th scope="row">Size</th><td colSpan={2}>{bytes(u.bytes) || "0 B"} of {bytes(u.max_bytes)} in {u.shards.length} parts; the fullest part is <span className={full ? `tag ${full}` : ""}>{u.fullest_pct}% full</span></td></tr>
          <tr><th scope="row">Kept for</th><td colSpan={2}>{u.keep_days} days after a window ends or a finding is gone; {u.idle_days} days for untouched root cause marks{u.compacted ? `. Last tidied ${fmtDateTime(u.compacted)}` : ""}</td></tr>
          {u.moved && <tr><th scope="row">Moved</th><td colSpan={2}>{fmtDateTime(u.moved.at)} from the {u.moved.from}: {u.moved.marks} marks, {u.moved.windows} windows{u.moved.cleared ? `; old copy removed ${fmtDateTime(u.moved.cleared)}` : ""}</td></tr>}
          {u.ready && u.error && <tr><th scope="row">Last error</th><td colSpan={2}><span className="tag warn">{u.error}</span></td></tr>}
        </tbody>
      </table>
    </section>
  );
}
