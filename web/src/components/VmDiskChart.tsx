import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { fmtDateTime, type ArrayDisk, type Change, type Latency } from "../api";
import { LIVE_RANGES, arrayViewQ, latencyQ, vmChartLiveQ, vmLiveCheckQ } from "../queries";
import { LatencyChart, vmBands, vmIopsLines, vmCpuLines, vmCpuMax5Lines, vmIopsMax5Lines, vmKbpsLines, vmKbpsMax5Lines, vmLines, type ChartExtra, type ChartLine, type ChartUnit } from "./LatencyChart";
import { chartWindow, rangeSecs } from "./RangePicker";

// The VM page's disk chart: latency, IOPS or throughput as Aria gives them (5-minute averages), the worst
// 20 s of each 5 minutes where this Aria keeps it, and on request the VM's devices as the arrays measure
// them, every minute for NetApp (docs/diagnosis.md, "Inside the 5 minutes").

type View = "lat" | "iops" | "kbps" | "cpu";
const views: [View, string, ChartLine[], ChartUnit][] = [
  ["lat", "Latency", vmLines, "ms"],
  ["iops", "IOPS", vmIopsLines, "IO/s"],
  ["kbps", "Throughput", vmKbpsLines, "KB/s"],
  ["cpu", "CPU", vmCpuLines, "%"],
];
// One colour per device, apart from the VM's own red and purple.
const diskColors = ["#2f7d6d", "#8a5a00", "#3a7bd5", "#a0458f"];
const everyText = (e: string | undefined) => (e === "1m" ? "every 1 min" : `every ${(e ?? "5m").replace("m", " min")}`);

/** The overlay lines for the chosen devices: write and read from the array, the fabric's ECT when measured. */
function overlay(disks: ArrayDisk[], on: Set<string>): ChartExtra[] {
  const out: ChartExtra[] = [];
  disks.forEach((d, i) => {
    if (!on.has(d.NAA)) return;
    const stroke = diskColors[i % diskColors.length];
    const name = d.Disk || d.NAA;
    const w = d.Write?.[0]?.Points;
    const r = d.Read?.[0]?.Points;
    const f = d.Fabric?.[0]?.Points;
    if (w?.length) out.push({ key: `${d.NAA}w`, label: `${name} write, array, ${everyText(d.Every)}`, stroke, dash: [2, 2], points: w });
    if (r?.length) out.push({ key: `${d.NAA}r`, label: `${name} read, array, ${everyText(d.Every)}`, stroke, dash: [1, 3], points: r });
    if (f?.length) out.push({ key: `${d.NAA}f`, label: `${name}, fabric (MDS flows), ${everyText(d.FabricEvery)}`, stroke, dash: [6, 2], points: f });
  });
  return out;
}

const max5Of: Partial<Record<View, ChartLine[]>> = { iops: vmIopsMax5Lines, kbps: vmKbpsMax5Lines, cpu: vmCpuMax5Lines };

/** The worst 5 minutes of a metric in the chart's range: the highest 5-min average and when. With 5-minute steps the
 * average series itself; with longer steps the highest 5-min average of each step (metric_max5), so only the step
 * it fell in is known ("in the 33 min to 14:33"). */
export function worst5(data: (Latency & { LiveFrom?: number }) | undefined, metric: string): { v: number; t: number; span: number } | null {
  const step = stepSeconds(data?.Step);
  const fromMax = step > 300 && (data?.Series[metric + "_max5"]?.length ?? 0) > 0;
  const liveFrom = data?.LiveFrom ?? Infinity;
  let best: { v: number; t: number; span: number } | null = null;
  const consider = (t: number, v: number) => { if (Number.isFinite(v) && (!best || v > best.v)) best = { v, t, span: fromMax && t < liveFrom ? step : 300 }; };
  for (const s of data?.Series[fromMax ? metric + "_max5" : metric] ?? []) {
    const fine: [number, number][] = [];
    for (const [t, v] of s.Points) {
      if (t >= liveFrom) fine.push([t, v]);
      else consider(t, v);
    }
    // vCenter's 20 s samples (the last hour): the average of each 5 minutes of them (15 samples), at its end.
    for (let i = 0; i + 15 <= fine.length; i++) {
      let sum = 0;
      for (let j = i; j < i + 15; j++) sum += fine[j][1];
      consider(fine[i + 14][0], sum / 15);
    }
    if (fine.length > 0 && fine.length < 15) consider(fine[fine.length - 1][0], fine.reduce((a, [, v]) => a + v, 0) / fine.length);
  }
  return best;
}
// "5m0s", "33m0s", "1h40m0s" (Go durations) in seconds.
function stepSeconds(st: string | undefined): number {
  const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(st ?? "");
  return m ? (+(m[1] ?? 0)) * 3600 + (+(m[2] ?? 0)) * 60 + (+(m[3] ?? 0)) : 300;
}
const pctText = (v: number) => `${v < 10 ? v.toFixed(1) : Math.round(v)}%`;
function whenText(w: { t: number; span: number }): string {
  if (w.span <= 300) return `5 min to ${fmtDateTime(w.t * 1000)}`;
  const m = Math.round(w.span / 60);
  return `in the ${m >= 120 ? `${Math.round(m / 60)} h` : `${m} min`} to ${fmtDateTime(w.t * 1000)}`;
}

export function VmDiskChart({ vc, name, range, marks, normal, slowAt }: {
  vc: string; name: string; range: string; marks?: Change[]; normal?: number | null; slowAt?: number | null;
}) {
  const [view, setView] = useState<View>("lat");
  const [arrayOn, setArrayOn] = useState(false);
  // The devices drawn: the slowest one until others are picked (4 devices of read and write lines hid the VM's own).
  const [picked, setPicked] = useState<Set<string> | null>(null);
  // A VM a vcenter source reads: within a day's range the last hour is vCenter's 20 s samples, in place of the
  // 5-minute line (queries.ts vmChartLiveQ).
  const check = useQuery(vmLiveCheckQ(vc, name));
  const vcFed = !!check.data?.Covered;
  const live = vcFed && LIVE_RANGES.has(range);
  const chartQ = (live ? vmChartLiveQ(vc, name, range) : latencyQ(vc, name, range)) as unknown as ReturnType<typeof latencyQ>;
  const lq = useQuery(chartQ);
  const ld = lq.data as (Latency & { LiveFrom?: number; LiveSource?: string; LiveError?: string }) | undefined;
  const aq = useQuery({ ...arrayViewQ(vc, name, range), enabled: arrayOn && view === "lat" });
  const [, , viewLines, unit] = views.find(([v]) => v === view) ?? views[0];
  // Where the lines turn 20 s: the 20 s store's first sample (kept 30 days), else vCenter's live hour.
  const from20 = Math.min(ld?.FineFrom || Infinity, ld?.LiveFrom || Infinity);
  const from20s = Number.isFinite(from20) ? from20 : 0;
  // 20 s over the whole range (its first 5 minutes may still be a 5-min point).
  const whole20 = from20s > 0 && from20s <= Date.now() / 1000 - rangeSecs(range) + 600;
  // The max next to the average: Aria's peak (worst 20 s of each 5 min) where it keeps one, else for IOPS and
  // throughput the highest 5-min average in each step (sent when a step holds several 5-min samples).
  const peakHas = viewLines.some(([m]) => m.includes("peak") && lq.data?.Series[m]?.length);
  const max5 = !peakHas ? max5Of[view] ?? null : null;
  const max5Has = !!max5?.some(([m]) => lq.data?.Series[m]?.length);
  const lines = useMemo(() => {
    let ls = max5Has && max5 ? [...viewLines.filter(([m]) => !m.includes("peak")), ...max5] : viewLines;
    // 20 s over the whole range: the worst-20-s lines have no points left (the 20 s lines are that detail).
    if (whole20) ls = ls.filter(([m]) => !m.includes("peak"));
    // The legend says what the line is: every 20 s (the 20 s store, the last hour read from vCenter), 5-min
    // average before the first 20 s sample.
    const say = (label: string) => {
      let l = vcFed ? label.replace("(Aria)", "(vCenter)") : label;
      if (from20s) l = l.replace("average of 5 min", whole20 ? "every 20 s" : `every 20 s from ${fmtDateTime(from20s * 1000)}, 5-min average before`);
      return l;
    };
    return vcFed || from20s ? ls.map(([m, label, ...rest]) => [m, say(label), ...rest] as ChartLine) : ls;
  }, [viewLines, max5, max5Has, from20s, whole20, vcFed]);
  const disks = aq.data?.Disks ?? [];
  const on = useMemo(() => picked ?? new Set(disks.slice(0, 1).map((d) => d.NAA)), [disks, picked]);
  const extra = useMemo(() => (arrayOn && view === "lat" ? overlay(disks, on) : undefined), [arrayOn, view, disks, on]);
  const avgHas = lines.some(([m]) => !m.includes("peak") && lq.data?.Series[m]?.length);
  // 20 s lines need no peaks (they are the detail the peaks stood for).
  const noPeaks = lq.data && !peakHas && avgHas && view !== "cpu" && !from20s;
  const toggle = (naa: string) => setPicked(() => { const n = new Set(on); if (n.has(naa)) n.delete(naa); else n.add(naa); return n; });

  const below = (
    <>
      {(vcFed || from20s > 0) && <p className="note muted vdc-note">{from20s
        ? `From vCenter (${ld?.LiveSource || check.data?.Source || "vcenter source"}): its 20 s samples, kept 30 days${ld?.LiveFrom ? ", the last hour read from vCenter now" : ""}${whole20 ? "" : `; before ${fmtDateTime(from20s * 1000)} its 5-minute averages${view === "cpu" ? "" : " and worst 20 s"}`}.`
        : ld?.LiveError ? `From vCenter (${check.data?.Source}): its 20 s samples could not be read just now (${ld.LiveError}); showing 5-minute averages.`
        : ld?.FineError ? `From vCenter (${check.data?.Source}): the 20 s store did not answer (${ld.FineError}); showing 5-minute averages.`
        : `From vCenter (${check.data?.Source}), stored as 5-minute averages and the worst 20 s of each. A range of 24 h or less draws its 20 s samples (kept 30 days).`}</p>}
      {view === "cpu" && avgHas && <CpuWorst data={ld} range={range} />}
      {view === "cpu" && avgHas && <p className="note muted vdc-note">CPU ready is the share of time the VM had work but waited for a physical CPU on its host.
        Over about 5% it slows everything the VM does, its disks too, while the storage looks fine.</p>}
      {noPeaks && <p className="note muted vdc-note">{max5Has
        ? "This Aria keeps no peak values here: the dotted line is the highest 5-min average in each step, not the worst moment inside 5 minutes."
        : `This Aria keeps no peak values${view === "lat" ? "" : " here"}; showing 5-min averages${view === "lat" ? "" : " (a longer range adds the highest 5-min average in each step)"}.`}</p>}
      {arrayOn && view === "lat" && (
        <div className="vdc-disks" role="group" aria-label="Devices on the chart">
          {aq.isPending && <span className="note muted">Reading the arrays…</span>}
          {aq.isError && <span className="note">Array view not available: {aq.error.message}</span>}
          {aq.data && disks.length === 0 && <span className="note muted">No array numbers for this VM's devices.</span>}
          {disks.map((d, i) => (
            <button key={d.NAA} type="button" className="tog vdc-disk" aria-pressed={on.has(d.NAA)} onClick={() => toggle(d.NAA)}
              title={`${d.Label} ${d.System} ${d.ID} (${d.NAA})`}>
              <span className="vdc-sw" style={{ background: diskColors[i % diskColors.length] }} aria-hidden="true" />
              {d.Disk || d.NAA}<small>{d.Label}, {everyText(d.Every)}</small>
            </button>
          ))}
          {(aq.data?.More ?? 0) > 0 && <span className="note muted">and {aq.data!.More} more devices, less slow</span>}
        </div>
      )}
    </>
  );
  return (
    <>
      <div className="vdc-tools">
        <div className="seg sm" role="group" aria-label="What to chart">
          {views.map(([v, label]) => <button key={v} type="button" aria-pressed={view === v} onClick={() => setView(v)}>{label}</button>)}
        </div>
        {view === "lat" && (
          <button type="button" className="tog" aria-pressed={arrayOn} onClick={() => setArrayOn((x) => !x)}
            title="Each device's latency as its array measures it, at the array's own pace (NetApp every minute, PowerMax and PowerFlex every 5 minutes), and the SAN fabric's where the switches measure it">
            Array, at its own pace
          </button>
        )}
      </div>
      <LatencyChart vc={vc} name={name} range={range} query={chartQ} marks={view === "lat" ? marks : undefined} normal={view === "lat" ? normal : null}
        slowAt={view === "lat" ? slowAt : null} lines={lines} unit={unit} bands={vmBands} extra={extra} below={below}
        empty={view === "cpu" ? "No CPU numbers from Aria or vCenter for this VM" : undefined} win={chartWindow(range)} />
    </>
  );
}

/** The CPU view's worst 5 minutes in the range, used and ready, each with when (the same answer as the chart). */
function CpuWorst({ data, range }: { data: Latency | undefined; range: string }) {
  const used = worst5(data, "sanset_vm_cpu_usage_pct");
  const ready = worst5(data, "sanset_vm_cpu_ready_pct");
  if (!used && !ready) return null;
  return (
    <p className="vdc-worst" aria-label={`Worst 5 minutes in the last ${range}`}>
      <b>Worst 5 min</b>
      {used && <span>CPU used <b>{pctText(used.v)}</b> <small>{whenText(used)}</small></span>}
      {ready && <span className={ready.v >= 5 ? "warn" : undefined}>CPU ready <b>{pctText(ready.v)}</b> <small>{whenText(ready)}</small>{ready.v >= 5 && " · felt by the VM"}</span>}
    </p>
  );
}
