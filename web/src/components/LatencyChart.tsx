import "uplot/dist/uPlot.min.css";
import { useEffect, useRef } from "react";
import uPlot from "uplot";
import { useQuery } from "@tanstack/react-query";
import { api, ApiError, enc, qs, type Latency } from "../api";

const lines: [string, string, string][] = [
  ["sanset_vm_write_latency_ms", "Write latency, ms", "#cf3f1c"],
  ["sanset_vm_read_latency_ms", "Read latency, ms", "#4b3a9c"],
  ["sanset_vm_write_latency_peak_ms", "Write peak (20 s), ms", "#e8902a"],
];

export function LatencyChart({ vc, name, range }: { vc: string; name: string; range: string }) {
  const q = useQuery({
    queryKey: ["latency", vc, name, range],
    queryFn: ({ signal }) => api<Latency>(`/api/vms/${enc(vc)}/${enc(name)}/latency${qs({ range })}`, signal),
    retry: false,
  });
  const el = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!q.data || !el.current) return;
    // Merge every series onto one time axis.
    const ts = new Set<number>();
    const pick = lines.map(([m]) => q.data.Series[m]?.[0]?.Points ?? []);
    pick.forEach((pts) => pts.forEach(([t]) => ts.add(t)));
    const x = [...ts].sort((a, b) => a - b);
    const ys = pick.map((pts) => {
      const m = new Map(pts.map(([t, v]) => [t, v]));
      return x.map((t) => m.get(t) ?? null);
    });
    const plot = new uPlot(
      {
        width: el.current.clientWidth,
        height: 230,
        legend: { live: false },
        cursor: { points: { size: 6 } },
        series: [{}, ...lines.map(([, label, stroke]) => ({ label, stroke, width: 2, spanGaps: false, points: { show: false } }))],
        axes: [{ stroke: "#6a6175", grid: { stroke: "#f0e8de" } }, { stroke: "#6a6175", grid: { stroke: "#f0e8de" }, size: 44 }],
      },
      [x, ...ys] as uPlot.AlignedData,
      el.current,
    );
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: 230 }));
    ro.observe(el.current);
    return () => {
      ro.disconnect();
      plot.destroy();
    };
  }, [q.data]);

  if (q.isError) {
    const e = q.error;
    return <div className="note">{e instanceof ApiError && e.status === 503 ? "Latency needs the metrics store (vmauth_url); not configured on this API." : `Latency not available: ${e.message}`}</div>;
  }
  if (q.isPending) return <div className="note" role="status">Loading latency…</div>;
  const empty = lines.every(([m]) => !(q.data.Series[m]?.length));
  if (empty) return <div className="note">No samples from Aria for this VM in the last {range}.</div>;
  return <div ref={el} className="fadein" role="img" aria-label={`Latency of ${name}, last ${range}`} />;
}
