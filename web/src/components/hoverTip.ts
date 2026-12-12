// hoverTip: one hover read-out for every uPlot chart (Gilad, Dec 12: "a graph with numbers I can move and see",
// and "when I see a number the other graphs and the page move"). A small box floats INSIDE the plot (in uPlot's
// .u-over layer, absolutely placed), so it never changes the page's layout: nothing below the chart moves.
// It shows the hovered time and each named line's value there, biggest first, at most `max` lines.
// It sits in the top corner away from the cursor, so it never hides the point being read.
import uPlot from "uplot";

const pad = (n: number) => String(n).padStart(2, "0");

/** HH:MM, with the day when the chart spans more than a day. */
export function tipTime(t: number, spanSec: number): string {
  const d = new Date(t * 1000);
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  return spanSec > 86400 ? `${d.toLocaleDateString("en-GB", { day: "numeric", month: "short" })} ${hm}` : hm;
}

export type TipOpts = {
  /** The value as text, per series index (1-based, uPlot's). */
  fmt: (v: number, i: number) => string;
  /** Leave a series out (bands, usual hi/lo, limits). Default: labels with "usual", "hi", "lo" or empty. */
  skip?: (label: string, i: number) => boolean;
  /** Most lines listed; the rest folds into "+N more". */
  max?: number;
  /** The time text; default tipTime over the chart's span. */
  time?: (t: number) => string;
};

const defaultSkip = (label: string) => !label || /usual|\bhi\b|\blo\b|high$|low$/i.test(label);

export function hoverTip(o: TipOpts): uPlot.Plugin {
  let box: HTMLDivElement | null = null;
  const max = o.max ?? 8;
  const skip = o.skip ?? defaultSkip;
  return {
    hooks: {
      init: (u: uPlot) => {
        box = document.createElement("div");
        box.className = "u-tip";
        box.setAttribute("aria-hidden", "true");
        box.style.display = "none";
        u.over.appendChild(box);
      },
      setCursor: (u: uPlot) => {
        if (!box) return;
        const idx = u.cursor.idx;
        const xs = u.data[0] as number[];
        if (idx == null || xs[idx] == null || (u.cursor.left ?? -1) < 0) { box.style.display = "none"; return; }
        const rows: { v: number; html: string }[] = [];
        u.series.forEach((s, i) => {
          if (i === 0 || s.show === false) return;
          const label = typeof s.label === "string" ? s.label : "";
          if (skip(label, i)) return;
          const v = (u.data[i] as (number | null | undefined)[])[idx];
          if (v == null || !Number.isFinite(v)) return;
          const c = typeof s.stroke === "string" ? s.stroke : "#6a6175";
          rows.push({ v, html: `<li><em class="u-sw" style="background:${c}"></em><span>${esc(label)}</span><b>${esc(o.fmt(v, i))}</b></li>` });
        });
        if (!rows.length) { box.style.display = "none"; return; }
        rows.sort((a, b) => b.v - a.v);
        const span = xs.length > 1 ? xs[xs.length - 1] - xs[0] : 0;
        const t = o.time ? o.time(xs[idx]) : tipTime(xs[idx], span);
        const more = rows.length > max ? `<li class="u-tip-more">+${rows.length - max} more</li>` : "";
        box.innerHTML = `<div class="u-tip-t">${esc(t)}</div><ul>${rows.slice(0, max).map((r) => r.html).join("")}${more}</ul>`;
        box.style.display = "block";
        // The corner away from the cursor: right half of the plot -> box on the left, and back.
        const right = (u.cursor.left ?? 0) < u.over.clientWidth / 2;
        box.style.left = right ? "" : "6px";
        box.style.right = right ? "6px" : "";
      },
    },
  };
}

function esc(s: string): string {
  return s.replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]!));
}
