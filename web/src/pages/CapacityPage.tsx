import { useEffect, useMemo, useRef, useState } from "react";
import uPlot from "uplot";
import { useQuery } from "@tanstack/react-query";
import { api, bytes, qs, type Capacity, type Pool } from "../api";
import { Failed, Loading } from "../components/Status";

const platforms: [string, string][] = [["", "All"], ["powermax", "PowerMax SRPs"], ["ontap", "ONTAP aggregates"], ["powerflex", "PowerFlex pools"]];
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "ONTAP", powerflex: "PowerFlex" };
const windows = ["30d", "90d", "180d"];
const warns = [60, 90, 180];
const day = 86400;

function days(d: number | null): string {
  if (d === null) return "not growing";
  if (d > 3650) return "over 10 years";
  return `${Math.round(d)}`;
}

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

// Forecast chart: used per day, the fitted line projected to full, and the pool size.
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
    const plot = new uPlot(
      {
        width: el.current.clientWidth,
        height: 240,
        series: [
          {},
          { label: "Used, TB", stroke: "#4b3a9c", width: 2 },
          { label: "Trend, TB", stroke: "#cf3f1c", width: 2, dash: [6, 4] },
          { label: "Pool size, TB", stroke: "#1e1b2e", width: 1 },
        ],
        axes: [{}, { label: "TB" }],
      },
      [all, usedAll, proj, total] as uPlot.AlignedData,
      el.current,
    );
    const ro = new ResizeObserver(() => el.current && plot.setSize({ width: el.current.clientWidth, height: 240 }));
    ro.observe(el.current);
    return () => {
      ro.disconnect();
      plot.destroy();
    };
  }, [p]);
  if ((p.History?.length ?? 0) < 2) return <div className="note">Not enough history yet.</div>;
  return <div ref={el} role="img" aria-label={`Used space of ${p.Name} with its trend`} />;
}

export function CapacityPage() {
  const [platform, setPlatform] = useState("");
  const [win, setWin] = useState("90d");
  const [warn, setWarn] = useState(90);
  const [pick, setPick] = useState<string | null>(null);
  const q = useQuery({ queryKey: ["capacity", win], queryFn: ({ signal }) => api<Capacity>(`/api/capacity${qs({ window: win })}`, signal) });
  const pools = useMemo(() => (q.data?.Pools ?? []).filter((p) => !platform || p.Platform === platform), [q.data, platform]);
  if (q.isPending) return <Loading what="capacity" />;
  if (q.isError) return <Failed error={q.error} />;
  const key = (p: Pool) => `${p.Platform}/${p.Array}/${p.Name}`;
  const first = pools.find((p) => p.DaysLeft !== null);
  const sel = pools.find((p) => key(p) === pick) ?? first ?? pools[0];
  const under = pools.filter((p) => p.DaysLeft !== null && p.DaysLeft < warn).length;
  return (
    <>
      <h1>Capacity</h1>
      <p className="muted" style={{ margin: "6px 0 14px" }}>
        {first ? <><b>{first.Name} on {first.Array}</b> fills first, in about {days(first.DaysLeft)} days. </> : "No pool is growing. "}
        Straight-line forecasts from the last {win.replace("d", " days")} of daily highs.
      </p>
      {q.data.Errors?.map((e) => <div key={e} className="err" style={{ marginBottom: 10 }}>Could not read {e}</div>)}
      <div className="toolbar" style={{ marginBottom: 14 }}>
        <Seg label="Platform" value={platform} options={platforms} onChange={setPlatform} />
        <Seg label="Forecast from" value={win} options={windows.map((w) => [w, `Last ${w.replace("d", " days")}`])} onChange={setWin} />
        <Seg label="Warn below" value={warn} options={warns.map((w) => [w, `${w} days`])} onChange={setWarn} />
      </div>
      <section className="pn">
        <div className="ph pb"><h2>Pools, soonest full first</h2><span className="note">{pools.length} pools, {under} under the {warn}-day warning</span></div>
        {pools.length === 0 ? (
          <div className="empty">No capacity series yet. PowerMax SRPs come from Unisphere hourly, PowerFlex pools every cycle, ONTAP aggregates from Harvest.</div>
        ) : (
          <div className="scroll" style={{ maxHeight: 460 }}>
            <table>
              <thead><tr><th>Pool</th><th>Array</th><th className="n">Used</th><th className="n">Growth per month</th><th>Days until full</th><th className="n">Promised vs real</th></tr></thead>
              <tbody>
                {pools.map((p) => {
                  const d = p.DaysLeft;
                  const cls = d !== null && d < warn ? "crit" : d !== null && d < 2 * warn ? "warn" : "ok";
                  return (
                    <tr key={key(p)} aria-selected={sel === p}>
                      <td><button type="button" className="linkish" onClick={() => setPick(key(p))}>{p.Name}</button> <span className="muted">{platformName[p.Platform]}</span></td>
                      <td>{p.Array}</td>
                      <td className="n">{bytes(p.Used)} of {bytes(p.Total)}</td>
                      <td className="n">{p.GrowthPerDay > 0 ? "+" : ""}{bytes(Math.abs(p.GrowthPerDay * 30)) || "0"}{p.GrowthPerDay < 0 ? " less" : ""}</td>
                      <td>
                        <span className="dbar"><span className={`dfill ${cls}`} style={{ width: `${d === null ? 100 : Math.min(d / 365, 1) * 100}%` }} /></span>
                        <span className={`tag ${cls}`}>{days(d)}</span>
                      </td>
                      <td className="n">{p.Subscribed > 0 && p.Total > 0 ? `${Math.round((p.Subscribed / p.Total) * 100)}%` : <span className="muted">n/a</span>}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {sel && (
        <section className="pn" style={{ marginTop: 16 }}>
          <div className="ph pb">
            <h2>{sel.Name} on {sel.Array}: space forecast</h2>
            <span className="note">
              {sel.DaysLeft === null
                ? "Not growing over this window."
                : `Full in ${sel.DaysLow !== null ? Math.round(sel.DaysLow) : "?"} to ${sel.DaysHigh !== null ? Math.round(sel.DaysHigh) : "never"} days, most likely ${days(sel.DaysLeft)}`}
            </span>
          </div>
          <div className="pb"><PoolChart p={sel} /></div>
        </section>
      )}
    </>
  );
}
