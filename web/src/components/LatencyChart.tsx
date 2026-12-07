import "uplot/dist/uPlot.min.css";
import { useEffect, useRef } from "react";
import uPlot from "uplot";
import { useQuery } from "@tanstack/react-query";
import { api, ApiError, enc, qs, type Change, type Latency } from "../api";

const lines: [string, string, string][] = [
  ["sanset_vm_write_latency_ms", "Write latency, ms", "#cf3f1c"],
  ["sanset_vm_read_latency_ms", "Read latency, ms", "#4b3a9c"],
  ["sanset_vm_write_latency_peak_ms", "Write peak (20 s), ms", "#e8902a"],
];

// changeMarks draws a dashed line at each change on the VM's path, so a
// latency step can be read against what changed just before it.
function changeMarks(marks: Change[]): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        const ctx = u.ctx;
        const [x0, x1] = [u.scales.x.min ?? 0, u.scales.x.max ?? 0];
        ctx.save();
        ctx.strokeStyle = "#8a5a00";
        ctx.fillStyle = "#8a5a00";
        ctx.lineWidth = 1.5 * devicePixelRatio;
        ctx.setLineDash([5 * devicePixelRatio, 4 * devicePixelRatio]);
        ctx.font = `600 ${11 * devicePixelRatio}px Inter, sans-serif`;
        const seen = new Set<number>();
        for (const m of marks) {
          const t = Date.parse(m.At) / 1000;
          if (t < x0 || t > x1 || seen.has(t)) continue;
          seen.add(t);
          const x = Math.round(u.valToPos(t, "x", true));
          ctx.beginPath();
          ctx.moveTo(x, u.bbox.top);
          ctx.lineTo(x, u.bbox.top + u.bbox.height);
          ctx.stroke();
          ctx.fillText("change", x + 4 * devicePixelRatio, u.bbox.top + 12 * devicePixelRatio);
        }
        ctx.restore();
      },
    },
  };
}

const noMarks: Change[] = [];

export function LatencyChart({ vc, name, range, marks = noMarks }: { vc: string; name: string; range: string; marks?: Change[] }) {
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
        plugins: [changeMarks(marks)],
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
  }, [q.data, marks]);

  if (q.isError) {
    const e = q.error;
    return <div className="note">{e instanceof ApiError && e.status === 503 ? "Latency needs the metrics store (vmauth_url); not configured on this API." : `Latency not available: ${e.message}`}</div>;
  }
  if (q.isPending) return <div className="note" role="status">Loading latency…</div>;
  const empty = lines.every(([m]) => !(q.data.Series[m]?.length));
  if (empty) return <div className="note">No samples from Aria for this VM in the last {range}.</div>;
  const shown = visibleMarks(marks, q.data);
  return (
    <>
      <div ref={el} className="fadein" role="img" aria-label={`Latency of ${name}, last ${range}`} />
      {shown.length > 0 && (
        <p className="note chg-marks">
          <span className="chg-dash" aria-hidden="true" />
          <span>
            Changes on this VM's path: {shown.slice(0, 3).map((m) => `${new Date(m.At).toLocaleString(undefined, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })} ${m.Action}`).join("; ")}
            {shown.length > 3 ? ` and ${shown.length - 3} more` : ""}. Details under What changed.
          </span>
        </p>
      )}
    </>
  );
}

function visibleMarks(marks: Change[], d: Latency): Change[] {
  let lo = Infinity;
  let hi = -Infinity;
  for (const ss of Object.values(d.Series)) for (const s of ss) for (const [t] of s.Points) { lo = Math.min(lo, t); hi = Math.max(hi, t); }
  return marks.filter((m) => { const t = Date.parse(m.At) / 1000; return t >= lo && t <= hi; });
}
