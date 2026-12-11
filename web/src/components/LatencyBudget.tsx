import { useState } from "react";
import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";
import { api, enc, qs, type BudgetHistory, type LayerKey, type IncidentLayers } from "../api";
import { Failed } from "./Status";
import "./LatencyBudget.css";

// The VM's latency budget over time (docs/latency-budget.md): each step split into ESXi host, path, array and
// "unexplained" by the formula the diagnosis bar uses (internal/api/latency_budget.go). A layer with no number
// says "not measured"; the gap is never put on a layer.

export const budgetQ = (vc: string, name: string, range: string, kind: string) =>
  queryOptions({
    queryKey: ["budget", vc, name, range, kind],
    queryFn: ({ signal }) => api<BudgetHistory>(`/api/vms/${enc(vc)}/${enc(name)}/budget${qs({ range, kind })}`, signal),
    retry: false, staleTime: 60_000,
    placeholderData: (prev, pq) => (pq && pq.queryKey[1] === vc && pq.queryKey[2] === name ? keepPreviousData(prev) : undefined),
  });

// Stacked from the bottom: array, path, host, then what no layer explains.
const order: LayerKey[] = ["array", "path", "host", "unexplained"];
const ms = (v: number) => `${v < 10 ? v.toFixed(1) : v.toFixed(0)} ms`;
const clock = (ts: number, long: boolean) => {
  const d = new Date(ts * 1000);
  return long ? d.toLocaleDateString(undefined, { weekday: "short", day: "numeric" }) + " " + d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })
    : d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
};

export function LatencyBudget({ vc, name, range }: { vc: string; name: string; range: string }) {
  const [kind, setKind] = useState("");
  const q = useQuery(budgetQ(vc, name, range, kind));
  const h = q.data;
  return (
    <section className="pn vmp lbud" aria-labelledby="lbud-h">
      <div className="ph">
        <h2 id="lbud-h">Where the latency comes from</h2>
        <div className="seg sm" role="group" aria-label="Latency kind">
          {(["", "write", "read"] as const).map((k) => (
            <button key={k || "auto"} type="button" aria-pressed={kind === k} onClick={() => setKind(k)}>{k === "" ? "Slower kind" : k === "write" ? "Writes" : "Reads"}</button>
          ))}
        </div>
      </div>
      <div className="pb">
        {q.isPending ? <div className="skel" style={{ height: 150, borderRadius: 8 }} /> : q.isError ? <Failed error={q.error} /> : h && <BudgetBody h={h} />}
      </div>
    </section>
  );
}

function BudgetBody({ h }: { h: BudgetHistory }) {
  const has = h.VM.some((v) => v != null);
  if (!has) return <p className="sub">No latency for this VM in this range, so there is nothing to split.</p>;
  const layer = (k: LayerKey) => h.Layers.find((l) => l.Key === k);
  const mean = (k: LayerKey) => {
    const l = layer(k);
    if (!l?.Measured) return null;
    let s = 0, n = 0;
    h.VM.forEach((v, i) => { if (v != null) { s += l.Ms[i] ?? 0; n++; } });
    return n ? s / n : null;
  };
  return (
    <>
      <p className="lbud-say"><b>{h.Text || "No layer at fault"}</b> ({h.Kind === "read" ? "reads" : "writes"})</p>
      {h.Now && h.Now.Text && <p className="sub">Last 5 minutes: {h.Now.Text}.{h.Worst && h.WorstAt && h.Worst.TotalMs > (h.Now.TotalMs ?? 0) + 0.05 ? ` Slowest at ${clock(h.WorstAt, h.Range.endsWith("d") || h.Range === "168h")}: ${h.Worst.Text}.` : ""}</p>}
      <Stack h={h} />
      <ul className="lbud-leg" aria-label="Layers">
        {order.slice().reverse().map((k) => {
          const l = layer(k);
          if (!l) return null;
          const m = mean(k);
          return (
            <li key={k} className={h.Owner === k ? "own" : undefined} title={l.Source}>
              <i className={`lb-dot lb-${k}`} aria-hidden="true" />{l.Name}{" "}
              {l.Measured && m != null ? <b>{ms(m)}</b> : <span className="nm">not measured</span>}
              <span className="src">{l.Source}</span>
            </li>
          );
        })}
      </ul>
      {(h.Notes ?? []).length > 0 && (
        <details className="evid">
          <summary>How each layer is measured</summary>
          <ul>{(h.Notes ?? []).map((n) => <li key={n}>{n}</li>)}</ul>
          <p className="sub">Each step: the array first (its own response time, or the switches' DAL when higher), then the path, then the host, each up to what is left of the VM's latency. What is left is unexplained. Same formula as "Where the time goes" in Why is it slow.</p>
        </details>
      )}
    </>
  );
}

/** Stacked columns, one per step. SVG, no chart library: a few hundred rects. */
function Stack({ h }: { h: BudgetHistory }) {
  const W = 720, H = 150, padL = 40, padB = 18, padT = 6;
  const n = h.Times.length;
  const top = Math.max(1, ...h.VM.map((v) => v ?? 0));
  const yMax = niceMax(top);
  const colW = (W - padL) / Math.max(n, 1);
  const y = (v: number) => padT + (H - padT - padB) * (1 - v / yMax);
  const long = h.Range.endsWith("d") || h.Range === "168h" || h.Range === "24h";
  const ticks = [0, Math.floor(n / 3), Math.floor((2 * n) / 3), n - 1].filter((v, i, a) => v >= 0 && a.indexOf(v) === i);
  const label = `Latency by layer over ${h.Range}: ${h.Text || "no layer at fault"}`;
  return (
    <svg className="lbud-svg" viewBox={`0 0 ${W} ${H}`} role="img" aria-label={label} preserveAspectRatio="none">
      <defs>
        <pattern id="lb-hatch" width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
          <rect width="6" height="6" fill="#ece6df" />
          <line x1="0" y1="0" x2="0" y2="6" stroke="#c9bfb3" strokeWidth="3" />
        </pattern>
      </defs>
      {[0, yMax / 2, yMax].map((v) => (
        <g key={v}>
          <line x1={padL} x2={W} y1={y(v)} y2={y(v)} className="lb-grid" />
          <text x={padL - 4} y={y(v) + 4} textAnchor="end" className="lb-ax">{v === 0 ? "0" : ms(v)}</text>
        </g>
      ))}
      {h.Times.map((ts, i) => {
        if (h.VM[i] == null) return null;
        let base = 0;
        const x = padL + i * colW;
        const parts = order.map((k) => {
          const l = h.Layers.find((x) => x.Key === k);
          const v = l?.Ms[i] ?? 0;
          const r = v > 0 ? <rect key={k} x={x + 0.5} width={Math.max(colW - 1, 0.8)} y={y(base + v)} height={y(base) - y(base + v)} className={`lb-${k}`} /> : null;
          base += v;
          return r;
        });
        const tip = `${clock(ts, long)}: VM ${ms(h.VM[i] ?? 0)}; ` + order.map((k) => {
          const l = h.Layers.find((x) => x.Key === k);
          const v = l?.Ms[i];
          return `${l?.Name ?? k} ${v == null ? "not measured" : ms(v)}`;
        }).join(", ");
        return <g key={ts}><title>{tip}</title>{parts}</g>;
      })}
      {ticks.map((i) => (
        <text key={i} x={Math.min(padL + i * colW, W - 30)} y={H - 4} className="lb-ax">{clock(h.Times[i], long)}</text>
      ))}
    </svg>
  );
}

function niceMax(v: number): number {
  for (const s of [1, 2, 5, 10, 20, 25, 50, 100, 200, 500, 1000]) if (v <= s) return s;
  return Math.ceil(v / 1000) * 1000;
}

/** Incident page: the layer at fault from the sample VMs' splits. Its own request, so the page shows first. */
export function IncidentLayer({ id }: { id: string }) {
  const q = useQuery({ queryKey: ["incident-layers", id], queryFn: ({ signal }) => api<IncidentLayers>(`/api/incidents/${enc(id)}/layers`, signal), retry: false, staleTime: 60_000 });
  if (q.isPending) return <p className="sub">Splitting the sample VMs' latency…</p>;
  if (q.isError) return null;
  const l = q.data;
  return (
    <p className={`inc-layer${l.Owner ? "" : " sub"}`} title="From the sample VMs' latency budgets: host, path, array and unexplained (docs/latency-budget.md)">
      {l.Owner ? <b>{l.Text}</b> : l.Text}
    </p>
  );
}
