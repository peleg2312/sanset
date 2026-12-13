import "./storage.css";
import "./capgraphs.css";
import "uplot/dist/uPlot.min.css";
import { useEffect, useMemo, useRef, useState } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayLabel, bytes, fmtDateTime, fmtDayMonth, num, qs } from "../api";
import { CAP_RANGES, changes, enoughHistory, entities, histSpan, sumSeries, type CapEntity, type CapHist, type CapMeasure } from "../data/caphist";
import { useUrlState } from "../components/urlState";
import { Select } from "../components/Select";
import { Chips } from "../components/Chips";
import { ErrLine, Failed, Loading } from "../components/Status";
import { ErrText } from "../components/ErrText";
import { ArrayLink } from "../components/ArrayLink";
import { hoverTip } from "../components/hoverTip";
import { fitAxis } from "../axis";
import { poolHref } from "../links";

// Capacity graphs: pick a system (PowerMax array, NetApp cluster, PowerFlex system, VAST cluster),
// then all or some of its pools, and a range from 1 day to 1 year. Used, size, subscribed, written by
// hosts, snapshots and data reduction over time, growth per day, and the pools compared.
// Stored numbers only (GET /api/capacity/history): no array is asked anything.

const PLAT: Record<string, { name: string; system: string; pool: string; pools: string }> = {
  powermax: { name: "PowerMax", system: "array", pool: "SRP", pools: "SRPs" },
  ontap: { name: "NetApp", system: "cluster", pool: "aggregate", pools: "aggregates" },
  powerflex: { name: "PowerFlex", system: "system", pool: "storage pool", pools: "storage pools" },
  vast: { name: "VAST", system: "cluster", pool: "pool", pools: "pools" },
};
const sysName = (plat: string, a: string) => (plat === "powermax" ? arrayLabel(a) : `${PLAT[plat]?.name ?? plat} ${a}`);
const b0 = (n: number) => (n === 0 ? "0 B" : bytes(n));
const signed = (n: number) => (Math.abs(n) < 1 ? "0 B" : `${n > 0 ? "+" : "−"}${bytes(Math.abs(n))}`);

// The space lines, in the vendors' words; colour and dash keep them apart without colour alone.
const LINES: { m: CapMeasure; label: (p: string) => string; color: string; width: number; dash?: number[]; fill?: string; note: string }[] = [
  { m: "used", label: () => "Used", color: "#1e1b2e", width: 2, fill: "rgba(30,27,46,0.07)", note: "Physical space taken on the pool, after data reduction." },
  { m: "total", label: (p) => (p === "powermax" || p === "powerflex" ? "Usable" : "Size"), color: "#6a6175", width: 1.5, note: "The pool's usable size." },
  { m: "subscribed", label: () => "Subscribed", color: "#4b3a9c", width: 1.5, dash: [6, 4], note: "Size given out to hosts (thin): every volume's full size." },
  { m: "allocated", label: () => "Written by hosts", color: "#e8902a", width: 1.5, dash: [2, 3], note: "What hosts wrote before data reduction (Unisphere allocated)." },
  { m: "snapshot", label: () => "Snapshots", color: "#00a888", width: 1.5, note: "Space held by snapshots." },
];
// Compare: one hue per pool, in a fixed order (never cycled). Past 7 pools the rest are left out and said so.
const HUES = ["#257de0", "#f47230", "#00a888", "#d28e05", "#e24d8b", "#008a17", "#6a4ce2"];

const AXIS = { stroke: "#6a6175", font: "11px Inter, sans-serif", grid: { stroke: gridStroke, width: 1 }, ticks: { show: false } };

/** Tick times on whole hours, days or months (local), as many as fit at ~80 px apart. */
export function timeTicks(min: number, max: number, width: number): number[] {
  const fit = Math.max(2, Math.floor(width / 80));
  const span = max - min;
  const out: number[] = [];
  if (span <= 2 * 86400) {
    const k = [1, 2, 3, 4, 6, 12, 24].find((h) => span / (h * 3600) <= fit) ?? 24;
    const d = new Date(min * 1000); d.setMinutes(0, 0, 0);
    for (let t = d.getTime() / 1000; t <= max; t += 3600) if (t >= min && new Date(t * 1000).getHours() % k === 0) out.push(t);
    return out;
  }
  if (span <= 120 * 86400) {
    const k = [1, 2, 3, 7, 14, 30].find((n) => span / (n * 86400) <= fit) ?? 30;
    const d = new Date(min * 1000); d.setHours(0, 0, 0, 0);
    let i = 0;
    for (; d.getTime() / 1000 <= max; d.setDate(d.getDate() + 1)) {
      const t = d.getTime() / 1000;
      if (t >= min && (k === 7 ? d.getDay() === 1 : k === 14 ? d.getDay() === 1 && i++ % 2 === 0 : k === 30 ? d.getDate() === 1 : (d.getDate() - 1) % k === 0 && d.getDate() < 30)) out.push(t);
    }
    return out;
  }
  const k = [1, 2, 3, 6].find((n) => span / (n * 30 * 86400) <= fit) ?? 6;
  const d = new Date(min * 1000); d.setHours(0, 0, 0, 0); d.setDate(1);
  for (; d.getTime() / 1000 <= max; d.setMonth(d.getMonth() + 1)) if (d.getTime() / 1000 >= min && d.getMonth() % k === 0) out.push(d.getTime() / 1000);
  return out;
}

function timeAxis(_step: number, span: number): uPlot.Axis {
  return {
    ...AXIS, space: 70,
    splits: (u, _i, mn, mx) => timeTicks(mn, mx, u.bbox.width / uPlot.pxRatio),
    values: (_u, ts) => ts.map((t) => {
      const d = new Date(t * 1000);
      if (span <= 2 * 86400) return `${String(d.getHours()).padStart(2, "0")}:00`;
      return span > 120 * 86400 ? d.toLocaleDateString("en-GB", { month: "short", year: "numeric" }) : fmtDayMonth(d);
    }),
  };
}
const tipTimeFor = (span: number) => (t: number) => {
  const d = new Date(t * 1000);
  const day = fmtDayMonth(d);
  return span <= 2 * 86400 ? `${day} ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}` : day;
};

type Line = { label: string; color: string; width: number; dash?: number[]; fill?: string; values: (number | null)[]; show?: boolean };

/** One uPlot line chart that fills its box and redraws on resize. */
function LineChart({ t, lines, fmt, height, y0, label, span, step }: {
  t: number[]; lines: Line[]; fmt: (v: number) => string; height: number; y0?: boolean; label: string; span: number; step: number;
}) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current || t.length < 2 || !lines.length) return;
    const box = el.current;
    const plot = new UPlot24({
      width: box.clientWidth || 600, height,
      legend: { show: false },
      cursor: { points: { size: 6 }, drag: { x: false, y: false } },
      series: [{}, ...lines.map((l) => ({ label: l.label, stroke: l.color, width: l.width, dash: l.dash, fill: l.fill, show: l.show !== false, points: { show: false }, spanGaps: true }))],
      scales: { x: { time: false }, y: y0 ? { range: (_u, _mn, mx): uPlot.Range.MinMax => [0, (mx || 1) * 1.05] } : { range: (_u, mn, mx): uPlot.Range.MinMax => { const pad = Math.max((mx - mn) * 0.15, Math.abs(mx) * 0.01, 0.01); return [mn - pad, mx + pad]; } } },
      axes: [timeAxis(step, span), { ...AXIS, size: fitAxis(56), values: (_u, vs) => vs.map((v) => fmt(v)) }],
      plugins: [hoverTip({ fmt: (v) => fmt(v), skip: () => false, time: tipTimeFor(span) })],
    }, [t, ...lines.map((l) => l.values)] as uPlot.AlignedData, box);
    const ro = new ResizeObserver(() => plot.setSize({ width: box.clientWidth, height }));
    ro.observe(box);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [t, lines, fmt, height, y0, span, step]);
  return <div ref={el} className="cg-plot" style={{ height }} role="img" aria-label={label} />;
}

/** Bars of the change per day (or hour): up in ink, down in grey. */
function ChangeBars({ rows, span, label }: { rows: [number, number][]; span: number; label: string }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current || rows.length < 1) return;
    const box = el.current, h = 190;
    const x = rows.map((r) => r[0]);
    const up = rows.map((r) => (r[1] >= 0 ? r[1] : null));
    const down = rows.map((r) => (r[1] < 0 ? r[1] : null));
    const bars = uPlot.paths.bars!({ size: [0.7, 24], gap: 2, radius: 0.15 });
    const plot = new UPlot24({
      width: box.clientWidth || 400, height: h, legend: { show: false },
      cursor: { points: { show: false }, drag: { x: false, y: false } },
      series: [{}, { label: "Grew", fill: "#463c55", stroke: "#463c55", width: 0, paths: bars, points: { show: false } },
        { label: "Shrank", fill: "#b9adbf", stroke: "#b9adbf", width: 0, paths: bars, points: { show: false } }],
      scales: { x: { time: false, range: (_u, mn, mx): uPlot.Range.MinMax => { const pad = rows.length > 1 ? (mx - mn) / (rows.length - 1) / 2 : 43200; return [mn - pad, mx + pad]; } },
        y: { range: (_u, mn, mx): uPlot.Range.MinMax => [Math.min(0, mn) * 1.1, Math.max(0, mx) * 1.1 || 1] } },
      axes: [timeAxis(rows.length > 1 ? rows[1][0] - rows[0][0] : 86400, span), { ...AXIS, size: fitAxis(56), values: (_u, vs) => vs.map((v) => signed(v)) }],
      plugins: [hoverTip({ fmt: (v) => signed(v), skip: () => false, time: tipTimeFor(span) })],
    }, [x, up, down] as uPlot.AlignedData, box);
    const ro = new ResizeObserver(() => plot.setSize({ width: box.clientWidth, height: h }));
    ro.observe(box);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [rows, span]);
  if (!rows.length) return <div className="note">Not enough history in this range yet.</div>;
  return <div ref={el} className="cg-plot" style={{ height: 190 }} role="img" aria-label={label} />;
}

/** Space over time with under two numbers in the range: a message, not an empty grid. */
function NoLine({ first }: { first: number | null }) {
  return (
    <div className="cg-none">
      <b>Not enough history to draw yet.</b>
      <span className="note">{first ? `SANset has numbers since ${fmtDateTime(first * 1000)}. ` : "No numbers stored in this range yet. "}The line appears with the second reading; try 1d for the last hours.</span>
    </div>
  );
}

function Tile({ k, v, sub, title }: { k: string; v: string; sub?: string; title?: string }) {
  return <div className="cg-tile" title={title}><small>{k}</small><b>{v}</b>{sub && <span>{sub}</span>}</div>;
}

type Sort = "grew" | "full" | "used" | "name";

export function GraphsView() {
  const [s, set] = useUrlState({ plat: "", sys: "", pools: "", range: "30d", show: "total", sort: "grew" });
  // The systems and their pools, and the top growers: every pool's used and size (one cached answer).
  const allQ = useQuery({ queryKey: ["caphist", s.range, "", ""], queryFn: ({ signal }) => api<CapHist>(`/api/capacity/history${qs({ range: s.range })}`, signal), placeholderData: keepPreviousData, staleTime: 60_000 });
  const sysQ = useQuery({
    queryKey: ["caphist", s.range, s.plat, s.sys], enabled: !!(s.plat && s.sys), placeholderData: keepPreviousData, staleTime: 60_000,
    queryFn: ({ signal }) => api<CapHist>(`/api/capacity/history${qs({ range: s.range, platform: s.plat, array: s.sys })}`, signal),
  });
  const all = allQ.data;
  const plats = useMemo(() => Object.keys(PLAT).filter((p) => all?.Pools.some((x) => x.Platform === p)), [all]);
  const systems = useMemo(() => {
    const m = new Map<string, { plat: string; array: string; pools: number }>();
    for (const p of all?.Pools ?? []) {
      if (s.plat && p.Platform !== s.plat) continue;
      const k = `${p.Platform}/${p.Array}`;
      m.set(k, { plat: p.Platform, array: p.Array, pools: (m.get(k)?.pools ?? 0) + 1 });
    }
    return [...m.values()];
  }, [all, s.plat]);

  const picked = !!(s.plat && s.sys);
  const data = picked ? (sysQ.data && sysQ.data.Array === s.sys ? sysQ.data : undefined) : all;
  const ents = useMemo(() => {
    if (!data) return [];
    const es = entities(data, !picked);
    return picked ? es : es.filter((e) => !s.plat || e.Platform === s.plat);
  }, [data, picked, s.plat]);
  const chosen = useMemo(() => {
    const want = new Set(s.pools.split(",").filter(Boolean));
    return picked && want.size ? ents.filter((e) => want.has(e.Name)) : ents;
  }, [ents, s.pools, picked]);
  const n = data?.T.length ?? 0;
  const sum = useMemo(() => sumSeries(chosen, n), [chosen, n]);

  if (allQ.isPending) return <Loading what="capacity history" />;
  if (allQ.isError) return <Failed error={allQ.error} />;
  if (!all || !all.Pools.length) return <div className="pn"><div className="empty">No pool numbers stored yet. PowerMax fills in hourly; NetApp, PowerFlex and VAST within minutes.</div></div>;

  const words = PLAT[s.plat] ?? { name: "", system: "system", pool: "pool", pools: "pools" };
  const span = data && data.T.length ? data.T[data.T.length - 1] - data.T[0] + data.Step : 86400;
  const rangeWord = CAP_RANGES.find((r) => r[0] === s.range)?.[1] ?? s.range;
  const errs = [...(allQ.data?.Errors ?? []), ...(picked ? sysQ.data?.Errors ?? [] : [])];
  const pickSys = (plat: string, array: string) => set({ plat, sys: array, pools: "" });

  return (
    <>
      {errs.length ? <ErrLine onRetry={() => { void allQ.refetch(); void sysQ.refetch(); }}>Could not read <ErrText list={errs} sep=", " />.</ErrLine> : null}
      <section className="pn st-bar cg-bar" aria-label="What to draw">
        <Select size="sm" label="Platform" value={s.plat} onChange={(v) => set({ plat: v, sys: "", pools: "" })}
          options={[{ value: "", label: "Every platform" }, ...plats.map((p) => ({ value: p, label: PLAT[p].name }))]} />
        <Select size="sm" label={`${words.system[0].toUpperCase()}${words.system.slice(1)}`} value={picked ? `${s.plat}/${s.sys}` : ""} search
          onChange={(v) => { if (!v) return set({ sys: "", pools: "" }); const [p, ...a] = v.split("/"); pickSys(p, a.join("/")); }}
          options={[{ value: "", label: s.plat ? `Every ${words.name} ${words.system}` : "Every system" },
            ...systems.map((x) => ({ value: `${x.plat}/${x.array}`, label: `${sysName(x.plat, x.array)} (${x.pools} ${x.pools === 1 ? PLAT[x.plat].pool : PLAT[x.plat].pools})` }))]} />
        <div className="seg sm cg-range" role="group" aria-label="Time range">
          {CAP_RANGES.map(([k, w]) => <button key={k} type="button" aria-pressed={s.range === k} title={w} onClick={() => set({ range: k })}>{k}</button>)}
        </div>
        <div className="seg sm st-push" role="group" aria-label="Chart">
          <button type="button" aria-pressed={s.show === "total"} onClick={() => set({ show: "total" })}>{picked ? "Together" : "Total"}</button>
          <button type="button" aria-pressed={s.show === "compare"} onClick={() => set({ show: "compare" })}>Compare {picked ? words.pools : "systems"}</button>
        </div>
      </section>
      {picked && ents.length > 1 && (
        <section className="pn cg-pools" aria-label={`${words.pools} to draw`}>
          <span className="note">{words.pools[0].toUpperCase() + words.pools.slice(1)}:</span>
          <button type="button" className="ss-chip" aria-pressed={!s.pools} onClick={() => set({ pools: "" })}>All {ents.length}</button>
          <Chips multi label={`Pick ${words.pools}`} value={s.pools} onChange={(v) => set({ pools: v })}
            options={ents.map((e) => ({ value: e.Name, label: e.Name }))} />
        </section>
      )}
      {picked && !data ? (sysQ.isError ? <Failed error={sysQ.error} /> : <Loading what={sysName(s.plat, s.sys)} />) : data && (
        <Body data={data} ents={ents} chosen={chosen} sum={sum} picked={picked} plat={s.plat} sys={s.sys} show={s.show} span={span}
          rangeWord={rangeWord} sort={s.sort as Sort} setSort={(v) => set({ sort: v })} words={words}
          onPick={(e) => (picked ? set({ pools: s.pools.split(",").includes(e.Name) ? s.pools.split(",").filter((x) => x !== e.Name).join(",") : [...s.pools.split(",").filter(Boolean), e.Name].join(",") }) : pickSys(e.Platform, e.Array))} />
      )}
    </>
  );
}

function Body({ data, ents, chosen, sum, picked, plat, sys, show, span, rangeWord, sort, setSort, words, onPick }: {
  data: CapHist; ents: CapEntity[]; chosen: CapEntity[]; sum: Partial<Record<CapMeasure, (number | null)[]>>; picked: boolean; plat: string; sys: string;
  show: string; span: number; rangeWord: string; sort: Sort; setSort: (s: Sort) => void; words: { name: string; system: string; pool: string; pools: string }; onPick: (e: CapEntity) => void;
}) {
  const [hide, setHide] = useState<Record<string, boolean>>({});
  const last = (m: CapMeasure) => { const v = sum[m]; if (!v) return null; for (let i = v.length - 1; i >= 0; i--) if (v[i] != null) return v[i]; return null; };
  const used = last("used") ?? 0, total = last("total") ?? 0, sub = last("subscribed"), alloc = last("allocated"), snap = last("snapshot"), drr = last("drr");
  const grew = chosen.reduce((a, e) => a + e.Grew, 0), perDay = chosen.reduce((a, e) => a + e.PerDay, 0);
  const pct = total > 0 ? (used / total) * 100 : null;
  const thePlat = plat || (chosen.length && chosen.every((e) => e.Platform === chosen[0].Platform) ? chosen[0].Platform : "");
  const what = picked
    ? `${sysName(plat, sys)}${chosen.length === ents.length ? `, all ${ents.length} ${ents.length === 1 ? words.pool : words.pools}` : `, ${chosen.length === 1 ? chosen[0].Name : `${chosen.length} of ${ents.length} ${words.pools}`}`}`
    : plat ? `Every ${PLAT[plat].name} ${words.system}` : "Every system";
  const whatN = picked ? null : chosen.length;
  // A fresh install (or a pool added lately) has hours of numbers, not the range: say so, never "0 B flat".
  const rangeSpan = data.T.length ? data.T[data.T.length - 1] - data.T[0] + data.Step : 86400;
  const known = (e: CapEntity) => e.Points > 1 && enoughHistory(histSpan(data.T, e.Series.used), rangeSpan);
  const usedSpan = histSpan(data.T, sum.used);
  const enough = enoughHistory(usedSpan, rangeSpan);
  const firstAt = (() => { const v = sum.used; if (!v) return null; const i = v.findIndex((x) => x != null); return i >= 0 ? data.T[i] : null; })();
  const drawable = usedSpan > 0;
  const anyKnown = ents.some(known);
  const sortBy: Sort = sort === "grew" && !anyKnown ? "full" : sort;

  const lines = useMemo<Line[]>(() => LINES.filter((l) => sum[l.m]).map((l) => ({
    label: l.label(thePlat), color: l.color, width: l.width, dash: l.dash, fill: l.fill, values: sum[l.m]!, show: !hide[l.m],
  })), [sum, thePlat, hide]);
  const tb = useMemo(() => (v: number) => (v === 0 ? "0" : bytes(v)), []);
  const pctFmt = useMemo(() => (v: number) => `${v.toFixed(v < 10 ? 1 : 0)}%`, []);
  const ratioFmt = useMemo(() => (v: number) => `${v.toFixed(2)}:1`, []);
  const drrLine = useMemo<Line[]>(() => (sum.drr ? [{ label: "Data reduction", color: "#1e1b2e", width: 2, values: sum.drr }] : []), [sum]);
  const delta = useMemo(() => (sum.used ? changes(data.T, sum.used, data.Step) : []), [data, sum]);
  const gap = delta.length > 1 ? delta[1][0] - delta[0][0] : 86400;
  const perBucket = gap < 86400 ? "hour" : gap > 86400 ? "week" : "day";

  // Compare: each pool's (system's) used as % of its size, at most 7 lines, the biggest first.
  const cmp = useMemo<{ lines: Line[]; left: number }>(() => {
    const es = [...chosen].sort((a, b) => b.Total - a.Total);
    const top = es.slice(0, HUES.length);
    // Colour follows the pool, not its rank: the hue is its place in the full list.
    const hueOf = (e: CapEntity) => HUES[ents.indexOf(e) % HUES.length];
    return {
      left: es.length - top.length,
      lines: top.filter((e) => e.Series.used).map((e) => ({
        label: picked ? e.Name : sysName(e.Platform, e.Array), color: ents.length <= HUES.length ? hueOf(e) : HUES[top.indexOf(e)], width: 2,
        values: e.Series.used!.map((u, i) => { const t = e.Series.total?.[i]; return u != null && t ? (u / t) * 100 : null; }),
      })),
    };
  }, [chosen, ents, picked]);

  const rows = useMemo(() => {
    const r = [...ents];
    const full = (e: CapEntity) => (e.Total > 0 ? e.Used / e.Total : 0);
    r.sort((a, b) => sortBy === "full" ? full(b) - full(a) : sortBy === "used" ? b.Used - a.Used : sortBy === "name" ? (a.Array + a.Name).localeCompare(b.Array + b.Name) : b.Grew - a.Grew);
    return r;
  }, [ents, sortBy]);
  const [more, setMore] = useState(false);
  const shownRows = more ? rows : rows.slice(0, 10);
  const on = new Set(chosen.map((e) => e.key));

  return (
    <>
      <section className="pn" aria-label="Now">
        <div className="ph"><h2>{what}{whatN != null && <span className="count">{num(whatN)}</span>}</h2><span className="note">Numbers now; growth over the last {rangeWord}.</span></div>
        <div className="cg-tiles">
          <Tile k="Used" v={b0(used)} sub={pct != null ? `${pct.toFixed(pct < 10 ? 1 : 0)}% of ${b0(total)}` : undefined} />
          <Tile k="Free" v={total > 0 ? b0(Math.max(0, total - used)) : "–"} sub={total > 0 ? `${(100 - (pct ?? 0)).toFixed(0)}% left` : "size not read"} />
          {enough
            ? <Tile k={`Grew in ${rangeWord}`} v={signed(grew)} sub={Math.abs(perDay) >= 1 ? `${signed(perDay)} a day` : "flat"} title={`Used now minus used at the start. Trend over the range: ${signed(perDay)} a day, ${signed(perDay * 7)} a week.`} />
            : <Tile k={`Grew in ${rangeWord}`} v="–" sub={firstAt ? `too little history: since ${fmtDateTime(firstAt * 1000)}` : "too little history yet"} title="Growth needs at least half the range of stored numbers, or a day." />}
          {sub != null && <Tile k="Subscribed" v={b0(sub)} sub={total > 0 ? `${Math.round((sub / total) * 100)}% of usable` : undefined} title={LINES[2].note} />}
          {alloc != null && <Tile k="Written by hosts" v={b0(alloc)} sub={used > 0 ? `${(alloc / used).toFixed(1)}× what it takes` : undefined} title={LINES[3].note} />}
          {snap != null && <Tile k="Snapshots" v={b0(snap)} sub={used > 0 ? `${((snap / used) * 100).toFixed(1)}% of used` : undefined} />}
          {drr != null && <Tile k="Data reduction" v={`${drr.toFixed(2)}:1`} sub="logical over physical" />}
        </div>
      </section>

      <section className="pn cg-main">
        <div className="ph">
          <h2>{show === "compare" ? `Used, % of size, by ${picked ? words.pool : "system"}` : "Space over time"}<span className="count">{rangeWord}</span></h2>
          {show === "compare" && cmp.left > 0 && <span className="note">The {cmp.lines.length} largest; pick {picked ? words.pools : "a platform"} above to compare others.</span>}
        </div>
        <div className="pb">
          {show === "compare" ? (
            <>
              <ul className="cg-legend" aria-label="Legend">
                {cmp.lines.map((l) => <li key={l.label}><span className="cg-sw" style={{ borderTopColor: l.color }} aria-hidden="true" />{l.label}</li>)}
              </ul>
              {drawable
                ? <LineChart t={data.T} lines={cmp.lines} fmt={pctFmt} height={280} y0 span={span} step={data.Step} label={`Used share of each ${picked ? words.pool : "system"} over ${rangeWord}`} />
                : <NoLine first={firstAt} />}
            </>
          ) : (
            <>
              {drawable && <ul className="cg-legend" aria-label="Lines (click to hide or show)">
                {LINES.filter((l) => sum[l.m]).map((l) => (
                  <li key={l.m}>
                    <button type="button" aria-pressed={!hide[l.m]} title={l.note} onClick={() => setHide((h) => ({ ...h, [l.m]: !h[l.m] }))}>
                      <span className="cg-sw" style={{ borderTopColor: l.color, borderTopStyle: l.dash ? "dashed" : "solid" }} aria-hidden="true" />{l.label(thePlat)}
                    </button>
                  </li>
                ))}
              </ul>}
              {drawable
                ? <LineChart t={data.T} lines={lines} fmt={tb} height={280} y0 span={span} step={data.Step} label={`Used, size and subscribed space of ${what} over ${rangeWord}`} />
                : <NoLine first={firstAt} />}
            </>
          )}
        </div>
      </section>

      <div className="cols">
        <section className="pn">
          <div className="ph"><h2>Change per {perBucket}</h2><span className="note">Used space, {what.toLowerCase().startsWith("every") ? what.toLowerCase() : what}</span></div>
          <div className="pb"><ChangeBars rows={enough ? delta : []} span={span} label={`Change of used space per ${perBucket}`} /></div>
        </section>
        {drrLine.length ? (
          <section className="pn">
            <div className="ph"><h2>Data reduction</h2><span className="note">Weighted by used space</span></div>
            <div className="pb"><LineChart t={data.T} lines={drrLine} fmt={ratioFmt} height={190} span={span} step={data.Step} label={`Data reduction of ${what} over ${rangeWord}`} /></div>
          </section>
        ) : (
          <section className="pn">
            <div className="ph"><h2>Biggest growers</h2><span className="note">{rangeWord}</span></div>
            <div className="pb"><Growers ents={ents.filter(known)} anyKnown={anyKnown} picked={picked} onPick={onPick} /></div>
          </section>
        )}
      </div>

      <section className="pn">
        <div className="ph">
          <h2>{picked ? words.pools[0].toUpperCase() + words.pools.slice(1) : "Systems"}<span className="count">{num(ents.length)}</span></h2>
          <span className="note">{picked ? `Click a row to add it to the graphs or take it out.` : "Click a row to draw that system and its pools."}</span>
          <Select size="sm" className="st-push" label="Sort" prefix="Sort" value={sortBy} onChange={(v) => setSort(v as Sort)}
            options={[...(anyKnown ? [{ value: "grew", label: "Most growth" }] : []), { value: "full", label: "Fullest" }, { value: "used", label: "Most used" }, { value: "name", label: "Name" }]} />
        </div>
        <div className="scroll">
          <table className="st-tbl cg-tbl">
            <thead><tr>
              <th>{picked ? words.pool[0].toUpperCase() + words.pool.slice(1) : "System"}</th>
              <th className="n">Used</th><th className="n">Size</th><th style={{ width: "18%" }}>Full</th>
              <th className="n">Grew in {rangeWord}</th><th className="n">Per day</th><th className="n">Per week</th>
              {picked && <th className="n">Subscribed</th>}{picked && <th className="n">Reduction</th>}
            </tr></thead>
            <tbody>
              {shownRows.map((e) => {
                const f = e.Total > 0 ? e.Used / e.Total : 0;
                const s2 = e.Series.subscribed, d2 = e.Series.drr;
                const subNow = s2 ? s2.filter((x) => x != null).slice(-1)[0] : null;
                const drNow = d2 ? d2.filter((x) => x != null).slice(-1)[0] : null;
                const ph = picked ? poolHref(e.Platform, e.Array, e.Name) : "";
                return (
                  <tr key={e.key} aria-selected={picked && on.has(e.key) && chosen.length < ents.length} onClick={() => onPick(e)} style={{ cursor: "pointer" }}>
                    <td>{picked ? (ph ? <Link to={ph} onClick={(ev) => ev.stopPropagation()} title={`Open ${words.pool} ${e.Name}`}><b>{e.Name}</b></Link> : <b>{e.Name}</b>)
                      : <><b>{sysName(e.Platform, e.Array)}</b> <span className="muted" style={{ whiteSpace: "nowrap" }}>{e.pools} {e.pools === 1 ? PLAT[e.Platform]?.pool : PLAT[e.Platform]?.pools}</span></>}</td>
                    <td className="n">{b0(e.Used)}</td>
                    <td className="n">{e.Total ? b0(e.Total) : "–"}</td>
                    <td><span className="st-days"><span className="dbar"><span className={`dfill ${f >= 0.9 ? "crit" : f >= 0.8 ? "warn" : "ok"}`} style={{ width: `${Math.min(100, f * 100)}%` }} /></span><span className={f >= 0.9 ? "crit" : undefined}>{e.Total ? `${Math.round(f * 100)}%` : "–"}</span></span></td>
                    <td className="n">{known(e) ? signed(e.Grew) : <span className="muted">–</span>}</td>
                    <td className="n">{known(e) ? signed(e.PerDay) : <span className="muted">–</span>}</td>
                    <td className="n">{known(e) ? signed(e.PerDay * 7) : <span className="muted">–</span>}</td>
                    {picked && <td className="n">{subNow != null ? <>{b0(subNow)}{e.Total ? <span className="muted"> {Math.round((subNow / e.Total) * 100)}%</span> : null}</> : <span className="muted" title="Not read for this platform">–</span>}</td>}
                    {picked && <td className="n">{drNow != null ? `${drNow.toFixed(2)}:1` : <span className="muted">–</span>}</td>}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
        {rows.length > 10 && (
          <div className="st-foot"><span>{more ? `All ${rows.length}.` : `10 of ${rows.length}.`}</span>
            <button type="button" className="more" aria-expanded={more} onClick={() => setMore(!more)}>{more ? "Show fewer" : `Show all ${rows.length}`}</button></div>
        )}
        {!picked && <p className="note cg-foot">Forecasts and days until full: <Link to="/capacity?view=pools">Pools</Link>.</p>}
        {picked && <p className="note cg-foot"><ArrayLink name={sys} tab="capacity" platform={plat}>{sysName(plat, sys)}</ArrayLink> · <Link to={`/capacity${qs({ view: "pools", platform: plat })}`}>forecast per {words.pool}</Link></p>}
      </section>
    </>
  );
}

/** The five that grew most over the range, as bars. */
function Growers({ ents, anyKnown, picked, onPick }: { ents: CapEntity[]; anyKnown: boolean; picked: boolean; onPick: (e: CapEntity) => void }) {
  const top = [...ents].filter((e) => e.Grew > 0).sort((a, b) => b.Grew - a.Grew).slice(0, 5);
  if (!top.length) return <div className="note">{anyKnown ? "Nothing grew over this range." : "Not enough history yet to tell growth. Try a shorter range."}</div>;
  return (
    <ul className="st-grow" style={{ padding: 0, margin: 0 }}>
      {top.map((e) => (
        <li key={e.key}>
          <span><button type="button" className="linkish" onClick={() => onPick(e)}>{picked ? e.Name : sysName(e.Platform, e.Array)}</button></span>
          <span className="dbar"><span className="dfill" style={{ width: `${(e.Grew / top[0].Grew) * 100}%`, background: "var(--grow-bar, #463c55)" }} /></span>
          <span>{signed(e.Grew)}</span>
        </li>
      ))}
    </ul>
  );
}
