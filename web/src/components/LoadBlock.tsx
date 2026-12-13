import { RangePicker, rangeWords, useChartRange } from "../components/RangePicker";
import "uplot/dist/uPlot.min.css";
import { useEffect, useRef, type ReactNode } from "react";
import uPlot from "uplot";
import { UPlot24, gridStroke } from "../uplot24";
import { hoverTip } from "./hoverTip";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ms, refLink, refName, type DeviceHealth, type LunLoad, type Series, type VMStat } from "../api";
import { lunLoadQ } from "../queries";
import { bpsText, iopsText, maxWhat, totalText } from "../format";
import { useStat } from "./Stats";
import { fitAxis } from "../axis";

const HEIGHT = 150;
const GRID = () => ({ stroke: gridStroke(), width: 1 });
const AXIS_FONT = "11px Inter, sans-serif";
const pad = (n: number) => String(n).padStart(2, "0");
const hhmm = (t: number) => { const d = new Date(t * 1000); return `${pad(d.getHours())}:${pad(d.getMinutes())}`; };
type Line = [string, string, string, number[]?]; // series key, label, colour, dash (a max line)

/** A two-line uPlot of load (IOPS or bytes per second) over time. */
function LoadChart({ d, lines, fmt, label }: { d: LunLoad; lines: Line[]; fmt: (n: number) => string; label: string }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current) return;
    const pts = lines.map(([k]) => (d.Series[k]?.[0]?.Points ?? []) as Series["Points"]);
    const x = [...new Set(pts.flatMap((p) => p.map(([t]) => t)))].sort((a, b) => a - b);
    const ys = pts.map((p) => { const m = new Map(p); return x.map((t) => m.get(t) ?? null); });
    const multiDay = x.length > 1 && x[x.length - 1] - x[0] > 2 * 86400;
    const plot = new UPlot24({
      width: el.current.clientWidth, height: HEIGHT, legend: { show: false }, cursor: { points: { size: 6 } },
      plugins: [hoverTip({ fmt: (v) => fmt(v), skip: () => false })],
      scales: { y: { range: (_u, _min, max) => [0, Math.max(max, 1) * 1.1] } },
      series: [{}, ...lines.map(([, l, stroke, dash]) => ({ label: l, stroke, width: dash ? 1 : 1.5, dash, spanGaps: false, points: { show: false } }))],
      axes: [
        { stroke: "#6a6175", font: AXIS_FONT, grid: GRID(), ticks: { show: false }, size: 30,
          values: (_u, sp) => sp.map((t) => (multiDay && new Date(t * 1000).getHours() === 0 ? new Date(t * 1000).toLocaleDateString("en-GB", { day: "numeric", month: "short" }) : hhmm(t))) },
        { stroke: "#6a6175", font: AXIS_FONT, grid: GRID(), ticks: { show: false }, size: fitAxis(62), values: (_u, sp) => sp.map((v) => fmt(v)) },
      ],
    }, [x, ...ys] as uPlot.AlignedData, el.current);
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: HEIGHT }));
    ro.observe(el.current);
    return () => { ro.disconnect(); plot.destroy(); };
  }, [d, lines, fmt]);
  const last = (k: string) => { const p = d.Series[k]?.[0]?.Points; return p?.length ? p[p.length - 1][1] : null; };
  return (
    <div className="lb-chart">
      <ul className="lat-legend" aria-label={`${label} legend`}>
        <li><b>{label}</b></li>
        {lines.map(([k, l, c, dash]) => <li key={k}><span className="lat-sw" style={{ borderTop: `2px ${dash ? "dashed" : "solid"} ${c}` }} aria-hidden="true" />{l}<b>{last(k) != null ? fmt(last(k)!) : "–"}</b></li>)}
      </ul>
      <div ref={el} className="lat-plot" role="img" aria-label={`${label} of this LUN over time`} />
    </div>
  );
}

type Row = { k: string; label: string; now?: number | null; normal?: number | null; fmt: (n: number | null | undefined) => string; group?: boolean; q?: string };

/**
 * The LUN page's Load block: read and write IOPS, MB/s and latency now against normal, the source named,
 * a chart of IOPS and MB/s, and for a datastore or RDM the sum of its VMs (Aria) next to the array's total.
 */
export function LoadBlock({ naa, h, kind, vmRefs }: { naa: string; h: DeviceHealth | undefined; kind: "datastore" | "rdm" | "other"; vmRefs: string[] | null }) {
  const [range, setRange] = useChartRange();
  const lq = useQuery(lunLoadQ(naa, range));
  const st = useStat(naa, "lun");
  const d = lq.data;
  const s: VMStat | null | undefined = st.data;
  if (lq.isPending) return <section className="pn" aria-busy="true" aria-label="Load"><div className="ph"><h2>Load</h2><span className="note">checking…</span></div><div className="pb"><div className="skel" style={{ height: 90, borderRadius: 10 }} /></div></section>;
  if (lq.isError || !d || !d.Source) return null; // no array numbers for this LUN: the VMs table below carries what Aria has
  const grp = d.Scope === "group";
  const split = !!(d.ReadIOPS || d.WriteIOPS);
  const bsplit = !!(d.ReadBps || d.WriteBps);
  const rows: Row[] = [
    ...(split ? [{ k: "rio", q: "read_iops", label: "Read IOPS", now: d.ReadIOPS?.Now, normal: d.ReadIOPS?.Normal, fmt: iopsText }, { k: "wio", q: "write_iops", label: "Write IOPS", now: d.WriteIOPS?.Now, normal: d.WriteIOPS?.Normal, fmt: iopsText }] : []),
    { k: "tio", q: "iops", label: split ? "Total IOPS" : "IOPS", now: d.IOPS?.Now, normal: d.IOPS?.Normal, fmt: iopsText },
    ...(bsplit ? [{ k: "rb", q: "read_bps", label: "Read MB/s", now: d.ReadBps?.Now, normal: d.ReadBps?.Normal, fmt: bpsText }, { k: "wb", q: "write_bps", label: "Write MB/s", now: d.WriteBps?.Now, normal: d.WriteBps?.Normal, fmt: bpsText }] : []),
    { k: "tb", q: "bps", label: bsplit ? "Total MB/s" : "MB/s", now: d.Bps?.Now, normal: d.Bps?.Normal, fmt: bpsText },
    { k: "rl", label: "Read latency", now: s?.Read, normal: s?.ReadNormal, fmt: (n) => ms(n) },
    { k: "wl", label: "Write latency", now: s?.Write, normal: s?.WriteNormal, fmt: (n) => ms(n) },
  ];
  const vl = h?.VMsLoad;
  const vms = (h?.VMsTotal ?? vmRefs?.length ?? 0);
  // The max line (dashed) next to each average where it says more than the average: Harvest's own samples, finer
  // than the 5-min line, or any source when a step holds several 5-min samples. PowerMax and PowerFlex at a 5-min
  // step: the max is the average itself, so only the range's highest is shown (rangeNote).
  const fine = d.MaxKind === "array" || (d.Step !== "" && d.Step !== "5m0s" && d.Step !== "5m");
  const withMax = (ls: Line[]): Line[] => ls.flatMap((l) => (fine && d.Series[`${l[0]}_max`]?.length ? [l, [`${l[0]}_max`, `${l[1]} max`, l[2], [4, 3]] as Line] : [l]));
  const iopsLines: Line[] = withMax(split ? [["read_iops", "Read", "#4b3a9c"], ["write_iops", "Write", "#cf3f1c"]] : [["iops", "IOPS", "#463c55"]]);
  const bpsLines: Line[] = withMax(bsplit ? [["read_bps", "Read", "#4b3a9c"], ["write_bps", "Write", "#cf3f1c"]] : [["bps", "MB/s", "#463c55"]]);
  const maxHead = d.MaxKind === "array5" ? "Max 5-min" : "Max";
  const maxTitle = `${maxWhat(d.MaxKind)}: in the last 15 minutes, and in the chosen range`;
  const rangeLabel = rangeWords(range);
  const hasMax = !!(d.Max || d.RangeMax);
  const hasSeries = Object.values(d.Series).some((x) => x.length);
  const arrIOPS = d.IOPS?.Now, arrBps = d.Bps?.Now;
  const vmIOPS = vl && (vl.ReadIOPS != null || vl.WriteIOPS != null) ? (vl.ReadIOPS ?? 0) + (vl.WriteIOPS ?? 0) : undefined;
  const vmBps = vl && (vl.ReadBps != null || vl.WriteBps != null) ? (vl.ReadBps ?? 0) + (vl.WriteBps ?? 0) : undefined;
  const vmWho: ReactNode = kind === "rdm"
    ? <>RDM of {(vmRefs ?? []).slice(0, 3).map((r, i) => <span key={r}>{i ? ", " : ""}<Link to={refLink("vm", r)}>{refName(r)}</Link></span>)}</>
    : <>Datastore's {vms} VM{vms === 1 ? "" : "s"}</>;
  return (
    <section className="pn lb" aria-labelledby="h-load">
      <div className="ph">
        <h2 id="h-load">Load<span className="count">{d.Source}</span></h2>
        <span className="note">{grp ? `Storage group ${d.Object}: this device has no numbers of its own, so these are the whole group's` : `This LUN's own numbers (${d.Source}, ${d.Object}), 15-minute average vs 4-week normal`}</span>
      </div>
      <div className="scroll">
        <table className="st-tbl lb-tbl">
          <thead><tr><th>{grp ? "Storage group" : "This LUN"}</th><th className="n" title="15-minute average">Now</th>{hasMax && <th className="n" title={maxTitle}>{maxHead}, 15 min</th>}{hasMax && <th className="n" title={maxTitle}>{maxHead}, {rangeLabel}</th>}<th className="n">Normal</th></tr></thead>
          <tbody>
            {rows.map((r) => <tr key={r.k}><td>{r.label}</td><td className="n"><b>{r.fmt(r.now)}</b></td>{hasMax && <td className="n">{r.q ? r.fmt(d.Max?.[r.q]) : ""}</td>}{hasMax && <td className="n">{r.q ? r.fmt(d.RangeMax?.[r.q]) : ""}</td>}<td className="n">{r.fmt(r.normal)}</td></tr>)}
          </tbody>
        </table>
      </div>
      {hasMax && <p className="note lb-note">Max: {maxWhat(d.MaxKind)}.{d.MaxKind === "array5" ? " At a 5-min step the max is the average itself, so the chart draws the average only." : ""}</p>}
      {(!split || !bsplit) && <p className="note lb-note">{d.Source === "Unisphere" && !grp ? "Unisphere reports a device's I/O and MB/s as one total, not read and write apart." : d.Source === "Unisphere" ? "Unisphere reports a storage group's MB/s as one total, not read and write apart." : "This source does not report read and write apart here."}</p>}
      {kind !== "other" && (
        <p className="lb-vms">
          <span><b>Array, this LUN</b> {totalText(arrIOPS, arrBps)}{d.Max?.iops != null || d.Max?.bps != null ? <span className="muted"> · max {totalText(d.Max?.iops, d.Max?.bps)}</span> : null}</span>
          <span><b>{vmWho} (Aria, each VM's whole load: all its disks)</b> {vmIOPS != null || vmBps != null ? <>{vl?.ReadIOPS != null || vl?.WriteIOPS != null ? `${iopsText(vl?.ReadIOPS)} read + ${iopsText(vl?.WriteIOPS)} write IOPS` : "–"}{vmBps != null ? `, ${bpsText(vmBps)}` : ""}</> : "no numbers from Aria"}</span>
          {vms > (vl?.VMs ?? 0) && vl && <span className="muted">first {vl.VMs} of {vms} VMs</span>}
          {vmIOPS != null && arrIOPS != null && <span className="muted" title="Aria gives each VM's whole load, not per disk; the array sees this LUN only, after host caching">{vmIOPS > arrIOPS * 1.2
            ? `The VMs do ${Math.round(vmIOPS / Math.max(arrIOPS, 1))}× this LUN's IOPS: their numbers count all their disks (other LUNs and datastores), and the host cache answers some reads. Not a fault by itself; if the VMs have no other disks, check that the datastore maps to this LUN.`
            : vmIOPS < arrIOPS * 0.8 ? "The array sees more than these VMs do: other users of the LUN (other hosts, backups, snapshots, Storage vMotion)" : "VMs and array agree"}</span>}
        </p>
      )}
      {hasSeries && (
        <div className="lb-charts">
          <RangePicker value={range} onChange={setRange} />
          <LoadChart d={d} lines={iopsLines} fmt={iopsText0} label="IOPS" />
          <LoadChart d={d} lines={bpsLines} fmt={bpsText0} label="Throughput" />
        </div>
      )}
    </section>
  );
}

const iopsText0 = (n: number) => iopsText(n);
const bpsText0 = (n: number) => bpsText(n);
