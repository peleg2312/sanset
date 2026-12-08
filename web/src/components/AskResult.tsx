import "uplot/dist/uPlot.min.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import uPlot from "uplot";
import { api, arrayLabel, bytes, fmtDateTime, num, type AskChart, type AskTable, type LUNRow, type PVRow, type Reclaim, type VMRow } from "../api";
import { PagedTable, useWide } from "./PagedTable";
import { vmColumns, vmNarrow, vmStatRef } from "../pages/VmList";
import { lunColumns, lunNarrow, lunStatRef } from "../pages/LunList";
import { pvColumns, pvStatRef } from "../pages/OcpPage";
import { ReclaimObj, reclaimEvidence } from "../pages/ReclaimPage";

// ---- "My lists": Ask tables pinned to Home, per browser ----

export type Pinned = { Title: string; List: AskTable["List"]; API: string; Open: string };
const PINS = "sanset.mylists";

export function loadPins(): Pinned[] {
  try {
    const v = JSON.parse(localStorage.getItem(PINS) ?? "[]");
    // Only SANset's own list APIs: a pin is a URL the page will fetch.
    return Array.isArray(v) ? v.filter((p): p is Pinned => p && typeof p.API === "string" && /^\/api\/(vms|luns|ocp\/pvs|reclaim)(\?|$)/.test(p.API) && typeof p.Open === "string" && p.Open.startsWith("/")).slice(0, 12) : [];
  } catch {
    return [];
  }
}
export function savePins(p: Pinned[]) {
  try {
    localStorage.setItem(PINS, JSON.stringify(p.slice(0, 12)));
  } catch {
    /* storage off: no pins */
  }
}

function PinButton({ t }: { t: AskTable }) {
  const [on, setOn] = useState(() => loadPins().some((p) => p.API === t.API));
  const toggle = () => {
    const rest = loadPins().filter((p) => p.API !== t.API);
    savePins(on ? rest : [{ Title: t.Title, List: t.List, API: t.API, Open: t.Open }, ...rest]);
    setOn(!on);
  };
  return <button type="button" className="btn xs" aria-pressed={on} onClick={toggle} title={on ? "Remove from My lists on Home" : "Keep this list on Home (this browser only)"}>{on ? "Pinned" : "Pin to Home"}</button>;
}

// ---- The live table ----

const sortables: Record<string, Record<string, string>> = {
  vms: { name: "name", vc: "vc", cluster: "cluster", datastore: "datastore", lat: "-lat", rlat: "-rlat", iops: "-iops", RDMs: "-rdms", Fabrics: "fabrics" },
  luns: { naa: "naa", lat: "-lat", iops: "-iops", kind: "kind", group: "group", size: "-size" },
  pvs: { claim: "claim", lat: "-lat", size: "-size", pods: "-pods" },
};

/** The list the question compiled to: the same API and columns as its page, paged by the server. */
export function AskTableView({ t }: { t: AskTable }) {
  const wide = useWide();
  const [sort, setSort] = useState(t.Params.sort ?? (t.List === "pvs" || t.List === "vms" ? "-lat" : ""));
  const base = t.API.split("?")[0];
  const url = useMemo(() => (offset: number, limit: number) => {
    const p = new URLSearchParams(t.Params);
    if (sort) p.set("sort", sort);
    else p.delete("sort");
    p.set("offset", String(offset));
    p.set("limit", String(limit));
    return `${base}?${p}`;
  }, [base, t.Params, sort]);
  const head = (
    <div className="ask-tbl-h">
      <span className="note">{num(t.Total)} {t.Total === 1 ? "row" : "rows"} · {t.Title}</span>
      <span className="ask-tbl-tools">
        <PinButton t={t} />
        <Link className="btn xs" to={t.Open}>Open as list</Link>
      </span>
    </div>
  );
  if (t.List === "reclaim") return <div className="ask-tbl">{head}<ReclaimRows api={t.API} /></div>;
  const common = { queryKey: ["ask-table", t.API, sort], url, sort, onSort: setSort, sortable: sortables[t.List], height: 360, fit: true, uniform: true, rowHeight: 46 };
  return (
    <div className="ask-tbl st-1l">
      {head}
      {t.List === "vms" ? <PagedTable<VMRow> {...common} columns={wide ? vmColumns : vmNarrow} label="Ask VMs" stats={vmStatRef} />
        : t.List === "luns" ? <PagedTable<LUNRow> {...common} columns={wide ? lunColumns : lunNarrow} label="Ask LUNs" stats={lunStatRef} />
        : <PagedTable<PVRow> {...common} columns={pvColumns} label="Ask volumes" stats={pvStatRef} />}
    </div>
  );
}

const RPAGE = 10;
function ReclaimRows({ api: path }: { api: string }) {
  const [offset, setOffset] = useState(0);
  const sep = path.includes("?") ? "&" : "?";
  const q = useQuery({ queryKey: ["ask-reclaim", path, offset], queryFn: ({ signal }) => api<Reclaim>(`${path}${sep}offset=${offset}&limit=${RPAGE}`, signal), placeholderData: keepPreviousData });
  if (!q.data) return <p className="note">{q.isError ? "Could not load the list." : "Loading…"}</p>;
  const d = q.data;
  return (
    <>
      <table className="st-tbl fixed st-1l">
        <colgroup><col style={{ width: "34%" }} /><col style={{ width: "16%" }} /><col style={{ width: "12%" }} /><col /></colgroup>
        <thead><tr><th>Object</th><th>Where</th><th className="n">Back</th><th>Evidence</th></tr></thead>
        <tbody>
          {d.Rows.map((it, i) => (
            <tr key={it.Kind + it.Where + it.Name + i}>
              <td><ReclaimObj it={it} /></td>
              <td>{it.Where ? arrayLabel(it.Where) : <span className="muted">not polled</span>}</td>
              <td className="n">{it.AllocBytes != null ? bytes(it.AllocBytes) : <span className="muted">–</span>}</td>
              <td title={it.Detail}>{reclaimEvidence(it)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <div className="st-foot">
        <span>{d.Total ? `${num(offset + 1)} to ${num(offset + d.Rows.length)} of ${num(d.Total)}` : ""}</span>
        <span style={{ display: "flex", gap: 6 }}>
          <button type="button" className="btn xs" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - RPAGE))}>Previous</button>
          <button type="button" className="btn xs" disabled={offset + RPAGE >= d.Total} onClick={() => setOffset(offset + RPAGE)}>Next</button>
        </span>
      </div>
    </>
  );
}

// ---- The small chart ----

// One colour per series, in order: the design's ink, fabric A, critical, fabric B, then quieter ones.
const colours = ["#1e1b2e", "#4b3a9c", "#cf3f1c", "#e8902a", "#1b7f8a", "#8d8399", "#2f6b3a", "#8a5a00"];
const pad = (n: number) => String(n).padStart(2, "0");

/** Name a series by the labels that differ between series (or all of them when there is one). */
function seriesName(c: AskChart, i: number): string {
  const l = c.Series[i].Labels;
  const keys = Object.keys(l).filter((k) => k !== "instance" && (c.Series.length === 1 || c.Series.some((s) => s.Labels[k] !== l[k])));
  return keys.map((k) => l[k]).join(" ") || `series ${i + 1}`;
}

export function QueryChart({ c, height = 170 }: { c: AskChart; height?: number }) {
  const box = useRef<HTMLDivElement>(null);
  const data = useMemo(() => {
    const xs = new Set<number>();
    for (const s of c.Series) for (const p of s.Points) xs.add(p[0]);
    const x = [...xs].sort((a, b) => a - b);
    const at = new Map(x.map((t, i) => [t, i]));
    const ys = c.Series.map((s) => {
      const y: (number | null)[] = new Array(x.length).fill(null);
      for (const p of s.Points) y[at.get(p[0])!] = Number.isFinite(p[1]) ? p[1] : null;
      return y;
    });
    return [x, ...ys] as uPlot.AlignedData;
  }, [c]);
  useEffect(() => {
    if (!box.current || !c.Series.length) return;
    const long = c.End - c.Start > 2 * 86400;
    const fmtX = (t: number) => { const d = new Date(t * 1000); return long ? `${d.getDate()}/${d.getMonth() + 1}` : `${pad(d.getHours())}:${pad(d.getMinutes())}`; };
    const u = new uPlot({
      width: box.current.clientWidth || 600, height,
      legend: { show: c.Series.length > 1 },
      cursor: { drag: { x: false, y: false } },
      scales: { x: { time: false } },
      axes: [
        { values: (_u, v) => v.map(fmtX), grid: { stroke: "#efe5d9", width: 1 }, font: "11px Inter, sans-serif" },
        { label: c.Unit, grid: { stroke: "#efe5d9", width: 1 }, font: "11px Inter, sans-serif", size: 50 },
      ],
      series: [{ value: (_u, v) => (v == null ? "" : fmtDateTime(new Date(v * 1000))) },
        ...c.Series.map((_, i) => ({ label: seriesName(c, i), stroke: colours[i % colours.length], width: i === 0 ? 1.75 : 1.25, spanGaps: false }))],
    }, data, box.current);
    const ro = new ResizeObserver(() => u.setSize({ width: box.current?.clientWidth || 600, height }));
    ro.observe(box.current);
    return () => { ro.disconnect(); u.destroy(); };
  }, [c, data, height]);
  return (
    <div className="ask-chart">
      {c.Series.length ? <div ref={box} role="img" aria-label={`${c.Title}: chart of ${c.Series.length} series`} /> : <p className="note">No samples in this window.</p>}
      <details className="ask-steps"><summary>Query</summary><code className="ask-q-code">{c.Query}</code><span className="note"> step {c.Step}s{c.Total > c.Series.length ? `, ${c.Series.length} of ${c.Total} series` : ""}</span></details>
    </div>
  );
}

/** One pinned list on Home: its live count and a link to the list. */
export function PinnedRow({ p, onRemove }: { p: Pinned; onRemove: () => void }) {
  const sep = p.API.includes("?") ? "&" : "?";
  const q = useQuery({ queryKey: ["pin", p.API], queryFn: ({ signal }) => api<{ Total: number }>(`${p.API}${sep}limit=1`, signal), retry: false, staleTime: 60_000 });
  return (
    <li>
      <span className="hm-pt"><Link to={p.Open}>{p.Title}</Link></span>
      <b className="hm-r">{q.data ? num(q.data.Total) : q.isError ? "?" : "…"}</b>
      <button type="button" className="linkish ask-unpin" onClick={onRemove} aria-label={`Unpin ${p.Title}`} title="Remove from My lists">×</button>
    </li>
  );
}
