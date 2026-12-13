import { historyStart } from "../heatstart";
import { ErrText } from "../components/ErrText";
import { smooth } from "../base";
import { memo, useCallback, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayHref, arrayLabel, enc, fmtDateTime, fmtTime, num, qs, ratio as times, type Heatmap, type HeatPatterns, type HeatRow } from "../api";
import { heatHeadline } from "../heatline";
import { ErrLine, Failed, Loading } from "../components/Status";
import { useUrlState } from "../components/urlState";
import "./fabric.css";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { hasPlatform, usePresent } from "../components/present";
import { Select } from "../components/Select";
import { ArrayLink } from "../components/ArrayLink";
import { objectHref, poolHref, unitHref } from "../links";

const platforms: [string, string][] = [["", "All"], ["powermax", "PowerMax"], ["ontap", "ONTAP volumes"], ["ontap_lun", "ONTAP LUNs"], ["powerflex", "PowerFlex"], ["vast", "VAST"]];
const ranges: [string, string][] = [["24h", "24 hours"], ["7d", "7 days"], ["30d", "30 days"]];
const cellSize: Record<string, string> = { "24h": "30-min cells", "7d": "4-hour cells", "30d": "daily cells" };
const colours: [string, string][] = [["latency", "Write latency"], ["baseline", "Times normal"], ["wp", "Write pending (PowerMax)"]];
// Row kinds: groups and volumes (default), pools (SRP, PowerFlex pool, aggregate), PowerMax front-end ports.
const kinds: [string, string, string][] = [["", "Groups and volumes", "groups and volumes"], ["pool", "Pools", "pools"], ["port", "FE ports", "front-end ports"], ["all", "All rows", "rows"]];
const hides: [number, string][] = [[0, "Any"], [100, "100"], [1000, "1,000"]];
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "ONTAP", ontap_lun: "ONTAP", powerflex: "PowerFlex", vast: "VAST" };

// Sequential sand-to-red scale; each step is darker, so it reads without hue. The first (healthy) step stays quiet.
// The light colours are the fallbacks; dark mode sets --hm-0..4 (polish/dark-perf.css): there the hot steps get LIGHTER,
// so "10 ms and up" stays the loudest cell on a dark ground and "under 1 ms" stays apart from the hatched "no data".
const steps = ["var(--hm-0, #f1ebe3)", "var(--hm-1, #f1c27d)", "var(--hm-2, #e88f4e)", "var(--hm-3, #cf5a2a)", "var(--hm-4, #8f2a14)"];
const latencyBands: [number, string][] = [[1, "under 1 ms"], [2, "1 to 2"], [5, "2 to 5"], [10, "5 to 10"], [Infinity, "10 ms and up"]];
const ratioBands: [number, string][] = [[1.5, "normal"], [2, "×1.5 to 2"], [4, "×2 to 4"], [8, "×4 to 8"], [Infinity, "×8 and up"]];
// Write pending, % of cache (array) or of the group's own limit: PowerMax delays host writes near 100%.
const wpBands: [number, string][] = [[20, "under 20%"], [40, "20 to 40"], [60, "40 to 60"], [80, "60 to 80"], [Infinity, "80% and up"]];

// "Times normal" divides by at least the server's floor (as its sort does): an idle volume's
// 0.05 ms normal would otherwise turn a harmless 0.4 ms dark red.
function timesNormal(v: number, base: number, floor: number): number {
  return v / Math.max(base, floor);
}

function cellValue(r: HeatRow, i: number, by: string, floor: number): number | null {
  const v = r.Latency[i];
  if (v === null) return null;
  if (by === "baseline") return r.Baseline ? timesNormal(v, r.Baseline, floor) : null;
  if (by === "wp") return v;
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
  r: HeatRow; ri: number; label: string; labels: string[]; by: string; bands: [number, string][]; floor: number; unit: string;
  on: number; // selected column in this row, -1 if none
  tab: number; // column that holds the grid's single tab stop, -1 if not in this row
  pick: (ri: number, i: number) => void;
};

// One row of cells. Memoised: a click re-renders only the row that loses and the row that gains the selection.
const Row = memo(function Row({ r, ri, label, labels, by, bands, floor, unit, on, tab, pick }: RowProps) {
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
            aria-label={`${r.Name}, ${t}: ${l === null ? "no data" : `${l.toFixed(1)} ${unit}`}`}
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
  if (r.Kind === "port" && r.Platform === "powermax") return (r.Name.includes(":") ? objectHref("pmax-port", { array: r.Array, port: r.Name }) : objectHref("director", { array: r.Array, director: r.Name })) || arrayHref(r.Array, "frontend", r.Platform);
  if (r.Kind === "port" || r.Kind === "array") return arrayHref(r.Array, "frontend", r.Platform);
  if (r.Kind === "pool") return poolHref(r.Platform === "ontap_lun" ? "ontap" : r.Platform, r.Array, r.Name) || arrayHref(r.Array, "capacity", r.Platform === "ontap_lun" ? "ontap" : r.Platform);
  if (r.Platform === "powermax") return objectHref("sg", { array: r.Array, sg: r.Name });
  if (r.Platform === "powerflex") return objectHref("pfvol", { system: r.Array, volume: r.Name });
  if (r.Platform === "ontap") return unitHref("ontap", r.Array, r.Name);
  if (r.Platform === "vast") return `/luns?array=${enc(r.Array)}&platform=vast&q=${enc(r.Name)}`;
  return `${arrayHref(r.Array, "groups", r.Platform)}&uq=${enc(r.Name)}`;
}

export function HeatmapPage() {
  const present = usePresent();
  const [{ platform, range: rng, by, rows, hide, limit, array, kind }, set] = useUrlState({ platform: "", range: "24h", by: "latency", rows: "baseline", hide: 0, limit: 15, array: "", kind: "" });
  const wp = by === "wp";
  const [sel, setSel] = useState<[number, number] | null>(null);
  const [focus, setFocus] = useState<[number, number] | null>(null);
  const grid = useRef<HTMLDivElement>(null);
  // Escape (or ×) closes the cell detail; picking a cell opens it again.
  const [closed, setClosed] = useState(false);
  const pick = useCallback((ri: number, i: number) => { setSel([ri, i]); setFocus([ri, i]); setClosed(false); }, []);
  const q = useQuery({
    queryKey: ["heatmap", platform, rng, rows, hide, limit, array, kind, wp],
    // ?array= (from a Home array tile or a noisy-neighbour card): the API keeps that array's rows (serial or its last digits).
    // Write pending (mode=wp) is PowerMax only: its own rows (arrays, groups), worst first.
    queryFn: ({ signal }) => api<Heatmap>(`/api/heatmap${qs(wp ? { mode: "wp", range: rng, limit, array: array || undefined } : { platform, range: rng, sort: rows, min_iops: hide || undefined, limit, array: array || undefined, kind: kind || undefined })}`, signal),
    placeholderData: keepPreviousData,
  });
  // Recurring patterns over the last 4 weeks (server side, hourly); notes beside the grid.
  const pq = useQuery({
    queryKey: ["heatpatterns", platform, array, kind],
    queryFn: ({ signal }) => api<HeatPatterns>(`/api/heatmap/patterns${qs({ platform: platform || undefined, array: array || undefined, kind: kind || undefined, limit: 12 })}`, signal),
    staleTime: 10 * 60_000, retry: false,
  });
  const cells = q.data?.Cells;
  const labels = useMemo(() => (cells ?? []).map((t) => time(t, rng)), [cells, rng]);
  if (q.isPending) return <Loading what="latency heatmap" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const bands = wp ? wpBands : by === "baseline" ? ratioBands : latencyBands;
  const unit = wp ? "%" : "ms";
  const floor = d.RatioFloorMs ?? 0.5;
  const lastI = d.Cells.length - 1;
  const offNow = d.Rows.filter((r) => r.Baseline && r.Latency[lastI] != null && r.Latency[lastI]! >= 5 && r.Latency[lastI]! >= 2 * r.Baseline);
  const pats = pq.data?.Patterns ?? [];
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
        {!wp && <Select size="sm" label="Sort" prefix="Sort" value={rows} onChange={(v) => { set({ rows: v }); reset(); }}
          options={[{ value: "baseline", label: "Off normal" }, { value: "latency", label: "Highest latency" }]} />}
        {!wp && <Select size="sm" label="Rows" prefix="Rows" value={kind} onChange={(v) => { set({ kind: v, limit: 15 }); reset(); }}
          options={kinds.map(([v, l]) => ({ value: v, label: l }))} />}
        {!wp && <Select size="sm" label="Platform" prefix="Platform" value={platform} onChange={(v) => { set({ platform: v }); reset(); }}
          options={platforms.filter(([v]) => hasPlatform(present, v)).map(([v, l]) => ({ value: v, label: l }))} />}
        <Select size="sm" label="Range" prefix="Range" value={rng} onChange={(v) => { set({ range: v }); reset(); }} options={ranges.map(([v, l]) => ({ value: v, label: l }))} />
        <Select size="sm" label="Show" prefix="Show" value={by} onChange={(v) => set({ by: v })} options={colours.map(([v, l]) => ({ value: v, label: l }))} />
        {!wp && <Select size="sm" label="Min IOPS" prefix="Min IOPS" title="Hide cells under this many IOPS" value={String(hide)} onChange={(v) => set({ hide: Number(v) })} options={hides.map(([v, l]) => ({ value: String(v), label: l }))} />}
      </section>
      <section className="pn">
        <div className="ph">
          <h2>{colours.find(([v]) => v === by)?.[1]} <span className="note">{cellSize[rng]}</span></h2>
          <div className="legend" aria-label="Colour scale">
            {bands.map(([, label], i) => <span key={label}><i style={{ background: steps[i] }} />{label}</span>)}
            <span><i className="none" />no data{hide ? ` or under ${num(hide)} IOPS` : ""}</span>
          </div>
        </div>
        {d.Notes?.map((n) => <p key={n} className="note" role="status">{n}</p>)}
        {since !== null && <p className="note" role="status">History starts at {sinceText}: the data is younger than the {ranges.find(([v]) => v === rng)?.[1] ?? rng} shown, so the cells before it are empty.</p>}
        {/* The detail sits above the grid so a click shows its numbers on the first screen, also at 1280x720. */}
        {picked && !closed && (
          <div className="fz-cell hm-cell" key={`${cur?.[0]}-${cur?.[1]}`} aria-live="polite">
            <div className="t">
              <Link to={objHref(picked.r)} title={picked.r.Kind ? "Open it on its array page" : picked.r.Platform === "powermax" ? "LUNs of this storage group" : "Open this volume"}>{picked.r.Name}</Link>
              <small><ArrayLink name={picked.r.Array} tab="groups" platform={picked.r.Platform === "ontap_lun" ? "ontap" : picked.r.Platform}>{where(picked.r)}</ArrayLink> · {time(d.Cells[picked.i], rng)}</small>
            </div>
            <div className="fz-facts">
              {wp ? (
                <div><small>{picked.r.Kind === "array" ? "Cache write pending" : "Write pending, of its limit"}</small><b className={pv != null && pv >= 80 ? "crit" : pv != null && pv >= 60 ? "warn" : undefined}>{pv === null ? "no data" : `${pv.toFixed(1)}%`}</b></div>
              ) : (
                <>
                  <div><small>Write latency</small><b className={ratio != null && ratio >= 2 ? "crit" : undefined}>{pv === null ? "no data" : `${pv.toFixed(1)} ms`}</b></div>
                  <div><small>Normal (4 weeks)</small><b>{picked.r.Baseline === null ? "–" : `${picked.r.Baseline.toFixed(1)} ms`}</b></div>
                  {ratio != null && <div><small>vs normal</small><b className={ratio >= 2 ? "crit" : undefined}>{times(ratio)}</b></div>}
                  <div><small>IOPS</small><b>{picked.r.IOPS[picked.i] === null ? "–" : num(Math.round(picked.r.IOPS[picked.i]!))}</b></div>
                </>
              )}
            </div>
            <div className="acts">
              {!picked.r.Kind && <Link className="btn sm" to={objHref(picked.r)}>{picked.r.Platform === "powermax" ? "Storage group" : "Volume"}</Link>}
              {!picked.r.Kind && picked.r.Platform === "powermax" && <Link className="btn sm" to={`/luns?group=${enc(`${picked.r.Array}/${picked.r.Name}`)}`}>Its LUNs</Link>}
              {picked.r.Kind === "group" && <Link className="btn sm" to={`/luns?group=${enc(`${picked.r.Array}/${picked.r.Name}`)}`}>LUNs</Link>}
              {(picked.r.Kind === "port" || picked.r.Kind === "array") && <Link className="btn sm" to={objHref(picked.r)}>Front end</Link>}
              <Link className="btn sm" to={arrayHref(picked.r.Array, "groups", picked.r.Platform)}>{picked.r.Platform === "powermax" ? "Array" : "System"}</Link>
              {/* The VMs on this array or system, slowest first (not every slow VM on the site). */}
              <Link className="btn sm" to={`/vms${qs({ array: picked.r.Array })}`} title={`VMs with disks on ${where(picked.r)}, slowest first`}>VMs on it</Link>
              <button type="button" className="btn sm fz-x" aria-label="Close the cell detail" title="Close (Esc)" onClick={() => setClosed(true)}>×</button>
            </div>
          </div>
        )}
        {d.Rows.length === 0 ? (
          <div className="empty">{wp ? "No write-pending numbers from Unisphere for this choice." : "No latency data for this choice. Try All platforms, All rows or a longer range."}</div>
        ) : (
          <div className="scroll pb">
            <div ref={grid} className="heat fz-heat" style={{ gridTemplateColumns: `minmax(170px, 290px) repeat(${d.Cells.length}, minmax(10px, 1fr))` }} role="grid" aria-label="Latency heatmap" onKeyDown={onKey}>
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
                  unit={unit}
                  on={cur?.[0] === ri ? cur[1] : -1}
                  tab={tabAt[0] === ri ? tabAt[1] : -1}
                  pick={pick}
                />
              ))}
            </div>
          </div>
        )}
        {/* One quiet footer: count, one hint, one "5 more" step (Gilad Dec 12: no "50 more"). */}
        <div className="hx-foot">
          <span className="hx-foot-n"><b>{num(d.Rows.length)}</b> of {num(d.Total)} {wp ? "PowerMax arrays and groups" : kinds.find(([v]) => v === kind)?.[2] ?? "rows"}{array ? ` on ${arrayLabel(array)}` : ""}</span>
          <span className="hx-foot-hint">Measured at the array. Click a cell for detail.</span>
          {d.Total > d.Rows.length && (
            <button type="button" className="btn xs" onClick={() => set({ limit: Math.max(d.Rows.length, 1) + Math.min(5, d.Total - d.Rows.length) })}>
              Show {num(Math.min(5, d.Total - d.Rows.length))} more
            </button>
          )}
        </div>
      </section>
      {pq.data && (pats.length > 0 || pq.data.HistoryWeeks < 3) && (
        <section className="pn" aria-labelledby="h-pat">
          <div className="ph"><h2 id="h-pat">Recurring patterns</h2><span className="note">hot at the same hour in at least 3 of the last 4 weeks: usually a backup or batch job, not an incident</span></div>
          {pats.length === 0 ? (
            <p className="pb note">Under 3 weeks of history: nothing can repeat yet.</p>
          ) : (
            <ul className="fz-rows">
              {pats.map((p) => {
                const ri = d.Rows.findIndex((r) => r.Platform === p.Platform && r.Array === p.Array && r.Name === p.Name && (r.Kind ?? "") === (p.Kind ?? ""));
                return (
                  <li key={`${p.Platform}/${p.Array}/${p.Name}/${p.When}`} style={{ gridTemplateColumns: "minmax(0,1fr) auto" }}>
                    <span>
                      {ri >= 0 && !wp
                        ? <button type="button" className="linkish hm-pat" title={`Show ${p.Name} in the grid`} onClick={() => { pick(ri, lastI); grid.current?.scrollIntoView({ block: "nearest", behavior: smooth() }); }}><b>{p.Name}</b></button>
                        : <Link to={objHref({ Platform: p.Platform, Kind: p.Kind, Array: p.Array, Name: p.Name } as HeatRow)}><b>{p.Name}</b></Link>}
                      {" "}<span className="muted">{where({ Platform: p.Platform, Array: p.Array } as HeatRow)}</span>: busy <b>{p.When}</b>
                      {p.Note ? <span className="note"> ({p.Note})</span> : null}
                    </span>
                    <span className="note" title={`Up to ${p.PeakMs.toFixed(1)} ms; usually ${p.NormalMs.toFixed(1)} ms`}>{p.Weeks} of 4 weeks · {p.PeakMs.toFixed(1)} ms vs {p.NormalMs.toFixed(1)}</span>
                  </li>
                );
              })}
            </ul>
          )}
          {(pq.data.Total ?? 0) > pats.length && <p className="note pb">{num(pq.data.Total - pats.length)} more not shown{platform || array ? "" : "; pick a platform or array to narrow"}.</p>}
        </section>
      )}
    </div>
  );
}
