// "Definition changed" markers on charts (docs/definition-changes.md): a source upgrade
// that changed how a number is computed. A solid vertical line with its text, so a step at
// that moment reads as "not real". Shared by the latency chart, the object pages and Capacity.
import uPlot from "uplot";
import { queryOptions, useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, fmtDateTime, type DefChangesResp, type DefMarker } from "../api";

/** What a chart needs of a marker. */
export type DefMark = { At: string; Text: string; ID?: string };

export const defChangesQ = () =>
  queryOptions({ queryKey: ["defchanges"], queryFn: ({ signal }) => api<DefChangesResp>("/api/defchanges", signal), staleTime: 5 * 60_000, retry: false });

/** The platform of an object page kind or a device ("pmax-sg" -> powermax). */
export function defPlatform(kind: string): string {
  if (/^(pmax|powermax|sg|dev)/.test(kind)) return "powermax";
  if (/^(netapp|ontap|na-)/.test(kind)) return "ontap";
  if (/^(pflex|powerflex)/.test(kind)) return "powerflex";
  return "";
}

/** Active markers (marked or expected, not dismissed) of one system, optionally one family. */
export function useDefMarks(platform: string, system: string | undefined, family?: DefMarker["Family"]): DefMarker[] {
  const q = useQuery({ ...defChangesQ(), enabled: !!platform && !!system });
  if (!q.data || !system) return [];
  return q.data.Markers.filter((m) => !m.Dismissed && (m.Status === "marked" || m.Status === "expected") && m.Platform === platform && m.System === system && (!family || m.Family === family));
}

/** The uPlot plugin: a solid ink line at each marker in range, labelled on a white chip at the bottom. */
export function defMarkPlugin(marks: DefMark[]): uPlot.Plugin {
  return {
    hooks: {
      draw: (u) => {
        if (!marks.length) return;
        const ctx = u.ctx;
        const r = devicePixelRatio;
        const [x0, x1] = [u.scales.x.min ?? 0, u.scales.x.max ?? 0];
        ctx.save();
        ctx.font = `600 ${11 * r}px Inter, sans-serif`;
        for (const m of marks) {
          const t = Date.parse(m.At) / 1000;
          if (!(t >= x0 && t <= x1)) continue;
          const x = Math.round(u.valToPos(t, "x", true));
          ctx.strokeStyle = "#1e1b2e";
          ctx.lineWidth = 1.5 * r;
          ctx.setLineDash([]);
          ctx.beginPath();
          ctx.moveTo(x, u.bbox.top);
          ctx.lineTo(x, u.bbox.top + u.bbox.height);
          ctx.stroke();
          const label = "definition changed";
          const pad = 4 * r;
          const w = ctx.measureText(label).width + 2 * pad;
          const h = 16 * r;
          const right = x + w + 4 * r <= u.bbox.left + u.bbox.width;
          const lx = right ? x + 4 * r : x - w - 4 * r;
          const ly = u.bbox.top + u.bbox.height - h - 4 * r;
          ctx.fillStyle = "rgba(255,255,255,.92)";
          ctx.fillRect(lx, ly, w, h);
          ctx.fillStyle = "#1e1b2e";
          ctx.textAlign = "left";
          ctx.textBaseline = "middle";
          ctx.fillText(label, lx + pad, ly + h / 2);
        }
        ctx.restore();
      },
    },
  };
}

/** The line under a chart: each marker's text, with a link to the list. */
export function DefMarkNote({ marks }: { marks: DefMark[] }) {
  if (!marks.length) return null;
  return (
    <p className="note def-note">
      <span className="def-sw" aria-hidden="true" />
      <span>
        {marks.map((m, i) => <span key={m.ID ?? i}>{i > 0 && "; "}{fmtDateTime(m.At)}: {m.Text}</span>)}.{" "}
        <Link to="/defchanges">Definition changes</Link>
      </span>
    </p>
  );
}
