import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ArrayLink } from "../components/ArrayLink";
import { api, lists, num, srcName, type TelemetryState } from "../api";
import { useUrlState } from "../components/urlState";
import { ageText, useFreshness } from "../components/Stale";

// PowerMax 10.5 telemetry intake (docs/powermax-telemetry.md): per array,
// the setting and how the last cycle read it. Shown only when a Unisphere
// source is set to telemetry or auto (or the collector's receiver runs).

const viaText: Record<string, [string, string]> = {
  telemetry: ["stream", "ok"],
  fallback: ["polled: stream stopped", "warn"],
  waiting: ["polled: waiting for stream", "info"],
  poll: ["polled", "info"],
  "": ["not read yet", "info"],
};

const ageShort = (s?: number) => (s == null ? "" : s < 90 ? `${Math.round(s)} s` : s < 5400 ? `${Math.round(s / 60)} min` : `${Math.round(s / 3600)} h`);

export function PowerMaxTelemetry() {
  const [{ tel }, set] = useUrlState({ tel: "" });
  const q = useQuery({
    queryKey: ["powermax-telemetry"],
    queryFn: ({ signal }) => api<TelemetryState>("/api/powermax/telemetry", signal).then((d) => lists(d, "Rows")),
    refetchInterval: 60_000, retry: false,
  });
  const d = q.data;
  // An array read from a late Unisphere has old numbers, whatever its stream says (docs/freshness.md).
  const fresh = useFreshness().data;
  const oldOf = (inst: string) => { const s = fresh?.Sources.find((x) => x.Type === "unisphere" && x.Name === inst && x.Stale); return s?.AgeSeconds != null ? ageText(s.AgeSeconds) : ""; };
  if (!d || d.Off || (d.Rows.length === 0 && !d.Receiver)) return null;
  const c = d.Counts ?? {};
  const rows = tel ? d.Rows.filter((r) => r.Via === tel) : d.Rows;
  const chips: [string, string, number][] = [["", "All", d.Rows.length], ["telemetry", "Stream", c.telemetry ?? 0], ["fallback", "Stream stopped", c.fallback ?? 0], ["waiting", "Waiting", c.waiting ?? 0], ["poll", "Polled", c.poll ?? 0]];
  return (
    <section className="pn" id="telemetry" aria-labelledby="h-tel">
      <div className="ph">
        <h2 id="h-tel">PowerMax telemetry<small>{num(c.telemetry ?? 0)} of {num(d.Rows.length)} arrays stream</small></h2>
        <div className="seg sm" role="group" aria-label="Filter by how the array is read">
          {chips.filter(([v, , n]) => v === "" || v === tel || n > 0).map(([v, label, n]) => (
            <button key={v} type="button" aria-pressed={tel === v} onClick={() => set({ tel: v })}>{label}<small>{n}</small></button>
          ))}
        </div>
      </div>
      <p className="note pad">{d.Help} <Link to="/settings?tab=sources">Change in Settings &gt; Sources</Link>.
        {d.Receiver === false && <> <b>The collector's receiver is off</b> (collector.telemetry in the Helm values): every array is polled.</>}</p>
      {d.Error && <p className="note warn pad">{d.Error}</p>}
      {(c.fallback ?? 0) > 0 && <p className="note warn pad" role="status">{num(c.fallback)} {c.fallback === 1 ? "array's stream" : "arrays' streams"} stopped for over two intervals: read from Unisphere until {c.fallback === 1 ? "it comes" : "they come"} back. No numbers are lost.</p>}
      <div className="scroll">
        <table className="st-tbl">
          <thead><tr><th>Unisphere</th><th>Array</th><th>Setting</th><th>Last cycle</th><th className="n">Last push</th><th>Note</th></tr></thead>
          <tbody>{rows.map((r) => {
            const [label, tag] = viaText[r.Via] ?? [r.Via, "info"];
            return (
              <tr key={r.Instance + "/" + r.Array}>
                <td>{srcName(r.Instance)}</td>
                <td><ArrayLink name={r.Array} /></td>
                <td>{r.Mode}{r.Override && <span className="muted" title="This array has its own setting"> (this array)</span>}</td>
                <td><span className={`tag ${tag}`}>{label}</span></td>
                {/* A stream seen but not used (setting poll, or Unisphere read to close a gap): its age is not the numbers' age. */}
                <td className="n">{r.Age != null ? (r.Via === "telemetry" ? `${ageShort(r.Age)} ago` : <span className="muted" title="The array streams, but this cycle's numbers came from Unisphere">{ageShort(r.Age)} ago, not used</span>) : <span className="muted">–</span>}</td>
                <td className="note">{r.Note}{r.Via !== "telemetry" && oldOf(r.Instance) ? <> <b>Numbers {oldOf(r.Instance)} old:</b> {srcName(r.Instance)} is late.</> : null}{r.Unmapped?.length ? <> Not placed: <code>{r.Unmapped.slice(0, 3).join(", ")}</code>{r.Unmapped.length > 3 ? ` and ${r.Unmapped.length - 3} more` : ""}.</> : null}</td>
              </tr>
            );
          })}</tbody>
        </table>
      </div>
      {rows.length === 0 && <div className="empty">No array is read this way now. <button type="button" className="linkish" onClick={() => set({ tel: "" })}>Show all</button></div>}
    </section>
  );
}
