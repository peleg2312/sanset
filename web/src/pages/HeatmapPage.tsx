import { useState } from "react";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, arrayLabel, enc, num, qs, type Heatmap, type HeatRow } from "../api";
import { Failed, Loading } from "../components/Status";

const platforms: [string, string][] = [["", "All"], ["powermax", "PowerMax"], ["ontap", "ONTAP"], ["powerflex", "PowerFlex"]];
const ranges: [string, string][] = [["24h", "Last 24 hours, 30-min cells"], ["7d", "Last 7 days, 4-hour cells"], ["30d", "Last 30 days, daily cells"]];
const colours: [string, string][] = [["latency", "Write latency"], ["baseline", "Latency vs own 4-week normal"]];
const hides: [number, string][] = [[0, "No filter"], [100, "100 IOPS"], [1000, "1,000 IOPS"]];
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "ONTAP", powerflex: "PowerFlex" };

// Sequential sand-to-red scale; each step is darker, so it reads without hue.
const steps = ["#f6e7c8", "#f1c27d", "#e88f4e", "#cf5a2a", "#8f2a14"];
const latencyBands: [number, string][] = [[1, "under 1 ms"], [2, "1 to 2"], [5, "2 to 5"], [10, "5 to 10"], [Infinity, "10 ms and up"]];
const ratioBands: [number, string][] = [[1.5, "normal"], [2, "1.5 to 2x"], [4, "2 to 4x"], [8, "4 to 8x"], [Infinity, "8x and up"]];

function cellValue(r: HeatRow, i: number, by: string): number | null {
  const v = r.Latency[i];
  if (v === null) return null;
  if (by === "baseline") return r.Baseline ? v / r.Baseline : null;
  return v;
}

function band(v: number, bands: [number, string][]): number {
  return bands.findIndex(([lim]) => v < lim);
}

function time(t: number, rng: string): string {
  const d = new Date(t * 1000);
  return rng === "24h" ? d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" }) : d.toLocaleString(undefined, { day: "numeric", month: "short", hour: rng === "7d" ? "2-digit" : undefined });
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
  const [platform, setPlatform] = useState("");
  const [rng, setRng] = useState("24h");
  const [by, setBy] = useState("latency");
  const [rows, setRows] = useState("baseline");
  const [hide, setHide] = useState(0);
  const [limit, setLimit] = useState(15);
  const [sel, setSel] = useState<[number, number] | null>(null);
  const q = useQuery({
    queryKey: ["heatmap", platform, rng, rows, hide, limit],
    queryFn: ({ signal }) => api<Heatmap>(`/api/heatmap${qs({ platform, range: rng, sort: rows, min_iops: hide || undefined, limit })}`, signal),
    placeholderData: keepPreviousData,
  });
  if (q.isPending) return <Loading what="latency heatmap" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const bands = by === "baseline" ? ratioBands : latencyBands;
  const lastI = d.Cells.length - 1;
  const offNow = d.Rows.filter((r) => r.Baseline && r.Latency[lastI] != null && r.Latency[lastI]! >= 5 && r.Latency[lastI]! >= 2 * r.Baseline);
  const pats = patterns(d);
  const def: [number, number] | null = offNow.length ? [d.Rows.indexOf(offNow[0]), lastI] : null;
  const cur = sel ?? def;
  const picked = cur && d.Rows[cur[0]] ? { r: d.Rows[cur[0]], i: cur[1] } : null;
  const labelEvery = Math.ceil(d.Cells.length / 12);
  const headline = offNow.length === 0 ? "Every storage group is within its normal range now"
    : `${offNow.length === 1 ? "One storage group is" : `${offNow.length} storage groups are`} far off ${offNow.length === 1 ? "its" : "their"} normal${pats.length ? "; the rest are routine patterns" : ""}`;
  const where = (r: HeatRow) => (r.Platform === "powermax" ? arrayLabel(r.Array) : `${platformName[r.Platform]} ${r.Array}`);
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>Latency heatmap</b></nav>
      <div className="pagehead"><h1>{headline}</h1></div>
      {d.Errors?.map((e) => <div key={e} className="err">Could not read {e}</div>)}
      <section className="pn filters" aria-label="Filters">
        <label className="fl">Rows
          <select className="sel" value={rows} onChange={(e) => { setRows(e.target.value); setSel(null); }}>
            <option value="baseline">Farthest from their normal</option>
            <option value="latency">Highest write latency</option>
          </select>
        </label>
        <label className="fl">Platform
          <select className="sel" value={platform} onChange={(e) => { setPlatform(e.target.value); setSel(null); }}>
            {platforms.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </label>
        <label className="fl">Time range
          <select className="sel" value={rng} onChange={(e) => { setRng(e.target.value); setSel(null); }}>
            {ranges.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </label>
        <label className="fl">Colour by
          <select className="sel" value={by} onChange={(e) => setBy(e.target.value)}>
            {colours.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </label>
        <label className="fl">Hide cells under
          <select className="sel" value={hide} onChange={(e) => setHide(Number(e.target.value))}>
            {hides.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </label>
      </section>
      <section className="pn">
        <div className="ph pb">
          <h2>{colours.find(([v]) => v === by)?.[1]}, {ranges.find(([v]) => v === rng)?.[1].split(",")[0].toLowerCase()}</h2>
          <div className="legend" aria-label="Colour scale">
            {bands.map(([, label], i) => <span key={label}><i style={{ background: steps[i] }} />{label}</span>)}
            <span><i className="none" />no data{hide ? ` or under ${num(hide)} IOPS` : ""}</span>
          </div>
        </div>
        {d.Rows.length === 0 ? (
          <div className="empty">No latency series for this choice yet.</div>
        ) : (
          <div className="scroll pb">
            <div className="heat" style={{ gridTemplateColumns: `minmax(180px, 250px) repeat(${d.Cells.length}, minmax(12px, 1fr))` }} role="grid" aria-label="Latency heatmap">
              <div role="row" style={{ display: "contents" }}>
                <span role="columnheader" />
                {d.Cells.map((t, i) => <span key={t} role="columnheader" className="hx">{i === lastI ? "now" : i % labelEvery === 0 ? time(t, rng) : ""}</span>)}
              </div>
              {d.Rows.map((r, ri) => (
                <div key={r.Platform + r.Array + r.Name} role="row" style={{ display: "contents" }}>
                  <span role="rowheader" className="hy"><b>{r.Name}</b> <small>{where(r)}</small></span>
                  {d.Cells.map((t, i) => {
                    const v = cellValue(r, i, by);
                    const on = cur?.[0] === ri && cur?.[1] === i;
                    return (
                      <button
                        key={t}
                        type="button"
                        role="gridcell"
                        className={`hc${v === null ? " none" : ""}${on ? " on" : ""}`}
                        style={v === null ? undefined : { background: steps[band(v, bands)] }}
                        aria-label={`${r.Name}, ${time(t, rng)}: ${r.Latency[i] === null ? "no data" : `${r.Latency[i]!.toFixed(1)} ms`}`}
                        onClick={() => setSel([ri, i])}
                      />
                    );
                  })}
                </div>
              ))}
            </div>
          </div>
        )}
        <div className="ph pb">
          <span className="note">Showing {num(d.Rows.length)} of {num(d.Total)} storage groups, volumes and pools. Array side only: a fabric problem shows on the VM and fabric pages.</span>
          {d.Rows.length < d.Total && <button type="button" className="linkish" onClick={() => setLimit(limit + 50)}>Show the next 50</button>}
        </div>
      </section>
      <div className="cols">
        <section className="pn" aria-labelledby="h-cell">
          <div className="ph"><h2 id="h-cell">Selected cell</h2>{picked && <span className="note">{picked.r.Name}, {time(d.Cells[picked.i], rng)}</span>}</div>
          {!picked ? <div className="pb note">Click a cell to see its numbers.</div> : (
            <div className="pb">
              <p style={{ margin: "0 0 12px", lineHeight: 1.7 }}>
                Write latency <b className={picked.r.Latency[picked.i] != null && picked.r.Baseline && picked.r.Latency[picked.i]! >= 2 * picked.r.Baseline ? "crit" : undefined}>{picked.r.Latency[picked.i] === null ? "no data" : `${picked.r.Latency[picked.i]!.toFixed(1)} ms`}</b>
                {" · "}4-week normal <b>{picked.r.Baseline === null ? "not enough history" : `${picked.r.Baseline.toFixed(1)} ms`}</b>
                {" · "}IOPS <b>{picked.r.IOPS[picked.i] === null ? "no data" : num(Math.round(picked.r.IOPS[picked.i]!))}</b>
                {" · "}{where(picked.r)}
              </p>
              <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
                {picked.r.Platform === "powermax" && <Link className="btn" to={`/luns?group=${enc(`${picked.r.Array}/${picked.r.Name}`)}`}>Open its devices</Link>}
                <Link className="btn" to="/vms?slow=1">Slow VMs now</Link>
              </div>
            </div>
          )}
        </section>
        <section className="pn" aria-labelledby="h-pat">
          <div className="ph"><h2 id="h-pat">Recurring patterns</h2><span className="note">past 2x normal earlier, normal now</span></div>
          {pats.length === 0 ? <div className="pb note">No routine peaks among the rows shown.</div> : (
            <ul className="rows">
              {pats.map((p) => (
                <li key={p.from}>
                  <span><b>{time(d.Cells[p.from], rng)} to {time(d.Cells[Math.min(p.to + 1, lastI)], rng)}</b>: {p.rows.slice(0, 4).map((r) => r.Name).join(", ")}{p.rows.length > 4 ? ` and ${p.rows.length - 4} more` : ""}</span>
                  <span className="note">{p.rows.length} row{p.rows.length > 1 ? "s" : ""}</span>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </>
  );
}
