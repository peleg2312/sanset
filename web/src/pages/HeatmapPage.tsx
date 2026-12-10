import { historyStart } from "../heatstart";
import { ErrText } from "../components/ErrText";
import { smooth } from "../base";
import { memo, useCallback, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayHref, arrayLabel, enc, fmtDateTime, fmtTime, num, qs, ratio as times, type Heatmap, type HeatRow } from "../api";
import { heatHeadline } from "../heatline";
import { ErrLine, Failed, Loading } from "../components/Status";
import { useUrlState } from "../components/urlState";
import "./fabric.css";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { hasPlatform, usePresent } from "../components/present";
import { Select } from "../components/Select";
import { ArrayLink } from "../components/ArrayLink";

const platforms: [string, string][] = [["", "All"], ["powermax", "PowerMax"], ["ontap", "ONTAP volumes"], ["ontap_lun", "ONTAP LUNs"], ["powerflex", "PowerFlex"], ["vast", "VAST"]];
const ranges: [string, string][] = [["24h", "24 hours"], ["7d", "7 days"], ["30d", "30 days"]];
const cellSize: Record<string, string> = { "24h": "30-min cells", "7d": "4-hour cells", "30d": "daily cells" };
const colours: [string, string][] = [["latency", "Write latency"], ["baseline", "Times normal"]];
const hides: [number, string][] = [[0, "Any"], [100, "100"], [1000, "1,000"]];
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "ONTAP", ontap_lun: "ONTAP", powerflex: "PowerFlex", vast: "VAST" };

// Sequential sand-to-red scale; each step is darker, so it reads without hue. The first (healthy) step stays quiet.
const steps = ["#f1ebe3", "#f1c27d", "#e88f4e", "#cf5a2a", "#8f2a14"];
const latencyBands: [number, string][] = [[1, "under 1 ms"], [2, "1 to 2"], [5, "2 to 5"], [10, "5 to 10"], [Infinity, "10 ms and up"]];
const ratioBands: [number, string][] = [[1.5, "normal"], [2, "×1.5 to 2"], [4, "×2 to 4"], [8, "×4 to 8"], [Infinity, "×8 and up"]];

// "Times normal" divides by at least the server's floor (as its sort does): an idle volume's
// 0.05 ms normal would otherwise turn a harmless 0.4 ms dark red.
function timesNormal(v: number, base: number, floor: number): number {
  return v / Math.max(base, floor);
}

function cellValue(r: HeatRow, i: number, by: string, floor: number): number | null {
  const v = r.Latency[i];
  if (v === null) return null;
  if (by === "baseline") return r.Baseline ? timesNormal(v, r.Baseline, floor) : null;
  return v;
}

function band(v: number, bands: [number, string][]): number {
  return bands.findIndex(([lim]) => v < lim);
}

// 24-hour clock, as everywhere else in SANset: "21:30" for 24 hours, "Dec 7 20:00" for 7 days, "Dec 7" for 30.
const day = new Intl.DateTimeFormat("en-US", { day: "numeric", month: "short" });

function time(t: number, rng: string): string {
  const d = new Date(t * 1000);
  return rng === "24h" ? fmtTime(d) : rng === "7d" ? fmtDateTime(d) : day.format(d);
}

type RowProps = {
  r: HeatRow; ri: number; label: string; labels: string[]; by: string; bands: [number, string][]; floor: number;
  on: number; // selected column in this row, -1 if none
  tab: number; // column that holds the grid's single tab stop, -1 if not in this row
  pick: (ri: number, i: number) => void;
};

// One row of cells. Memoised: a click re-renders only the row that loses and the row that gains the selection.
const Row = memo(function Row({ r, ri, label, labels, by, bands, floor, on, tab, pick }: RowProps) {
  return (
    <div role="row" style={{ display: "contents" }}>
      <span role="rowheader" className={`hy${on >= 0 ? " on" : ""}`} title={`${r.Name}, ${r.Platform === "powermax" ? label : `${platformName[r.Platform] ?? r.Platform} ${r.Array}`}`}>
        <button type="button" className="linkish fz-hy" tabIndex={-1} onClick={() => pick(ri, labels.length - 1)}><b>{r.Name}</b></button> <small>{label}</small>
      </span>
      {labels.map((t, i) => {
        const v = cellValue(r, i, by, floor);
        const l = r.Latency[i];
        return (
          <button
            key={i}
            type="button"
            role="gridcell"
            tabIndex={i === tab ? 0 : -1}
            data-r={ri}
            data-c={i}
            className={`hc${v === null ? " none" : ""}${i === on ? " on" : ""}`}
            style={v === null ? undefined : { background: steps[band(v, bands)] }}
            aria-label={`${r.Name}, ${t}: ${l === null ? "no data" : `${l.toFixed(1)} ms`}`}
            aria-selected={i === on}
            onClick={() => pick(ri, i)}
          />
        );
      })}
    </div>
  );
});

// Where a row opens: a PowerMax group's LUNs; a PowerFlex volume's LUN (names repeat across systems);
// an ONTAP volume on its cluster page (latency, LUNs, hosts).
function objHref(r: HeatRow): string {
  if (r.Platform === "powermax") return `/luns?group=${enc(`${r.Array}/${r.Name}`)}`;
  if (r.Platform === "powerflex") return `/luns?pfvolume=${enc(`${r.Array}/${r.Name}`)}`;
  if (r.Platform === "vast") return `/luns?array=${enc(r.Array)}&platform=vast&q=${enc(r.Name)}`;
  return `${arrayHref(r.Array, "groups", r.Platform)}&uq=${enc(r.Name)}`;
}

type Pattern = { from: number; to: number; rows: HeatRow[] };

// Recurring patterns: rows that are normal now but went past 2x their normal earlier in the window,
// grouped by when that happened. These are routine (backups, boot storms) rather than incidents.
function patterns(d: Heatmap): Pattern[] {
  const byWin = new Map<string, Pattern>();
  for (const r of d.Rows) {
    if (!r.Baseline) continue;
    const hot = r.Latency.map((v) => v != null && v >= 2 * r.Baseline! && v >= 2);
    const last = hot.length - 1;
    if (hot[last]) continue;
    const first = hot.indexOf(true);
    if (first < 0) continue;
    let end = first;
    while (end + 1 < hot.length && hot[end + 1]) end++;
    const k = `${first}-${end}`;
    const p = byWin.get(k) ?? { from: first, to: end, rows: [] };
    p.rows.push(r);
    byWin.set(k, p);
  }
  return [...byWin.values()].sort((x, y) => y.rows.length - x.rows.length).slice(0, 5);
}

export function HeatmapPage() {
  const present = usePresent();
  const [{ platform, range: rng, by, rows, hide, limit, array }, set] = useUrlState({ platform: "", range: "24h", by: "latency", rows: "baseline", hide: 0, limit: 15, array: "" });
  const [sel, setSel] = useState<[number, number] | null>(null);
  const [focus, setFocus] = useState<[number, number] | null>(null);
  const grid = useRef<HTMLDivElement>(null);
  // Escape (or ×) closes the cell detail; picking a cell opens it again.
  const [closed, setClosed] = useState(false);
  const pick = useCallback((ri: number, i: number) => { setSel([ri, i]); setFocus([ri, i]); setClosed(false); }, []);
  const q = useQuery({
    queryKey: ["heatmap", platform, rng, rows, hide, limit, array],
    // ?array= (from a Home array tile or a noisy-neighbour card): the API keeps that array's rows (serial or its last digits).
    queryFn: ({ signal }) => api<Heatmap>(`/api/heatmap${qs({ platform, range: rng, sort: rows, min_iops: hide || undefined, limit, array: array || undefined })}`, signal),
    placeholderData: keepPreviousData,
  });
  const cells = q.data?.Cells;
  const labels = useMemo(() => (cells ?? []).map((t) => time(t, rng)), [cells, rng]);
  if (q.isPending) return <Loading what="latency heatmap" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const bands = by === "baseline" ? ratioBands : latencyBands;
  const floor = d.RatioFloorMs ?? 0.5;
  const lastI = d.Cells.length - 1;
  const offNow = d.Rows.filter((r) => r.Baseline && r.Latency[lastI] != null && r.Latency[lastI]! >= 5 && r.Latency[lastI]! >= 2 * r.Baseline);
  const pats = patterns(d);
  const since = historyStart(d.Cells, d.Rows);
  const sinceText = since === null ? "" : time(since, rng === "24h" && new Date(since * 1000).toDateString() !== new Date().toDateString() ? "7d" : rng);
  const def: [number, number] | null = offNow.length ? [d.Rows.indexOf(offNow[0]), lastI] : null;
  const cur = sel ?? def;
  const picked = cur && d.Rows[cur[0]] ? { r: d.Rows[cur[0]], i: cur[1] } : null;
  // Axis: a time every ~2 hours over 24 hours, one date per day over 7 days (4-hour cells).
  const labelEvery = rng === "7d" ? 6 : Math.ceil(d.Cells.length / 12);
  const axis = (i: number) => (rng === "7d" ? day.format(new Date(d.Cells[i] * 1000)) : labels[i]);
  // Counted by the server over every row, not only the page shown; with no 4-week normal yet
  // (first weeks) a 10 ms group is not "within normal".
  const headline = heatHeadline(d.Rows.length, d.OffNow ?? offNow.length, d.SlowNoNormal ?? 0, d.Silent ?? 0, d.Errors?.length ?? 0);
  // Roving tab index: the grid is one tab stop; arrow keys, Home and End move between cells.
  const tabAt: [number, number] = focus && focus[0] < d.Rows.length && focus[1] <= lastI ? focus : cur && cur[0] < d.Rows.length ? cur : [0, 0];
  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    const t = e.target as HTMLElement;
    if (t.dataset.r === undefined) return;
    let r = Number(t.dataset.r), c = Number(t.dataset.c);
    switch (e.key) {
      case "ArrowRight": c = Math.min(c + 1, lastI); break;
      case "ArrowLeft": c = Math.max(c - 1, 0); break;
      case "ArrowDown": r = Math.min(r + 1, d.Rows.length - 1); break;
      case "ArrowUp": r = Math.max(r - 1, 0); break;
      case "Home": c = 0; if (e.ctrlKey) r = 0; break;
      case "End": c = lastI; if (e.ctrlKey) r = d.Rows.length - 1; break;
      case "Escape": e.preventDefault(); setClosed(true); return;
      default: return;
    }
    e.preventDefault();
    setFocus([r, c]);
    grid.current?.querySelector<HTMLElement>(`[data-r="${r}"][data-c="${c}"]`)?.focus();
  };
  const where = (r: HeatRow) => (r.Platform === "powermax" ? arrayLabel(r.Array) : `${platformName[r.Platform]} ${r.Array}`);
  // Row labels stay short so names are not cut at laptop width; the full place shows on hover and under the grid.
  const short = (r: HeatRow) => (r.Platform === "powermax" ? arrayLabel(r.Array) : r.Array);
  const reset = () => { setSel(null); setFocus(null); };
  const pv = picked ? picked.r.Latency[picked.i] : null;
  const ratio = picked && pv != null && picked.r.Baseline ? timesNormal(pv, picked.r.Baseline, floor) : null;
  return (
    <div className="fz">
      <div className="fz-head"><div><h1>Latency heatmap<small title="Far off normal: write latency 5 ms or more and at least ×2 its 4-week normal in the last cell">{headline}</small></h1><Purpose /></div></div>
      <StaleNote types={["unisphere", "powerflex"]} />
      {d.Errors?.length ? <ErrLine onRetry={() => void q.refetch()}>Could not read <ErrText list={d.Errors} sep=", " />.</ErrLine> : null}
      <section className="pn fz-bar" aria-label="Filters">
        {array && (
          <span className="fz-chip">{arrayLabel(array)}<button type="button" aria-label="Show every array" title="Show every array" onClick={() => { set({ array: "", limit: 15 }); reset(); }}>×</button></span>
        )}
        <Select size="sm" label="Sort" prefix="Sort" value={rows} onChange={(v) => { set({ rows: v }); reset(); }}
          options={[{ value: "baseline", label: "Off normal" }, { value: "latency", label: "Highest latency" }]} />
        <Select size="sm" label="Platform" prefix="Platform" value={platform} onChange={(v) => { set({ platform: v }); reset(); }}
          options={platforms.filter(([v]) => hasPlatform(present, v)).map(([v, l]) => ({ value: v, label: l }))} />
        <Select size="sm" label="Range" prefix="Range" value={rng} onChange={(v) => { set({ range: v }); reset(); }} options={ranges.map(([v, l]) => ({ value: v, label: l }))} />
        <Select size="sm" label="Show" prefix="Show" value={by} onChange={(v) => set({ by: v })} options={colours.map(([v, l]) => ({ value: v, label: l }))} />
        <Select size="sm" label="Min IOPS" prefix="Min IOPS" title="Hide cells under this many IOPS" value={String(hide)} onChange={(v) => set({ hide: Number(v) })} options={hides.map(([v, l]) => ({ value: String(v), label: l }))} />
      </section>
      <section className="pn">
        <div className="ph">
          <h2>{colours.find(([v]) => v === by)?.[1]} <span className="note">{cellSize[rng]}</span></h2>
          <div className="legend" aria-label="Colour scale">
            {bands.map(([, label], i) => <span key={label}><i style={{ background: steps[i] }} />{label}</span>)}
            <span><i className="none" />no data{hide ? ` or under ${num(hide)} IOPS` : ""}</span>
          </div>
        </div>
        {since !== null && <p className="note" role="status">History starts at {sinceText}: the data is younger than the {ranges.find(([v]) => v === rng)?.[1] ?? rng} shown, so the cells before it are empty.</p>}
        {/* The detail sits above the grid so a click shows its numbers on the first screen, also at 1280x720. */}
        {picked && !closed && (
          <div className="fz-cell hm-cell" key={`${cur?.[0]}-${cur?.[1]}`} aria-live="polite">
            <div className="t">
              <Link to={objHref(picked.r)} title={picked.r.Platform === "powermax" ? "LUNs of this storage group" : "Open this volume"}>{picked.r.Name}</Link>
              <small><ArrayLink name={picked.r.Array} tab="groups" platform={picked.r.Platform === "ontap_lun" ? "ontap" : picked.r.Platform}>{where(picked.r)}</ArrayLink> · {time(d.Cells[picked.i], rng)}</small>
            </div>
            <div className="fz-facts">
              <div><small>Write latency</small><b className={ratio != null && ratio >= 2 ? "crit" : undefined}>{pv === null ? "no data" : `${pv.toFixed(1)} ms`}</b></div>
              <div><small>Normal (4 weeks)</small><b>{picked.r.Baseline === null ? "–" : `${picked.r.Baseline.toFixed(1)} ms`}</b></div>
              {ratio != null && <div><small>vs normal</small><b className={ratio >= 2 ? "crit" : undefined}>{times(ratio)}</b></div>}
              <div><small>IOPS</small><b>{picked.r.IOPS[picked.i] === null ? "–" : num(Math.round(picked.r.IOPS[picked.i]!))}</b></div>
            </div>
            <div className="acts">
              <Link className="btn sm" to={objHref(picked.r)}>{picked.r.Platform === "powermax" ? "LUNs" : "Volume"}</Link>
              <Link className="btn sm" to={arrayHref(picked.r.Array, "groups", picked.r.Platform)}>{picked.r.Platform === "powermax" ? "Array" : "System"}</Link>
              {/* The VMs on this array or system, slowest first (not every slow VM on the site). */}
              <Link className="btn sm" to={`/vms${qs({ array: picked.r.Array })}`} title={`VMs with disks on ${where(picked.r)}, slowest first`}>VMs on it</Link>
              <button type="button" className="btn sm fz-x" aria-label="Close the cell detail" title="Close (Esc)" onClick={() => setClosed(true)}>×</button>
            </div>
          </div>
        )}
        {d.Rows.length === 0 ? (
          <div className="empty">No latency data for this choice. Try All platforms or a longer range.</div>
        ) : (
          <div className="scroll pb">
            <div ref={grid} className="heat fz-heat" style={{ gridTemplateColumns: `minmax(200px, 290px) repeat(${d.Cells.length}, minmax(12px, 1fr))` }} role="grid" aria-label="Latency heatmap" onKeyDown={onKey}>
              <div role="row" style={{ display: "contents" }}>
                <span role="columnheader" />
                {d.Cells.map((t, i) => <span key={t} role="columnheader" className="hx">{i === lastI ? "now" : i % labelEvery === 0 && lastI - i >= labelEvery ? axis(i) : ""}</span>)}
              </div>
              {d.Rows.map((r, ri) => (
                <Row
                  key={r.Platform + r.Array + r.Name}
                  r={r}
                  ri={ri}
                  label={short(r)}
                  labels={labels}
                  by={by}
                  bands={bands}
                  floor={floor}
                  on={cur?.[0] === ri ? cur[1] : -1}
                  tab={tabAt[0] === ri ? tabAt[1] : -1}
                  pick={pick}
                />
              ))}
            </div>
          </div>
        )}
        <div className="fz-pager">
          <span>{num(d.Rows.length)} of {num(d.Total)} groups, volumes and pools{array ? ` on ${arrayLabel(array)}` : ""} · measured at the array · click a cell for detail</span>
          {d.Rows.length < d.Total && <button type="button" className="btn xs" onClick={() => set({ limit: limit + 50 })}>50 more</button>}
        </div>
      </section>
      {pats.length > 0 && (
        <section className="pn" aria-labelledby="h-pat">
          <div className="ph"><h2 id="h-pat">Recurring patterns</h2><span className="note">over ×2 normal earlier, normal now: often a backup or batch job, not an incident</span></div>
          <ul className="fz-rows">
            {pats.map((p) => (
              <li key={p.from} style={{ gridTemplateColumns: "minmax(0,1fr) auto" }}>
                <span><b>{time(d.Cells[p.from], rng)} to {time(d.Cells[Math.min(p.to + 1, lastI)], rng)}</b>: {p.rows.slice(0, 4).map((r, k) => <span key={r.Platform + r.Array + r.Name}>{k ? ", " : ""}<button type="button" className="linkish hm-pat" title={`Show ${r.Name} at ${time(d.Cells[p.from], rng)} in the grid`} onClick={() => { pick(d.Rows.indexOf(r), p.from); grid.current?.scrollIntoView({ block: "nearest", behavior: smooth() }); }}>{r.Name}</button></span>)}{p.rows.length > 4 ? ` and ${p.rows.length - 4} more` : ""}</span>
                <span className="note">{p.rows.length} row{p.rows.length > 1 ? "s" : ""}</span>
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
