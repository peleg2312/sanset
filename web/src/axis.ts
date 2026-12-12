// Chart y-axes sized to their labels (UX audit leftover: "00,000 MB/s" on switch and fabric
// totals). Every uPlot chart's value axis uses fitAxis so a six-digit label is never cut, and
// the shared object charts write big rates in k/M units (120 GB/s, not 119,872 MB/s).

/** The widest of the labels in px, from a canvas when there is one, else ~6.5 px a character. */
export function labelWidth(labels: readonly (string | null | undefined)[], font: string): number {
  let longest = "";
  for (const l of labels) if (l && l.length > longest.length) longest = l;
  if (!longest) return 0;
  const ctx = measureCtx();
  if (ctx) {
    ctx.font = font;
    let w = 0;
    for (const l of labels) if (l) w = Math.max(w, ctx.measureText(l).width);
    return w;
  }
  return longest.length * 6.5;
}

let ctxCache: CanvasRenderingContext2D | null | undefined;
function measureCtx(): CanvasRenderingContext2D | null {
  if (ctxCache !== undefined) return ctxCache;
  ctxCache = typeof document !== "undefined" ? document.createElement("canvas").getContext("2d") : null;
  return ctxCache;
}

interface AxisLike { font?: unknown; ticks?: { show?: boolean; size?: number }; gap?: number; _size?: number }
interface PlotLike { axes: AxisLike[] }

/** A uPlot axis `size` that fits the widest tick label, never under min px. */
export function fitAxis(min = 40, font = "12px system-ui, sans-serif") {
  return (self: PlotLike, values: string[] | null, axisIdx: number, cycleNum: number): number => {
    const ax = self.axes[axisIdx] ?? {};
    if (cycleNum > 1 && ax._size) return ax._size;
    // After init uPlot keeps the axis font as [css, px] scaled by the pixel ratio.
    const f = Array.isArray(ax.font) ? unscale(String(ax.font[0])) : typeof ax.font === "string" ? ax.font : font;
    const tick = ax.ticks?.show === false ? 0 : ax.ticks?.size ?? 10;
    const w = labelWidth(values ?? [], f);
    return Math.max(min, Math.ceil(w + tick + (ax.gap ?? 5) + 6));
  };
}

function unscale(css: string): string {
  const r = typeof devicePixelRatio === "number" && devicePixelRatio > 0 ? devicePixelRatio : 1;
  return css.replace(/(\d+(?:\.\d+)?)px/, (_m, n) => `${Math.round((Number(n) / r) * 10) / 10}px`);
}

/** A rate in MB/s for an axis tick: k/M units past four digits (120 GB/s, 1.2 TB/s). */
export function axisMBs(v: number): string {
  const a = Math.abs(v);
  if (a >= 1e6) return `${trim(v / 1e6)} TB/s`;
  if (a >= 1e3) return `${trim(v / 1e3)} GB/s`;
  return `${a < 10 && v !== 0 ? v.toFixed(1) : Math.round(v)} MB/s`;
}

function trim(v: number): string {
  return Math.abs(v) >= 100 ? `${Math.round(v)}` : v.toFixed(1).replace(/\.0$/, "");
}

/** A uPlot time axis in 24 h ("15:00"), a day ("12 Dec") at midnight when the splits span over two days.
 * uPlot's own default reads "3pm" with a "12/12/26" date under it (UX rule: 24 h times). */
export const xAxis24 = {
  values: (_u: unknown, splits: number[]) => {
    const multiDay = splits.length > 1 && splits[splits.length - 1] - splits[0] > 2 * 86400;
    const p = (n: number) => String(n).padStart(2, "0");
    return splits.map((t) => {
      const d = new Date(t * 1000);
      if (multiDay && d.getHours() === 0 && d.getMinutes() === 0) return d.toLocaleDateString("en-GB", { day: "numeric", month: "short" });
      return `${p(d.getHours())}:${p(d.getMinutes())}`;
    }).map((l, i, a) => (i > 0 && l === a[i - 1] ? "" : l));
  },
};
