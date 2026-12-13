import { RangePicker, rangeWords, useChartRange } from "../components/RangePicker";
import "uplot/dist/uPlot.min.css";
import { ErrText } from "./ErrText";
import { useEffect, useRef, useState } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { ApiError, api, rateBytes, fmtDayMonth, num, qs, type PortHistory } from "../api";
import { fitAxis } from "../axis";

// One switch port's traffic (docs/fabric-pages.md): Rx and Tx in bytes/s on the left,
// link use and TxWait in % on the right. Same look as LatencyChart.
const HEIGHT = 150;
const GRID = () => ({ stroke: gridStroke(), width: 1 });
const AXIS_FONT = "11px Inter, sans-serif";
const RX = "#4b3a9c";
const TX = "#e8902a";
const UTIL = "rgba(30,27,46,.5)";
const WAIT = "#cf3f1c";
const pad = (n: number) => String(n).padStart(2, "0");
const hhmm = (t: number) => { const d = new Date(t * 1000); return `${pad(d.getHours())}:${pad(d.getMinutes())}`; };

/** Bytes per second, short: "1.2 GB/s", "–" for none. */
export function rate(v: number | null | undefined): string {
  return v == null || !(v > 0) ? "–" : rateBytes(v);
}
/** A line rate in bytes/s from a speed ("32G", "256 Gbps"): FC 32G is 3.2 GB/s. 0 when not known. */
const lineRate = (sp: string) => { const m = /(\d+(?:\.\d+)?)/.exec(sp || ""); if (!m) return 0; const g = Number(m[1]); return (g >= 1000 ? g / 1000 : g) * 1e8; };
const pctText = (v: number | null | undefined) => (v == null ? "–" : v >= 10 ? `${v.toFixed(0)}%` : v > 0 ? `${v.toFixed(1)}%` : "0%");

export const portHistQ = (sw: string, port: string, range: string) => ({
  queryKey: ["port-history", sw, port, range],
  queryFn: ({ signal }: { signal: AbortSignal }) => api<PortHistory>(`/api/fabric/port-history${qs({ switch: sw, port, range })}`, signal),
  staleTime: 60_000,
  placeholderData: keepPreviousData,
});

export function PortTraffic({ sw, port }: { sw: string; port: string }) {
  const [range, setRange] = useChartRange("24h");
  const q = useQuery(portHistQ(sw, port, range));
  const el = useRef<HTMLDivElement>(null);
  const data = useRef<uPlot.AlignedData | null>(null);
  const [hover, setHover] = useState<number | null>(null);
  // Bumped when new data is drawn, so the legend's "now" values show without waiting for a hover.
  const [, setDrawn] = useState(0);
  const d = q.data;
  // Empty only when no line has samples: a source with busy and TxWait but no byte counters still draws them.
  const empty = !!d && !d.Rx.length && !d.Tx.length && !d.Util.length && !(d.TxWait ?? []).length && !(d.CRC ?? []).length;

  useEffect(() => {
    if (!d || empty || !el.current) return;
    const ts = new Set<number>();
    for (const l of [d.Rx, d.Tx, d.Util, d.TxWait]) for (const [t] of l) ts.add(t);
    const x = [...ts].sort((a, b) => a - b);
    const align = (pts: [number, number][]) => { const m = new Map(pts); return x.map((t) => m.get(t) ?? null); };
    data.current = [x, align(d.Rx), align(d.Tx), align(d.Util), align(d.TxWait)] as uPlot.AlignedData;
    setHover(null);
    setDrawn((n) => n + 1);
    const multiDay = x.length > 1 && x[x.length - 1] - x[0] > 2 * 86400;
    const plot = new UPlot24(
      {
        width: el.current.clientWidth,
        height: HEIGHT,
        legend: { show: false },
        cursor: { points: { size: 6 } },
        scales: { pct: { range: (_u, _lo, hi) => [0, Math.max(10, Math.min(100, Math.ceil((hi || 0) / 10) * 10))] } },
        series: [
          {},
          { label: "Rx", stroke: RX, width: 1.5, fill: "rgba(75,58,156,.07)", points: { show: false } },
          { label: "Tx", stroke: TX, width: 1.5, points: { show: false } },
          { label: "Busy", stroke: UTIL, width: 1, dash: [4, 3], scale: "pct", points: { show: false } },
          { label: "TxWait", stroke: WAIT, width: 1, scale: "pct", points: { show: false } },
        ],
        axes: [
          { stroke: "#6a6175", font: AXIS_FONT, grid: GRID(), ticks: { show: false }, size: 28,
            values: (_u: uPlot, splits: number[]) => splits.map((t) => (multiDay ? (new Date(t * 1000).getHours() === 0 ? fmtDayMonth(t * 1000) : hhmm(t)) : hhmm(t))).map((l, i, a) => (i > 0 && l === a[i - 1] ? "" : l)) },
          { stroke: "#6a6175", font: AXIS_FONT, grid: GRID(), ticks: { show: false }, size: fitAxis(62), values: (_u: uPlot, s: number[]) => s.map((v) => (v > 0 ? rateBytes(v) : "0")) },
          { scale: "pct", side: 1, stroke: "#6a6175", font: AXIS_FONT, grid: { show: false }, ticks: { show: false }, size: fitAxis(38), values: (_u: uPlot, s: number[]) => s.map((v) => `${v}%`) },
        ],
        hooks: { setCursor: [(u) => setHover(u.cursor.idx ?? null)] },
      },
      data.current,
      el.current,
    );
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: HEIGHT }));
    ro.observe(el.current);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [d, empty]);

  const picker = (
    <RangePicker value={range} onChange={setRange} className="pt-rng" />
  );
  if (q.isError) {
    const e = q.error;
    return <div className="pt-wrap"><div className="pt-head"><b>Traffic</b>{picker}</div><p className="note">{e instanceof ApiError && e.status === 503 ? "Traffic needs the metrics store; not configured on this API." : `Traffic not available: ${e.message}`}</p></div>;
  }
  const crc = d ? d.CRC.reduce((s, [, v]) => s + v, 0) : 0;
  const cur = data.current;
  const last = cur ? cur[0].length - 1 : -1;
  const idx = hover ?? (last >= 0 ? last : null);
  const val = (i: number) => {
    if (!cur || idx == null) return null;
    if (hover != null) return (cur[i][idx] as number | null) ?? null;
    const ys = cur[i] as (number | null)[];
    for (let k = ys.length - 1; k >= 0; k--) if (ys[k] != null) return ys[k];
    return null;
  };
  const at = idx != null && cur ? (cur[0][idx] as number | undefined) : undefined;
  const peak = (l: [number, number][]) => l.reduce((m, [, v]) => Math.max(m, v), 0);
  return (
    <div className={`pt-wrap${q.isPlaceholderData ? " stale" : ""}`} aria-busy={q.isPlaceholderData}>
      <div className="pt-head">
        <b>Traffic</b>
        {d && !empty && <span className="note">peak Rx {rate(peak(d.Rx))} · Tx {rate(peak(d.Tx))}{d.Util.length ? ` · ${pctText(peak(d.Util))} busy` : ""}{lineRate(d.Speed) > 0 ? ` of ${rate(lineRate(d.Speed))}${/port-channel/i.test(port) ? " (its links that are up together; Rx and Tx are their sum)" : ""}` : ""}</span>}
        {picker}
      </div>
      {q.isPending ? <div className="skel" style={{ height: HEIGHT + 22 }} role="status" aria-label="Loading traffic" /> : empty ? (
        <p className="note pt-empty">No traffic samples for {port} in the last {rangeWords(range)}.</p>
      ) : (
        <>
          <ul className="lat-legend" aria-label="Legend">
            <li><span className="lat-sw" style={{ borderTop: `2px solid ${RX}` }} aria-hidden="true" />Rx<b>{rate(val(1))}</b></li>
            <li><span className="lat-sw" style={{ borderTop: `2px solid ${TX}` }} aria-hidden="true" />Tx<b>{rate(val(2))}</b></li>
            {d!.Util.length > 0 && <li title="Link use: the busier direction, share of line rate"><span className="lat-sw" style={{ borderTop: `1px dashed ${UTIL}` }} aria-hidden="true" />Busy<b>{pctText(val(3))}</b></li>}
            {d!.TxWait.length > 0 && <li title="Time the port had frames to send and no credits"><span className="lat-sw" style={{ borderTop: `1px solid ${WAIT}` }} aria-hidden="true" />TxWait<b>{pctText(val(4))}</b></li>}
            <li title={`CRC errors in the last ${rangeWords(range)}`}>CRC errors<b className={crc > 0 ? "crit" : undefined}>{crc > 0 ? num(Math.round(crc)) : "none"}</b></li>
            {linkCounters(d!, range).map((c) => <li key={c.label} title={c.title}>{c.label}<b className="crit">{c.text}</b></li>)}
            {at != null && <li className="lat-at">{hover == null ? "now" : d!.End - d!.Start > 86400 ? `${fmtDayMonth(at * 1000)} ${hhmm(at)}` : hhmm(at)}</li>}
          </ul>
          <div ref={el} className="lat-plot pt-plot" role="img" aria-label={`Traffic of ${port}, last ${rangeWords(range)}`} onMouseLeave={() => setHover(null)} />
        </>
      )}
      {d?.Errors?.length ? <p className="note warn">Some lines are missing: <ErrText list={d.Errors} /></p> : null}
    </div>
  );
}

/** The link counters a port counted in the range (timeout discards, link resets, FEC, DIRL), with when they began. */
function linkCounters(d: PortHistory, range: string): { label: string; text: string; title: string }[] {
  const out: { label: string; text: string; title: string }[] = [];
  const since = (l: [number, number][], bad: (v: number) => boolean) => { const p = l.find(([, v]) => bad(v)); return p ? ` since ${hhmm(p[0])}` : ""; };
  const sum = (l: [number, number][]) => l.reduce((s, [, v]) => s + v, 0);
  for (const [label, l, title] of [
    ["Timeout discards", d.Discards, "Frames the switch dropped after they waited past the drop timeout"],
    ["Link resets", d.LinkResets, "Times the link re-initialised (OLS, LRR, link failure)"],
    ["FEC corrected", d.FEC, "Blocks forward error correction fixed: a weakening optic or cable shows here before CRC"],
  ] as [string, [number, number][] | undefined, string][]) {
    if (l?.length && sum(l) > 0) out.push({ label, text: `${num(Math.round(sum(l)))}${since(l, (v) => v > 0)}`, title: `${title}, last ${rangeWords(range)}` });
  }
  if (d.DIRL?.length) {
    const low = d.DIRL.reduce((m, [, v]) => Math.min(m, v), 100);
    out.push({ label: "DIRL rate", text: `${Math.round(low)}%${since(d.DIRL, (v) => v < 100)}`, title: "Lowest rate DIRL let the port run at (% of line rate)" });
  }
  return out;
}
