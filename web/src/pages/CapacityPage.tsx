import "./storage.css";
import { ErrText } from "../components/ErrText";
import "uplot/dist/uPlot.min.css";
import { useEffect, useMemo, useRef, useState } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { hoverTip } from "../components/hoverTip";
import { DefMarkNote, defMarkPlugin } from "../components/DefMarks";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useSearchParams } from "react-router-dom";
import { api, arrayHref, arrayLabel, bytes, enc, fmtDate, fmtDayMonth, num, qs, type Capacity, type Pool, type Surges } from "../api";
import { ArrayLink } from "../components/ArrayLink";
import { useUrlState } from "../components/urlState";
import { hasPlatform, usePresent } from "../components/present";
import { ErrLine, Failed, Loading } from "../components/Status";
import { capViews, GroupsView, OwnersView } from "./CapacityBreakdown";
import { FindView } from "./CapacityFind";
import { HeadroomView } from "./CapacityHeadroom";
import { GraphsView } from "./CapacityGraphs";
import { StaleNote } from "../components/Stale";
import { EverySite, Purpose } from "../components/Purpose";
import { Select } from "../components/Select";
import { ExportCSV } from "../components/ExportCSV";
import { objectHref, poolHref, unitHref } from "../links";
import { DellCapacity } from "../components/Dell";
import { fitAxis } from "../axis";

const platforms: [string, string][] = [["", "All"], ["powermax", "PowerMax SRPs"], ["ontap", "ONTAP aggregates"], ["powerflex", "PowerFlex pools"], ["vast", "VAST clusters"]];
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "ONTAP", powerflex: "PowerFlex", vast: "VAST" };
const windows = ["30d", "90d", "180d"];
const warns = [60, 90, 180];
const day = 86400;

function days(d: number | null): string {
  if (d === null) return "not growing";
  if (d > 3650) return "over 10 years";
  return `${Math.round(d)}`;
}
// For sentences: "93 days", but "over 10 years", never "over 10 years days".
const daysIn = (d: number | null) => (d !== null && d <= 3650 ? `${days(d)} days` : days(d));
// Last day with a number, for a pool whose source stopped.
const lastDay = (p: Pool) => (p.History?.length ? fmtDate(p.History[p.History.length - 1][0] * 1000) : "");
// Days column: a pool under 7 days old has no trend yet (day one on site is not "not growing"),
// and a pool with old numbers says since when.
function runway(p: Pool): string {
  if (p.Stale) return `no data since ${lastDay(p)}`;
  if (p.New) return "too new to tell";
  if (p.AgeHours) return `${days(p.DaysLeft)} (last known, ${p.AgeHours} h old)`;
  return days(p.DaysLeft);
}

// Forecast chart: used per day, the fitted line projected to full, and the pool size.
// Legend as short line swatches, like the VM latency chart; the axes share its quiet style.
const fc: [string, string, number, number[] | undefined][] = [
  ["Used", "#4b3a9c", 2, undefined],
  ["Trend", "#4b3a9c", 1.5, [6, 4]],
  ["Pool size", "#6a6175", 1, undefined],
];
const GRID = { stroke: gridStroke, width: 1 };
const AXIS_FONT = "11px Inter, sans-serif";
const monYear = (t: number) => fmtDate(t * 1000);

function PoolChart({ p }: { p: Pool }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const h = p.History ?? [];
    if (!el.current || h.length < 2) return;
    const x = h.map(([t]) => t);
    const used = h.map(([, v]) => v / 2 ** 40);
    const last = x[x.length - 1];
    const ahead = p.DaysLeft !== null ? Math.min(p.DaysLeft * 1.15, 400) : 30;
    const fx: number[] = [];
    for (let t = last; t <= last + ahead * day; t += day) fx.push(t);
    const all = [...x, ...fx.slice(1)];
    const proj = all.map((t) => (t < last ? null : (p.Used + p.GrowthPerDay * ((t - last) / day)) / 2 ** 40));
    const usedAll = all.map((_, i) => (i < used.length ? used[i] : null));
    const total = all.map(() => p.Total / 2 ** 40);
    const plot = new UPlot24(
      {
        width: el.current.clientWidth,
        height: Math.max(220, el.current.clientHeight),
        legend: { show: false },
        cursor: { points: { size: 6 } },
        // Name the pool-size line at its right end, and dot where the trend meets it.
        hooks: {
          draw: [(u) => {
            const ctx = u.ctx, r = uPlot.pxRatio, tb = p.Total / 2 ** 40;
            const y = u.valToPos(tb, "y", true);
            ctx.save();
            ctx.font = `600 ${11 * r}px Inter, sans-serif`;
            ctx.fillStyle = "#6a6175";
            // At the left end, above the line: the used line starts well below it there, and the
            // trend and the full-date dot sit at the right end, so the label never collides.
            ctx.textAlign = "left";
            ctx.textBaseline = "bottom";
            ctx.fillText(`Pool size ${bytes(p.Total)}`, u.bbox.left + 6 * r, y - 4 * r);
            if (p.DaysLeft !== null) {
              const xf = u.valToPos(last + p.DaysLeft * day, "x", true);
              if (xf >= u.bbox.left && xf <= u.bbox.left + u.bbox.width) {
                ctx.beginPath();
                ctx.arc(xf, y, 4 * r, 0, 2 * Math.PI);
                ctx.fillStyle = "#1e1b2e";
                ctx.strokeStyle = "#fff";
                ctx.lineWidth = 1.5 * r;
                ctx.fill();
                ctx.stroke();
              }
            }
            ctx.restore();
          }],
        },
        // Space is never below zero: a steep trend fitted back in time must not draw a negative axis.
        scales: { y: { range: (_u, _min, max) => [0, Math.max(max, p.Total / 2 ** 40) * 1.05] } },
        plugins: [...(p.DefChange ? [defMarkPlugin([p.DefChange])] : []), hoverTip({ fmt: (v) => `${v.toFixed(v < 10 ? 2 : 1)} TB`, skip: () => false, time: (t) => fmtDayMonth(t * 1000) })], // a new definition at an upgrade (docs/definition-changes.md)
        series: [{}, ...fc.map(([label, stroke, width, dash]) => ({ label, stroke, width, dash, points: { show: false } }))],
        axes: [
          // "Dec 7", as everywhere else; never uPlot's US "12/7".
          { stroke: "#6a6175", font: AXIS_FONT, grid: GRID, ticks: { show: false }, space: 70, values: (_u, ts) => ts.map((t) => fmtDayMonth(t * 1000)) },
          { stroke: "#6a6175", font: AXIS_FONT, grid: GRID, ticks: { show: false }, size: fitAxis(44), label: "TB", labelSize: 14, labelFont: AXIS_FONT },
        ],
      },
      [all, usedAll, proj, total] as uPlot.AlignedData,
      el.current,
    );
    // The chart fills its panel, so it ends level with the Storage groups panel beside it.
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: Math.max(220, el.current.clientHeight) }));
    ro.observe(el.current);
    return () => {
      ro.disconnect();
      plot.destroy();
    };
  }, [p]);
  if ((p.History?.length ?? 0) < 2) return <div className="note">Not enough history yet.</div>;
  const lastT = p.History![p.History!.length - 1][0];
  const vals = [bytes(p.Used), p.DaysLeft !== null ? `full ${monYear(lastT + p.DaysLeft * day)}` : p.New || p.Stale ? "none yet" : "flat", bytes(p.Total)];
  return (
    <>
      <ul className="lat-legend" aria-label="Legend">
        {fc.slice(0, 2).map(([label, stroke, , dash], i) => (
          <li key={label}>
            <span className="lat-sw" style={{ borderTop: `2px ${dash ? "dashed" : "solid"} ${stroke}` }} aria-hidden="true" />
            {label}<b>{vals[i]}</b>
          </li>
        ))}
      </ul>
      <div style={{ position: "relative", flex: "1 1 auto", minHeight: 220 }}>
        <div ref={el} style={{ position: "absolute", inset: 0 }} role="img" aria-label={`Used space of ${p.Name} with its trend, pool size ${bytes(p.Total)}`} />
      </div>
      {p.DefChange && <DefMarkNote marks={[p.DefChange]} />}
    </>
  );
}

// Reclaim filtered to the pool's array; for NetApp also its volume sizes ("Too big"), since Reclaim
// lists only LUNs hosts see but nothing uses there.
const reclaimTo = (p: Pool) => `/reclaim${qs(p.Platform === "ontap" ? { where: p.Array, naq: p.Array, na: "shrink" } : { where: p.Array })}`;

// Own*: each device counted once, in the biggest group it is in, so sums over an array are exact
// (a device in a cascaded parent and its child counts in both groups' Devices and Bytes).
type ArrayGroup = { Array: string; Group: string; Devices: number; Bytes: number; OwnDevices: number; OwnBytes: number };

// Storage groups by allocated size on one PowerMax array: the top four, then the rest folded.
function GroupBreakdown({ p, groups }: { p: Pool; groups: ArrayGroup[] }) {
  const gs = groups.filter((g) => g.Array === p.Array).sort((a, b) => b.Bytes - a.Bytes);
  if (!gs.length) return <div className="pb note">No storage groups known for this array yet.</div>;
  const total = gs.reduce((s, g) => s + g.OwnBytes, 0);
  const top = gs.slice(0, 5);
  const rest = gs.slice(5);
  const restB = rest.reduce((s, g) => s + g.OwnBytes, 0);
  const free = Math.max(0, p.Total - p.Used);
  return (
    <div className="pb">
      <div className="treemap st-treemap" style={{ padding: 0, marginBottom: 6 }}>
        <div className="tm" style={{ flex: `${p.Used} 1 0`, background: "var(--ink-fill, var(--ink))", color: "#fff" }}><b>{bytes(p.Used)} used</b>{Math.round((p.Used / (p.Total || 1)) * 100)}% of {bytes(p.Total)}</div>
        <div className="tm rest" style={{ flex: `${Math.max(free, p.Total * 0.08)} 1 0` }}>{bytes(free)} free</div>
      </div>
      <ul className="st-grow" style={{ padding: 0 }}>
        {[...top.map((g) => ({ k: g.Group, label: g.Group, n: g.Bytes, d: g.Devices, to: objectHref("sg", { array: g.Array, sg: g.Group }) })),
          ...(rest.length ? [{ k: "rest", label: `${rest.length} other storage groups`, n: restB, d: rest.reduce((x, g) => x + g.OwnDevices, 0), to: `/luns?array=${enc(p.Array)}` }] : [])].map((r) => (
          <li key={r.k}>
            <span><Link to={r.to}>{r.label}</Link></span>
            <span className="dbar"><span className="dfill" style={{ width: `${Math.min(100, (r.n / (top[0]?.Bytes || 1)) * 100)}%`, background: "var(--grow-bar, #463c55)" }} /></span>
            <span>{bytes(r.n)} <span className="muted">{num(r.d)} LUN{r.d === 1 ? "" : "s"}</span></span>
          </li>
        ))}
      </ul>
      <p className="note" style={{ margin: "8px 0 0", fontSize: 12.5 }}>
        {bytes(total)} given to {gs.length} groups on this array. <Link to={`/reclaim${qs({ kind: "lun", where: p.Array })}`}>Unused LUNs</Link>
      </p>
    </div>
  );
}

export function CapacityPage() {
  const [sp, setSp] = useSearchParams();
  // A link with ?pool= (Home's pool rows) and no view still opens that pool's forecast.
  const view = sp.get("view") ?? (sp.get("pool") ? "pools" : "");
  return (
    <>
      {/* Title and view tabs share one row (like Hosts and VMs), so the data starts ~50 px higher at 1280x720. */}
      <div className="cp2-head">
        <div><h1>Capacity</h1><Purpose /></div>
        <div className="tabs" role="tablist" aria-label="Capacity views">
          {capViews.map(([v, l]) => (
            <button key={v} type="button" role="tab" aria-selected={view === v}
              onClick={() => setSp(v ? new URLSearchParams({ view: v }) : new URLSearchParams(), { replace: true })}>{l}</button>
          ))}
        </div>
      </div>
      <StaleNote types={["unisphere", "powerflex"]} />
      {(view === "owners" || view === "groups") && <EverySite />}
      {view === "owners" ? <OwnersView /> : view === "groups" ? <GroupsView /> : view === "pools" ? <PoolsView /> : view === "headroom" ? <HeadroomView /> : view === "graphs" ? <GraphsView /> : <FindView />}
    </>
  );
}

function PoolsView() {
  // The picked pool lives in the URL, so a shared link or Back shows the same forecast.
  const present = usePresent();
  const [{ platform, window: win, warn, pool: pick }, set] = useUrlState({ platform: "", window: "90d", warn: 90, pool: "" });
  const setPick = (k: string) => set({ pool: k });
  const [all, setAll] = useState(false);
  const q = useQuery({ queryKey: ["capacity", win], queryFn: ({ signal }) => api<Capacity>(`/api/capacity${qs({ window: win })}`, signal), placeholderData: keepPreviousData });
  const gq = useQuery({ queryKey: ["groups"], queryFn: ({ signal }) => api<ArrayGroup[]>("/api/groups", signal), retry: false });
  const pools = useMemo(() => (q.data?.Pools ?? []).filter((p) => !platform || p.Platform === platform), [q.data, platform]);
  if (q.isPending) return <Loading what="capacity" />;
  if (q.isError) return <Failed error={q.error} />;
  const key = (p: Pool) => `${p.Platform}/${p.Array}/${p.Name}`;
  const first = pools.find((p) => p.DaysLeft !== null);
  const sel = pools.find((p) => key(p) === pick) ?? first ?? pools[0];
  const under = pools.filter((p) => p.DaysLeft !== null && p.DaysLeft < warn).length;
  const young = pools.filter((p) => p.New && !p.Stale).length;
  const label = (p: Pool) => (p.Platform === "powermax" ? arrayLabel(p.Array) : p.Array);
  // A picked pool past the first 8 (from a link) keeps the full list open so its row shows.
  const shown = all || (sel && pools.indexOf(sel) >= 8) ? pools : pools.slice(0, 8);
  return (
    <>
      {q.data.Errors?.length ? <ErrLine onRetry={() => void q.refetch()}>Could not read <ErrText list={q.data.Errors} sep=", " />.</ErrLine> : null}
      {q.data.NoData?.map((e) => <div key={e} className="note" role="status">{e}</div>)}
      <section className="pn st-bar" aria-label="Filters">
        <p className="st-lead" style={{ flexBasis: 240 }}>
          {first ? <>{label(first)} <span className="muted" style={{ fontWeight: 500 }}>{first.Name}</span> fills first, in {first.DaysLeft !== null && first.DaysLeft > 3650 ? "" : "about "}<b className={first.DaysLeft !== null && first.DaysLeft < warn ? "crit" : first.DaysLeft !== null && first.DaysLeft < 2 * warn ? "warn" : undefined}>{daysIn(first.DaysLeft)}</b>.</>
            : young === pools.length && pools.length > 0 ? "No trend yet: a pool needs 7 days of history." : "No pool is growing toward full."}
          {under > 1 && <span className="note"> {under} pools under {warn} days.</span>}
          {young > 0 && young < pools.length && <span className="note"> {young} {young === 1 ? "pool is" : "pools are"} too new for a trend.</span>}
        </p>
        <Select size="sm" className="st-push" label="Platform" value={platform} onChange={(v) => set({ platform: v, pool: "" })}
          options={platforms.filter(([v]) => hasPlatform(present, v)).map(([v, l]) => ({ value: v, label: v ? l : `All ${(q.data.Pools ?? []).length} pools` }))} />
        <Select size="sm" label="Trend from" prefix="Trend" value={win} onChange={(v) => set({ window: v })}
          options={windows.map((w) => ({ value: w, label: w.replace("d", " days") }))} />
        <Select size="sm" label="Warn below" prefix="Warn" value={String(warn)} onChange={(v) => set({ warn: Number(v) })}
          options={warns.map((w) => ({ value: String(w), label: `${w} days` }))} />
        <ExportCSV path={`/api/capacity${qs({ window: win, platform })}`} total={pools.length} what="pools" />
      </section>
      <SurgePanel />
      <section className="pn">
        <div className="ph"><h2>Pools, soonest full first</h2><span className="note" title="Straight-line trend of daily highs. The bar spans 1 year.">Click a pool for its groups and forecast</span></div>
        {pools.length === 0 ? (
          <div className="empty">No capacity data yet. {[hasPlatform(present, "powermax") && "PowerMax fills in hourly", hasPlatform(present, "powerflex") && "PowerFlex within minutes", hasPlatform(present, "ontap") && "ONTAP within minutes", hasPlatform(present, "vast") && "VAST within minutes"].filter(Boolean).join("; ")}.</div>
        ) : (
          <div className="scroll">
            <table className="st-tbl">
              <thead><tr><th>Array</th><th>Pool</th><th className="n">Used</th><th className="n">Growth / month</th><th style={{ width: "32%" }}>Days until full</th><th className="n">Subscribed</th></tr></thead>
              <tbody>
                {shown.map((p) => {
                  const d = p.DaysLeft;
                  const cls = d !== null && d < warn ? "crit" : d !== null && d < 2 * warn ? "warn" : "ok";
                  return (
                    <tr key={key(p)} aria-selected={sel === p} onClick={() => setPick(key(p))}
                      style={{ cursor: "pointer", ...(sel === p ? { background: "var(--sand-2)", boxShadow: "inset 3px 0 0 var(--ink)" } : {}) }}>
                      <td><button type="button" className="linkish" style={{ textDecoration: "none" }} aria-pressed={sel === p} title={`Show ${p.Name} on ${label(p)} below`} onClick={(e) => { e.stopPropagation(); setPick(key(p)); }}><b>{label(p)}</b></button>{p.Platform !== "powermax" && <span className="muted"> {platformName[p.Platform]}</span>}</td>
                      <td className="muted">{poolHref(p.Platform, p.Array, p.Name) ? <Link to={poolHref(p.Platform, p.Array, p.Name)} onClick={(e) => e.stopPropagation()} title={`Open pool ${p.Name}`}>{p.Name}</Link> : p.Name}</td>
                      <td className="n">{bytes(p.Used)} of {bytes(p.Total)}</td>
                      <td className="n">{p.New || p.Stale ? <span className="muted">–</span> : <>{p.GrowthPerDay > 0 ? "+" : ""}{bytes(Math.abs(p.GrowthPerDay * 30)) || "0"}{p.GrowthPerDay < 0 ? " less" : ""}</>}</td>
                      <td>
                        <span className="st-days">
                          <span className="dbar"><span className={`dfill ${cls}`} style={{ width: `${p.New || p.Stale ? 0 : d === null ? 100 : Math.min(d / 365, 1) * 100}%` }} /></span>
                          <b className={p.Stale ? "warn" : cls === "crit" ? "crit" : cls === "warn" ? "warn" : p.New ? "muted" : undefined}>{runway(p)}</b>
                          {/* Filling soon: one click to what could come back on that array. */}
                          {cls === "crit" && !p.New && !p.Stale && <Link to={reclaimTo(p)} onClick={(e) => e.stopPropagation()} style={{ fontSize: 12.5, textDecoration: "underline", textUnderlineOffset: 2 }} title={`What could be reclaimed on ${label(p)}`}>Reclaim</Link>}
                        </span>
                      </td>
                      <td className="n">{p.Subscribed != null && p.Subscribed > 0 && p.Total > 0 ? `${Math.round((p.Subscribed / p.Total) * 100)}%` : <span className="muted" title={p.Subscribed == null ? "Not read for this platform" : undefined}>{p.Subscribed == null ? "not read" : "n/a"}</span>}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {pools.length > 8 && (
          <div className="st-foot">
            <span>{shown.length === pools.length ? `All ${pools.length} pools.` : `${shown.length} soonest of ${pools.length} pools.`}</span>
            <button type="button" className="more" aria-expanded={shown.length === pools.length}
              onClick={() => { if (shown.length < pools.length) return setAll(true); setAll(false); if (sel && pools.indexOf(sel) >= 8) set({ pool: "" }); }}>
              {shown.length === pools.length ? "Show fewer" : `Show all ${pools.length}`}
            </button>
          </div>
        )}
      </section>
      {sel && (
        // Storage groups exist on PowerMax only: other pools give the forecast the full width, no empty panel.
        <div className={sel.Platform === "powermax" ? "cols" : undefined}>
          {sel.Platform === "powermax" && (
            <section className="pn">
              <div className="ph"><h2>Storage groups<span className="count"><ArrayLink name={sel.Array} tab="capacity" platform={sel.Platform}>{label(sel)}</ArrayLink> {poolHref(sel.Platform, sel.Array, sel.Name) ? <Link to={poolHref(sel.Platform, sel.Array, sel.Name)}>{sel.Name}</Link> : sel.Name}</span></h2></div>
              <GroupBreakdown p={sel} groups={gq.data ?? []} />
            </section>
          )}
          <section className="pn" style={{ display: "flex", flexDirection: "column" }}>
            <div className="ph">
              <h2>Forecast<span className="count"><ArrayLink name={sel.Array} tab="capacity" platform={sel.Platform}>{label(sel)}</ArrayLink> {sel.Name}
                {/* What fills it: the volumes on this aggregate or pool, largest first (PowerMax shows its groups beside the chart). */}
                {sel.Platform !== "powermax" && <> · <Link to={`${arrayHref(sel.Array, "groups", sel.Platform)}&${qs({ uq: sel.Name, usort: "-size" }).slice(1)}`} title={`Volumes on ${sel.Name}, largest first`}>what fills it</Link></>}
                {" · "}<Link to={reclaimTo(sel)} title={`What could be reclaimed on ${label(sel)}`}>reclaim</Link></span></h2>
              <span className={sel.DaysLeft !== null && sel.DaysLeft < warn ? "crit" : "note"}>
                {sel.Stale
                  ? `No numbers since ${lastDay(sel)}: no forecast.`
                  : sel.New
                  ? "Under 7 days of history: no trend yet."
                  : sel.DaysLeft === null
                  ? "Not growing over this window."
                  : sel.DaysLow !== null && sel.DaysHigh !== null && Math.round(sel.DaysLow) === Math.round(sel.DaysHigh)
                    ? `Full in about ${daysIn(sel.DaysLeft)}`
                    : `Full in ${sel.DaysLow !== null ? Math.round(sel.DaysLow) : "?"} to ${sel.DaysHigh !== null ? Math.round(sel.DaysHigh) : "never"} days, likely ${daysIn(sel.DaysLeft)}`}
              </span>
            </div>
            <div className="pb" style={{ flex: "1 1 auto", display: "flex", flexDirection: "column" }}><PoolChart p={sel} /></div>

          </section>
        </div>
      )}
      {(!platform || platform === "powermax" || platform === "powerflex") && <DellCapacity />}
    </>
  );
}

/** Pools that grew far more than usual in the last 3 hours, and who grew them (internal/api/surge.go). Hidden when there are none. */
function SurgePanel() {
  const q = useQuery({ queryKey: ["surges"], queryFn: ({ signal }) => api<Surges>("/api/capacity/surges", signal), retry: false, staleTime: 5 * 60_000 });
  const list = q.data?.Surges ?? [];
  if (list.length === 0) return null;
  return (
    <section className="pn" aria-labelledby="h-surge">
      <div className="ph"><h2 id="h-surge">Sudden growth, last 3 hours</h2>
        <span className="note">At least {q.data!.SurgeTB} TB or {q.data!.SurgePct}% of the pool, and 4× its usual 3-hour growth. Checked hourly.</span></div>
      <div className="scroll">
        <table className="st-tbl">
          <thead><tr><th>Array</th><th>Pool</th><th className="n">Grew</th><th className="n">Usually</th><th>Who grew it</th></tr></thead>
          <tbody>
            {list.map((x) => (
              <tr key={x.Platform + x.Array + x.Pool}>
                <td><ArrayLink name={x.Array} tab="capacity" platform={x.Platform} />{x.Platform !== "powermax" && <span className="note"> {platformName[x.Platform] ?? x.Platform}</span>}</td>
                <td>{poolHref(x.Platform, x.Array, x.Pool) ? <Link to={poolHref(x.Platform, x.Array, x.Pool)}>{x.Pool}</Link> : x.Pool}</td>
                <td className="n crit">+{bytes(x.Grew)}</td>
                <td className="n">{bytes(x.Usual)}</td>
                <td>
                  {x.Top.length === 0 ? <span className="note">{x.Platform === "powerflex" ? "PowerFlex reports no used space per volume." : "Not known."}</span> : (
                    <>
                      <span className="note">{Math.round(100 * x.Share)}% from </span>
                      {x.Top.map((b, i) => (
                        <span key={b.Name}>{i > 0 && ", "}
                          {b.Kind === "sg" ? <Link to={objectHref("sg", { array: x.Array, sg: b.Name })}>{b.Name}</Link> : unitHref(x.Platform, x.Array, b.Name) ? <Link to={unitHref(x.Platform, x.Array, b.Name)}>{b.Name}</Link> : b.Name} +{bytes(b.Grew)}
                          {b.Claims && b.Claims.length > 0 && <span className="note" title={b.Claims.slice(0, 20).join("\n")}> ({num(b.Claims.length)} PVC{b.Claims.length > 1 ? "s" : ""}{b.Namespaces?.length ? ` in ${b.Namespaces.slice(0, 2).join(", ")}${b.Namespaces.length > 2 ? ` +${b.Namespaces.length - 2}` : ""}` : ""})</span>}
                        </span>
                      ))}
                    </>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}
