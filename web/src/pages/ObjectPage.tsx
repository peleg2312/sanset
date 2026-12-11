import "uplot/dist/uPlot.min.css";
import "./objects.css";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useLocation, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import uPlot from "uplot";
import { api, num, type DefMarker, type ObjCell, type ObjMetric, type ObjPageResp, type ObjTable } from "../api";
import { Failed, Loading } from "../components/Status";
import { fmtDateTime } from "../format";
import { DefMarkNote, defMarkPlugin, defPlatform, useDefMarks } from "../components/DefMarks";

// One page for every object SANset knows that has no page of its own (NetApp volume,
// aggregate, node, SVM; PowerMax SRP, director, port; PowerFlex pool, SDS, SDC;
// datastore, vCenter, cluster...). The API decides what to show (internal/api/obj.go);
// this draws it the same way for every kind: what it sits in, the verdict in plain
// words, its numbers (now, average, peak, normal, limit), history, problems and the
// objects below it, busiest first.

const RANGES = [["1h", "1 hour"], ["6h", "6 hours"], ["24h", "24 hours"], ["7d", "7 days"]] as const;

/** A value with its unit, short. */
export function fmtObj(v: number | null | undefined, unit?: string): string {
  if (v == null || !isFinite(v)) return "–";
  switch (unit) {
    case "ms": return v < 10 ? `${v.toFixed(v < 1 ? 2 : 1)} ms` : `${Math.round(v)} ms`;
    case "us": return fmtObj(v / 1000, "ms");
    case "%": return `${v < 10 ? v.toFixed(1) : Math.round(v)}%`;
    case "ratio": return `${(v * 100).toFixed(v < 0.1 ? 1 : 0)}%`;
    case "iops": return `${short(v)} IOPS`;
    case "MB/s": return `${v < 10 ? v.toFixed(1) : num(Math.round(v))} MB/s`;
    case "bytes": return bytes(v);
    case "x": return `×${v < 10 ? v.toFixed(1) : Math.round(v)}`;
    case "/s": return `${short(v)}/s`;
    case "count": return num(Math.round(v));
    case "KB": return `${v < 10 ? v.toFixed(1) : Math.round(v)} KB`;
    case "dBm": return `${v.toFixed(1)} dBm`;
    case "days": return `${Math.round(v)} days`;
    case undefined: case "": return short(v);
  }
  return `${short(v)} ${unit}`;
}

function short(v: number): string {
  const a = Math.abs(v);
  if (a >= 1e6) return `${(v / 1e6).toFixed(1)}M`;
  if (a >= 1e4) return `${Math.round(v / 1e3)}k`;
  if (a >= 1e3) return `${(v / 1e3).toFixed(1)}k`;
  if (a >= 10 || Number.isInteger(v)) return `${Math.round(v)}`;
  return v.toFixed(1);
}

function bytes(v: number): string {
  const u = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0;
  while (Math.abs(v) >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(1)} ${u[i]}`;
}

const toneIcon: Record<string, string> = { crit: "✕", warn: "!", ok: "✓", unknown: "?", info: "i" };

function Tone({ t }: { t?: string }) {
  return <span className={`ob-ico ${t || "info"}`} aria-hidden="true">{toneIcon[t || "info"] ?? "i"}</span>;
}

/** One number: now big, then average, peak, normal, and a bar to its limit. */
function Tile({ m }: { m: ObjMetric }) {
  const lim = m.Limit && m.Now != null ? Math.min(1, m.Now / m.Limit) : null;
  return (
    <div className={`ob-tile ${m.Tone ?? ""}`} title={m.Note || undefined}>
      <small>{m.Label}</small>
      <b className={m.Tone === "crit" ? "crit" : m.Tone === "warn" ? "warn" : undefined}>{fmtObj(m.Now, m.Unit)}</b>
      <span className="ob-sub">
        avg {fmtObj(m.Avg, m.Unit)} · {m.Lower ? "low" : "peak"} {fmtObj(m.Peak, m.Unit)}{m.PeakAt ? <span className="muted" title={fmtDateTime(m.PeakAt * 1000)}> @{new Date(m.PeakAt * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span> : null}
      </span>
      {m.Normal != null && <span className="ob-sub">normal {fmtObj(m.Normal, m.Unit)}{m.Now != null && m.Normal > 0 && m.Now / m.Normal >= 1.5 ? <b className="ob-x"> ×{(m.Now / m.Normal).toFixed(1)}</b> : null}</span>}
      {lim != null && (
        <span className="ob-lim" title={`${m.LimitLabel ?? "Limit"} ${fmtObj(m.Limit, m.Unit)}`}>
          <i style={{ width: `${Math.round(lim * 100)}%` }} className={lim >= 0.95 ? "crit" : lim >= 0.8 ? "warn" : ""} />
          <em>{Math.round(lim * 100)}% of {m.LimitLabel ?? "limit"} {fmtObj(m.Limit, m.Unit)}</em>
        </span>
      )}
      {m.Note && m.Tone && m.Tone !== "ok" && <span className="ob-note">{m.Note}</span>}
    </div>
  );
}

const COLORS = ["#cf3f1c", "#4b3a9c", "#e8902a", "#2f6b3a", "#7a5c99", "#a35a0c"];

/** The history of the metrics of one group (same unit) on one chart, with limits dashed. */
function Chart({ ms, title, defs = [] }: { ms: ObjMetric[]; title: string; defs?: DefMarker[] }) {
  const ref = useRef<HTMLDivElement>(null);
  const unit = ms[0]?.Unit;
  // A new definition at an upgrade (docs/definition-changes.md): on latency and space charts.
  const fam = unit === "ms" || unit === "us" ? "latency" : unit === "bytes" ? "capacity" : "workload";
  const marks = defs.filter((m) => m.Family === fam);
  const markKey = marks.map((m) => m.ID).join("|");
  const data = useMemo(() => {
    const ts = [...new Set(ms.flatMap((m) => (m.Points ?? []).map((p) => p[0])))].sort((a, b) => a - b);
    const idx = new Map(ts.map((t, i) => [t, i]));
    const cols: (number | null)[][] = ms.map((m) => {
      const c: (number | null)[] = new Array(ts.length).fill(null);
      for (const [t, v] of m.Points ?? []) c[idx.get(t)!] = v;
      return c;
    });
    const lims = ms.filter((m) => m.Limit).map((m) => ts.map(() => m.Limit!));
    return { ts, cols, lims };
  }, [ms]);
  useEffect(() => {
    if (!ref.current || data.ts.length < 2) return;
    const el = ref.current;
    const series: uPlot.Series[] = [{}];
    ms.forEach((m, i) => series.push({ label: m.Label, stroke: COLORS[i % COLORS.length], width: 1.5, value: (_u, v) => fmtObj(v, unit) }));
    ms.filter((m) => m.Limit).forEach((m) => series.push({ label: `${m.LimitLabel ?? "limit"}`, stroke: "#b4350f", dash: [6, 4], width: 1, value: (_u, v) => fmtObj(v, unit) }));
    const u = new uPlot({
      width: el.clientWidth || 600, height: 170, series,
      axes: [{}, { size: 84, values: (_u, vs) => vs.map((v) => fmtObj(v, unit)) }],
      legend: { live: true }, cursor: { drag: { x: false, y: false } }, plugins: [defMarkPlugin(marks)],
      scales: { y: { range: (_u, lo, hi) => [Math.min(0, lo), hi > 0 ? hi * 1.1 : 1] } },
    }, [data.ts, ...data.cols, ...data.lims] as uPlot.AlignedData, el);
    const ro = new ResizeObserver(() => u.setSize({ width: el.clientWidth, height: 170 }));
    ro.observe(el);
    return () => { ro.disconnect(); u.destroy(); };
  }, [data, ms, unit, markKey]);
  if (data.ts.length < 2) return null;
  const inRange = marks.filter((m) => { const t = Date.parse(m.At) / 1000; return t >= data.ts[0] && t <= data.ts[data.ts.length - 1]; });
  return (
    <div className="ob-chart">
      <h3>{title}</h3>
      <div ref={ref} />
      <DefMarkNote marks={inRange} />
    </div>
  );
}

function Cell({ c, unit }: { c: ObjCell; unit?: string }) {
  const body = c.Num != null ? fmtObj(c.Num, unit) : c.Text ?? "";
  const cls = c.Tone === "crit" ? "crit" : c.Tone === "warn" ? "warn" : c.Tone === "ok" ? "ok" : undefined;
  const inner = c.Href ? (c.Href.startsWith("/") ? <Link to={c.Href}>{body}</Link> : <a href={c.Href}>{body}</a>) : body;
  return <td className={unit ? "n" : undefined} title={c.Hint}><span className={cls}>{inner || <span className="muted">–</span>}</span></td>;
}

function Table({ t }: { t: ObjTable }) {
  const [open, setOpen] = useState(t.Open);
  const [filter, setFilter] = useState("");
  const [more, setMore] = useState(25);
  const [sort, setSort] = useState<{ i: number; desc: boolean } | null>(null);
  const rows = useMemo(() => {
    let r = t.Rows ?? [];
    if (filter) {
      const f = filter.toLowerCase();
      r = r.filter((x) => x.Cells.some((c) => (c.Text ?? "").toLowerCase().includes(f)));
    }
    if (sort) {
      const { i, desc } = sort;
      r = [...r].sort((a, b) => {
        const x = a.Cells[i], y = b.Cells[i];
        const d = x?.Num != null || y?.Num != null ? (x?.Num ?? -Infinity) - (y?.Num ?? -Infinity) : (x?.Text ?? "").localeCompare(y?.Text ?? "");
        return desc ? -d : d;
      });
    }
    return r;
  }, [t.Rows, filter, sort]);
  const id = `ob-t-${t.Key}`;
  return (
    <section className="pn ob-tbl" aria-labelledby={id}>
      <div className="ph">
        <h2 id={id}><button type="button" className="linkish ob-fold" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "▾" : "▸"} {t.Title}</button><span className="count">{num(t.Total)}</span></h2>
        <div className="tools">
          {open && (t.Rows?.length ?? 0) > 10 && <input className="inp" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label={`Filter ${t.Title}`} />}
          {t.More && <Link className="btn xs" to={t.More}>Open the full list</Link>}
        </div>
      </div>
      {open && (
        <>
          {t.Note && <p className="note ob-tnote">{t.Note}</p>}
          <div className="scroll">
            <table>
              <thead><tr>{t.Cols.map((c, i) => (
                <th key={c.Key} className={c.Unit ? "n" : undefined} title={c.Title}>
                  <button type="button" className="linkish" onClick={() => setSort({ i, desc: sort?.i === i ? !sort.desc : !!c.Unit })}>{c.Label}{sort?.i === i ? (sort.desc ? " ▾" : " ▴") : ""}</button>
                </th>))}</tr></thead>
              <tbody>
                {rows.slice(0, more).map((r, j) => (
                  <tr key={j} className={r.Tone === "crit" ? "hot" : undefined}>{r.Cells.map((c, i) => <Cell key={i} c={c} unit={t.Cols[i]?.Unit} />)}</tr>
                ))}
                {!rows.length && <tr><td colSpan={t.Cols.length} className="muted">None.</td></tr>}
              </tbody>
            </table>
          </div>
          {rows.length > more && <div className="st-foot"><span>{num(more)} of {num(rows.length)}</span><button type="button" className="more" onClick={() => setMore(more + 100)}>Show more</button></div>}
          {t.Total > (t.Rows?.length ?? 0) && <p className="note ob-tnote">Showing the first {num(t.Rows?.length ?? 0)} of {num(t.Total)}.</p>}
        </>
      )}
    </section>
  );
}

const groupTitle: Record<string, string> = { latency: "Latency", load: "Load", iops: "IOPS", mbps: "Throughput", busy: "How busy", space: "Space", errors: "Errors", qos: "QoS", cp: "Consistency points", cpu: "CPU" };
Object.assign(groupTitle, { domains: "CPU domains", fcp: "FC ports", b2b: "Back-to-back consistency points" }); // NetApp node and aggregate (obj_netapp.go)

export function ObjectPage() {
  const { kind = "" } = useParams();
  const loc = useLocation();
  const params = new URLSearchParams(loc.search);
  const [rng, setRng] = useState(params.get("range") || "6h");
  params.delete("range");
  const key = params.toString();
  const q = useQuery({
    queryKey: ["obj", kind, key, rng],
    queryFn: ({ signal }) => api<ObjPageResp>(`/api/obj/${encodeURIComponent(kind)}?${key}&range=${rng}`, signal),
    refetchInterval: 120_000, retry: false,
  });
  const defs = useDefMarks(defPlatform(kind), params.get("array") ?? params.get("cluster") ?? params.get("system") ?? undefined);
  if (q.isPending) return <Loading what={kind} />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const ms = d.Metrics ?? [];
  // One chart per group and unit.
  const groups = new Map<string, ObjMetric[]>();
  for (const m of ms) {
    if (!(m.Points?.length)) continue;
    const g = `${m.Group}|${m.Unit}`;
    groups.set(g, [...(groups.get(g) ?? []), m]);
  }
  const v = d.Verdict;
  return (
    <div className="ob">
      <nav className="ob-up" aria-label="Where it sits">
        {(d.Up ?? []).map((u, i) => (
          <span key={i}>{i ? <span className="ob-sep">›</span> : null}<small>{u.Kind}</small> {u.Href ? <Link to={u.Href}>{u.Name}</Link> : <b>{u.Name}</b>}</span>
        ))}
      </nav>
      <div className="pagehead">
        <div>
          <div className="ttl">{d.Concept && d.Concept !== d.KindLabel ? <span className="tag ob-concept" title={d.ConceptOf}>{d.Concept}</span> : null}<span className="tag info" title={d.ConceptOf}>{d.KindLabel}</span><h1>{d.Name}</h1></div>
          {d.ConceptOf && <p className="note" style={{ margin: 0 }}>{d.ConceptOf}</p>}
          {d.Sub && <p className="note" style={{ margin: 0 }}>{d.Sub}</p>}
        </div>
        <div className="ob-acts">
          {(d.Actions ?? []).map((a) => a.Href && <Link key={a.Href} className="btn xs" to={a.Href}>{a.Name}</Link>)}
        </div>
      </div>

      <section className={`pn ob-verdict ${v.Tone}`} aria-label="Is it normal">
        <h2><Tone t={v.Tone} /> {v.Title}</h2>
        {(v.Lines?.length ?? 0) > 0 && (
          <ul>
            {v.Lines!.map((l, i) => (
              <li key={i}><Tone t={l.Tone} /> <span>{l.Text}{l.Href && <> <Link to={l.Href}>{l.LinkText || "Open"}</Link></>}</span></li>
            ))}
          </ul>
        )}
      </section>

      {ms.length > 0 && (
        <section className="pn" aria-labelledby="ob-h-now">
          <div className="ph">
            <h2 id="ob-h-now">Its numbers</h2>
            <div className="tools seg" role="group" aria-label="Time range">
              {RANGES.map(([k, l]) => <button key={k} type="button" className={`btn xs${rng === k ? " primary" : ""}`} aria-pressed={rng === k} onClick={() => setRng(k)}>{l}</button>)}
            </div>
          </div>
          <div className="ob-tiles">{ms.map((m) => <Tile key={m.Key} m={m} />)}</div>
          <p className="note ob-tnote">Now is the last sample; average and peak over the last {RANGES.find((r) => r[0] === rng)?.[1] ?? rng}; normal is the median of the 7 days before.</p>
          <div className="ob-charts">
            {[...groups.entries()].map(([g, list]) => <Chart key={g} ms={list} title={groupTitle[list[0].Group] ?? list[0].Group} defs={defs} />)}
          </div>
        </section>
      )}

      {(d.Problems?.length ?? 0) > 0 && (
        <section className="pn" aria-labelledby="ob-h-prob">
          <div className="ph"><h2 id="ob-h-prob">Problems</h2><span className="count">{d.Problems!.length}</span></div>
          <ul className="ob-lines">
            {d.Problems!.map((p, i) => <li key={i}><Tone t={p.Tone} /> <span>{p.Text}{p.Href && <> <Link to={p.Href}>{p.LinkText || "Open"}</Link></>}</span></li>)}
          </ul>
        </section>
      )}

      {(d.Facts?.length ?? 0) > 0 && (
        <section className="pn" aria-labelledby="ob-h-facts">
          <div className="ph"><h2 id="ob-h-facts">About it</h2></div>
          <dl className="ob-facts">
            {d.Facts!.map((f, i) => (
              <div key={i} title={f.Title}><dt>{f.Label}</dt><dd className={f.Tone === "crit" ? "crit" : f.Tone === "warn" ? "warn" : undefined}>{f.Href ? <Link to={f.Href}>{f.Value}</Link> : f.Value || <span className="muted">–</span>}</dd></div>
            ))}
          </dl>
        </section>
      )}

      {(d.Tables ?? []).map((t) => <Table key={t.Key} t={t} />)}

      {(d.Notes?.length ?? 0) > 0 && (
        <details className="pn ob-notes"><summary>What SANset cannot see here</summary><ul>{d.Notes!.map((n, i) => <li key={i}>{n}</li>)}</ul></details>
      )}
    </div>
  );
}
