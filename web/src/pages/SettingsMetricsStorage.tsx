// Settings > System: disk used and free per VictoriaMetrics copy, growth,
// days left and the size it settles at once retention deletes old data
// (docs/metrics-storage.md).
import { useQuery } from "@tanstack/react-query";
import { api, bytes, num } from "../api";
import { Failed } from "../components/Status";

// Mirrors internal/api/metrics_storage.go.
type StoreCopy = {
  name: string; used_bytes: number | null; free_bytes: number | null; floor_bytes: number; floor_from: string;
  retention: string; retention_days: number; retention_from: string;
  ingest_per_s: number | null; stored_per_s: number | null; bytes_per_sample: number | null;
  gb_per_day: number | null; growth_from: string; days_left: number | null;
  steady_gb: number | null; room_gb: number | null; fits: boolean | null;
  state: "ok" | "warning" | "critical" | "unknown"; why: string;
};
export type MetricsStorage = { mode: string; copies: StoreCopy[]; note?: string; error?: string; sample?: boolean; at: string };

const STATE: Record<StoreCopy["state"], { text: string; cls: string }> = {
  ok: { text: "OK", cls: "ok" }, warning: { text: "Filling", cls: "warn" }, critical: { text: "Full soon", cls: "crit" }, unknown: { text: "No numbers", cls: "info" },
};

function days(d: number | null): string {
  if (d == null) return "not growing";
  if (d > 3650) return "over 10 years";
  return d >= 60 ? `${num(Math.round(d / 30))} months` : `${num(Math.round(d))} days`;
}

export function MetricsStorageSection() {
  const q = useQuery({
    queryKey: ["metrics-storage"], refetchInterval: 60_000, retry: false,
    queryFn: ({ signal }) => api<MetricsStorage>("/api/system/metrics-storage", signal),
  });
  const d = q.data;
  return (
    <section className="pn">
      <div className="ph"><h2>Metric storage</h2></div>
      {q.isPending && <span className="skel" style={{ height: 60 }} />}
      {q.error && <Failed error={q.error} onRetry={() => void q.refetch()} />}
      {d && d.copies.length === 0 && <p className="note">{d.note}{d.error ? ` (${d.error})` : ""}</p>}
      {d && d.copies.length > 0 && (
        <table className="ms-tbl">
          <thead>
            <tr>
              <th scope="col">Copy</th><th scope="col">Disk</th><th scope="col" className="n">Samples/s</th>
              <th scope="col" className="n">Bytes per sample</th><th scope="col" className="n">GB/day</th>
              <th scope="col">Fills in</th><th scope="col">Steady state at retention</th><th scope="col">State</th>
            </tr>
          </thead>
          <tbody>
            {d.copies.map((c) => {
              const used = c.used_bytes ?? 0, room = (c.room_gb ?? 0) * 1e9;
              const pct = room > 0 ? Math.min(100, (used / room) * 100) : 0;
              const steadyPct = room > 0 && c.steady_gb != null ? Math.min(100, (c.steady_gb * 1e9 / room) * 100) : null;
              const st = STATE[c.state] ?? STATE.unknown;
              return (
                <tr key={c.name}>
                  <td className="mono">{c.name}</td>
                  <td>
                    <span className="mdb-bar ms-bar" title={`${pct.toFixed(0)}% of the room above the floor`}>
                      <i className={c.state === "critical" ? "crit" : c.state === "warning" ? "warn" : ""} style={{ transform: `scaleX(${Math.max(2, pct) / 100})` }} />
                      {steadyPct != null && <b style={{ left: `${steadyPct}%` }} title="Steady state at retention" />}
                    </span>
                    <span><b>{c.used_bytes != null ? bytes(c.used_bytes) : "?"}</b> used, {c.free_bytes != null ? bytes(c.free_bytes) : "?"} free</span>
                    <span className="muted"> · stops writes under {bytes(c.floor_bytes)} free</span>
                  </td>
                  <td className="n">{c.stored_per_s != null ? num(Math.round(c.stored_per_s)) : "?"}
                    {c.ingest_per_s != null && c.stored_per_s != null && c.ingest_per_s > c.stored_per_s * 1.05 && <span className="muted" title="Both vmagents write every sample; VictoriaMetrics keeps one per minute"> of {num(Math.round(c.ingest_per_s))} sent</span>}</td>
                  <td className="n">{c.bytes_per_sample != null ? c.bytes_per_sample.toFixed(2) : "?"}</td>
                  <td className="n" title={c.growth_from ? `From the ${c.growth_from}` : ""}>{c.gb_per_day != null ? c.gb_per_day.toFixed(2) : "?"}<span className="muted"> {c.growth_from === "ingest rate" ? "(rate)" : ""}</span></td>
                  <td>{c.fits ? <span className="muted" title={`At this rate: ${days(c.days_left)}`}>never: retention deletes first</span> : days(c.days_left)}</td>
                  <td>{c.steady_gb != null ? <><b>{num(Math.round(c.steady_gb))} GB</b> of {c.room_gb != null ? `${num(Math.round(c.room_gb))} GB` : "?"}</> : "?"}
                    <span className="muted"> · {c.retention}</span></td>
                  <td><span className={`tag ${st.cls}`} title={c.why}>{st.text}</span></td>
                </tr>);
            })}
          </tbody>
        </table>)}
      {d?.copies.filter((c) => c.why).map((c) => <p key={c.name} className="note">{c.name}: {c.why}</p>)}
      {d && d.copies.length > 0 && (
        <p className="note">
          Fills in: free space down to the floor at the GB/day rate. Steady state: the size once retention ({d.copies[0].retention}, {d.copies[0].retention_from}) deletes old data as fast as new comes in, of the room above the floor ({d.copies[0].floor_from}).
          {d.sample ? " Demo: sample figures." : ""}
        </p>)}
    </section>);
}
