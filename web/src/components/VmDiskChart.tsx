import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { type ArrayDisk, type Change } from "../api";
import { arrayViewQ, latencyQ } from "../queries";
import { chartWindow } from "./RangePicker";
import { LatencyChart, vmBands, vmIopsLines, vmCpuLines, vmIopsMax5Lines, vmKbpsLines, vmKbpsMax5Lines, vmLines, type ChartExtra, type ChartLine, type ChartUnit } from "./LatencyChart";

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

export function VmDiskChart({ vc, name, range, marks, normal, slowAt }: {
  vc: string; name: string; range: string; marks?: Change[]; normal?: number | null; slowAt?: number | null;
}) {
  const [view, setView] = useState<View>("lat");
  const [arrayOn, setArrayOn] = useState(false);
  // The devices drawn: the slowest one until others are picked (4 devices of read and write lines hid the VM's own).
  const [picked, setPicked] = useState<Set<string> | null>(null);
  const lq = useQuery(latencyQ(vc, name, range));
  const aq = useQuery({ ...arrayViewQ(vc, name, range), enabled: arrayOn && view === "lat" });
  const [, , viewLines, unit] = views.find(([v]) => v === view) ?? views[0];
  // The max next to the average: Aria's peak (worst 20 s of each 5 min) where it keeps one, else for IOPS and
  // throughput the highest 5-min average in each step (sent when a step holds several 5-min samples).
  const peakHas = viewLines.some(([m]) => m.includes("peak") && lq.data?.Series[m]?.length);
  const max5 = !peakHas && (view === "iops" || view === "kbps") ? (view === "iops" ? vmIopsMax5Lines : vmKbpsMax5Lines) : null;
  const max5Has = !!max5?.some(([m]) => lq.data?.Series[m]?.length);
  const lines = useMemo(() => (max5Has && max5 ? [...viewLines.filter(([m]) => !m.includes("peak")), ...max5] : viewLines), [viewLines, max5, max5Has]);
  const disks = aq.data?.Disks ?? [];
  const on = useMemo(() => picked ?? new Set(disks.slice(0, 1).map((d) => d.NAA)), [disks, picked]);
  const extra = useMemo(() => (arrayOn && view === "lat" ? overlay(disks, on) : undefined), [arrayOn, view, disks, on]);
  const avgHas = lines.some(([m]) => !m.includes("peak") && lq.data?.Series[m]?.length);
  const noPeaks = lq.data && !peakHas && avgHas && view !== "cpu";
  const toggle = (naa: string) => setPicked(() => { const n = new Set(on); if (n.has(naa)) n.delete(naa); else n.add(naa); return n; });

  const below = (
    <>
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
      <LatencyChart vc={vc} name={name} range={range} marks={view === "lat" ? marks : undefined} normal={view === "lat" ? normal : null}
        slowAt={view === "lat" ? slowAt : null} lines={lines} unit={unit} bands={vmBands} extra={extra} below={below}
        empty={view === "cpu" ? "No CPU numbers from Aria or vCenter for this VM" : undefined} win={chartWindow(range)} />
    </>
  );
}
