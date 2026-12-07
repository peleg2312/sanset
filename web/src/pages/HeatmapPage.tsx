import { useState } from "react";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { api, num, qs, type Heatmap, type HeatRow } from "../api";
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

function Seg<T extends string | number>({ label, value, options, onChange }: { label: string; value: T; options: [T, string][]; onChange: (v: T) => void }) {
  return (
    <div className="fl">
      {label}
      <div className="seg" role="group" aria-label={label}>
        {options.map(([v, text]) => (
          <button key={String(v)} type="button" aria-pressed={v === value} onClick={() => onChange(v)}>{text}</button>
        ))}
      </div>
    </div>
  );
}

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

export function HeatmapPage() {
  const [platform, setPlatform] = useState("");
  const [rng, setRng] = useState("24h");
  const [by, setBy] = useState("latency");
  const [hide, setHide] = useState(0);
  const [limit, setLimit] = useState(15);
  const [sel, setSel] = useState<[number, number] | null>(null);
  const q = useQuery({
    queryKey: ["heatmap", platform, rng, by, hide, limit],
    queryFn: ({ signal }) => api<Heatmap>(`/api/heatmap${qs({ platform, range: rng, sort: by, min_iops: hide || undefined, limit })}`, signal),
    placeholderData: keepPreviousData,
  });
  if (q.isPending) return <Loading what="latency heatmap" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const bands = by === "baseline" ? ratioBands : latencyBands;
  const picked = sel && d.Rows[sel[0]] ? { r: d.Rows[sel[0]], i: sel[1] } : null;
  const labelEvery = Math.ceil(d.Cells.length / 12);
  return (
    <>
      <h1>Latency heatmap</h1>
      <p className="muted" style={{ margin: "6px 0 14px" }}>
        Write latency per storage group and volume, worst first. Array side only: a fabric problem shows on the VM page, not here.
      </p>
      {d.Errors?.map((e) => <div key={e} className="err" style={{ marginBottom: 10 }}>Could not read {e}</div>)}
      <div className="toolbar" style={{ marginBottom: 14 }}>
        <Seg label="Platform" value={platform} options={platforms} onChange={(v) => { setPlatform(v); setSel(null); }} />
        <Seg label="Time range" value={rng} options={ranges} onChange={(v) => { setRng(v); setSel(null); }} />
        <Seg label="Colour by" value={by} options={colours} onChange={setBy} />
        <Seg label="Hide cells under" value={hide} options={hides} onChange={setHide} />
      </div>
      <section className="pn">
        <div className="ph pb">
          <h2>{colours.find(([v]) => v === by)?.[1]}, {ranges.find(([v]) => v === rng)?.[1].toLowerCase()}</h2>
          <div className="legend" aria-label="Colour scale">
            {bands.map(([, label], i) => <span key={label}><i style={{ background: steps[i] }} />{label}</span>)}
            <span><i className="none" />no data{hide ? ` or under ${num(hide)} IOPS` : ""}</span>
          </div>
        </div>
        {d.Rows.length === 0 ? (
          <div className="empty">No latency series for this choice yet.</div>
        ) : (
          <div className="scroll pb">
            <div className="heat" style={{ gridTemplateColumns: `minmax(180px, 240px) repeat(${d.Cells.length}, minmax(12px, 1fr))` }} role="grid" aria-label="Latency heatmap">
              <div role="row" style={{ display: "contents" }}>
                <span role="columnheader" />
                {d.Cells.map((t, i) => <span key={t} role="columnheader" className="hx">{i % labelEvery === 0 ? time(t, rng) : ""}</span>)}
              </div>
              {d.Rows.map((r, ri) => (
                <div key={r.Platform + r.Array + r.Name} role="row" style={{ display: "contents" }}>
                  <span role="rowheader" className="hy"><b>{r.Name}</b> <small>{platformName[r.Platform]} {r.Array}</small></span>
                  {d.Cells.map((t, i) => {
                    const v = cellValue(r, i, by);
                    const on = sel?.[0] === ri && sel?.[1] === i;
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
          <span className="note">Showing the worst {num(d.Rows.length)} of {num(d.Total)} storage groups and volumes.</span>
          {d.Rows.length < d.Total && <button type="button" className="btn" onClick={() => setLimit(limit + 50)}>Show the next 50</button>}
        </div>
      </section>
      {picked && (
        <section className="pn pb" style={{ marginTop: 16 }}>
          <h2 style={{ marginBottom: 10 }}>{picked.r.Name}, {time(d.Cells[picked.i], rng)}</h2>
          <div className="facts">
            <div><small>Write latency</small><b>{picked.r.Latency[picked.i] === null ? "no data" : `${picked.r.Latency[picked.i]!.toFixed(2)} ms`}</b></div>
            <div><small>4-week normal</small><b>{picked.r.Baseline === null ? "not enough history" : `${picked.r.Baseline.toFixed(2)} ms`}</b></div>
            <div><small>IOPS</small><b>{picked.r.IOPS[picked.i] === null ? "no data" : num(Math.round(picked.r.IOPS[picked.i]!))}</b></div>
            <div><small>Where</small><b>{platformName[picked.r.Platform]} {picked.r.Array}</b></div>
          </div>
        </section>
      )}
    </>
  );
}
