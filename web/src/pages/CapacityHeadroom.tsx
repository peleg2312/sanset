import { Link } from "react-router-dom";
import "./storage.css";
import { useMemo } from "react";
import { useSearchParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, num, qs, type Headroom, type HeadroomRow } from "../api";
import { PagedTable } from "../components/PagedTable";
import { windowLabel } from "../format";
import { ListFilters } from "../components/ListFilters";
import { Select } from "../components/Select";
import { Chips } from "../components/Chips";
import { ArrayLink } from "../components/ArrayLink";
import { ErrText } from "../components/ErrText";
import { hasPlatform, usePresent } from "../components/present";
import { ErrLine, Failed, Loading } from "../components/Status";
import { resourceHref } from "../links";

// Performance headroom next to space (GET /api/capacity/headroom, docs/headroom.md): FE directors and ports,
// ONTAP nodes and aggregates, PowerFlex pools. Busy at the busy hour against the limit, days until the trend
// crosses it, room for N more average hosts. Filtered, sorted and paged on the server.

const kinds: [string, string, string][] = [
  ["director", "FE directors", "PowerMax front-end director"], ["port", "FE ports", "PowerMax front-end port"],
  ["node", "ONTAP nodes", "NetApp node CPU"], ["aggr", "Aggregates", "NetApp aggregate"], ["pool", "PowerFlex pools", "PowerFlex pool, worst SDS disk"],
];
const kindWord = Object.fromEntries(kinds.map(([k, , w]) => [k, w]));
// The line under the name: the array label already says the platform, so only the kind (the full serial fits).
const subWord: Record<string, string> = { director: "Front-end director", port: "Front-end port", node: "Node CPU", aggr: "Aggregate", pool: "Pool, worst SDS disk" };
const platformName: Record<string, string> = { powermax: "PowerMax", ontap: "NetApp", powerflex: "PowerFlex" };
const states: [string, string][] = [["", "Any"], ["risk", "Over or near"], ["bad", "Over the limit now"], ["warn", "Limit within 90 days"]];
const windows = ["30d", "90d"];

const where = (platform: string, array: string) => (platform === "powermax" ? arrayLabel(array) : `${platformName[platform] ?? ""} ${array}`.trim());
const fmtV = (v: number, unit: string) => (unit === "%" ? `${Math.round(v)}%` : `${v.toFixed(1)} ms`);

function Days({ r }: { r: HeadroomRow }) {
  if (r.Busy >= r.Limit) return <b className="crit">over now</b>;
  if (r.New) return <span className="muted" title="Under 7 days of history: no trend yet">no trend yet</span>;
  if (r.DaysLeft === null) return <span className="muted" title="Not rising over this window">not rising</span>;
  return <b className={r.DaysLeft < 30 ? "crit" : r.DaysLeft < 90 ? "warn" : undefined}>{r.DaysLeft > 3650 ? "10 y+" : `${num(Math.round(r.DaysLeft))} d`}</b>;
}

function BusyBar({ r }: { r: HeadroomRow }) {
  const share = r.Limit > 0 ? r.Busy / r.Limit : 0;
  return (
    <span style={{ display: "inline-flex", alignItems: "center", justifyContent: "flex-end", gap: 6 }} title={`${fmtV(r.Busy, r.Unit)} (${windowLabel("p95-7d")}); limit ${fmtV(r.Limit, r.Unit)}`}>
      <span className="dbar" style={{ width: 36 }}><span className={`dfill ${share >= 1 ? "crit" : share >= 0.85 ? "warn" : ""}`} style={{ width: `${Math.min(100, share * 100)}%` }} /></span>
      <span style={{ whiteSpace: "nowrap" }}>{r.Unit === "ms" ? r.Busy.toFixed(1) : fmtV(r.Busy, r.Unit)} <span className="muted">of {fmtV(r.Limit, r.Unit)}</span></span>
    </span>
  );
}

/** The daily p95 as a tiny line, the limit as a dashed rule. */
function Spark({ r }: { r: HeadroomRow }) {
  const d = r.Daily ?? [];
  if (d.length < 2) return <span className="muted">–</span>;
  const top = Math.max(r.Limit, ...d) * 1.05, w = 72, h = 22;
  const x = (i: number) => (i / (d.length - 1)) * w, y = (v: number) => h - (v / top) * h;
  return (
    <svg className="hr-spark" width={w} height={h} role="img" aria-label={`Daily busy, ${d.length} days`} style={{ verticalAlign: "middle" }}>
      <line x1={0} x2={w} y1={y(r.Limit)} y2={y(r.Limit)} stroke="#cf3f1c" strokeDasharray="3 3" strokeWidth={1} />
      <polyline fill="none" stroke="#4b3a9c" strokeWidth={1.5} points={d.map((v, i) => `${x(i).toFixed(1)},${y(v).toFixed(1)}`).join(" ")} />
    </svg>
  );
}

function columns() {
  const c = createColumnHelper<HeadroomRow>();
  return [
    c.accessor("Name", {
      id: "name", header: "Name", size: 280,
      cell: (x) => {
        const r = x.row.original;
        // The name opens its own page (director, port, node, aggregate, pool); the array is the line under it.
        return <>{resourceHref(r.Platform, r.Kind, r.Array, r.Name) ? <Link to={resourceHref(r.Platform, r.Kind, r.Array, r.Name)}><b>{r.Name}</b></Link> : <ArrayLink name={r.Array} tab={r.Kind === "director" || r.Kind === "port" ? "frontend" : "capacity"} platform={r.Platform}><b>{r.Name}</b></ArrayLink>}<span className="sub" title={kindWord[r.Kind]}>{subWord[r.Kind] ?? kindWord[r.Kind]} on <ArrayLink name={r.Array} platform={r.Platform}>{where(r.Platform, r.Array)}</ArrayLink></span></>;
      },
    }),
    c.display({ id: "busy", header: "Busy (p95, 7 days)", size: 186, meta: { num: true }, cell: (x) => <BusyBar r={x.row.original} /> }),
    c.accessor("Left", { id: "left", header: "Left", size: 64, meta: { num: true }, cell: (x) => { const r = x.row.original; return r.Left <= 0 ? <span className="crit">none</span> : fmtV(r.Left, r.Unit); } }),
    c.display({ id: "trend", header: "Daily", size: 90, cell: (x) => <Spark r={x.row.original} /> }),
    c.accessor("GrowthPerMonth", { id: "growth", header: "Trend / month", size: 90, meta: { num: true }, cell: (x) => { const g = x.getValue(); const r = x.row.original; return g === null ? <span className="muted">flat</span> : `+${r.Unit === "%" ? `${g.toFixed(1)} pts` : `${g.toFixed(2)} ms`}`; } }),
    c.accessor("DaysLeft", { id: "days", header: "Limit in", size: 104, meta: { num: true }, cell: (x) => <Days r={x.row.original} /> }),
    c.display({
      id: "hosts", header: "More hosts", size: 84, meta: { num: true },
      cell: (x) => {
        const r = x.row.original;
        if (r.MoreHosts === undefined || r.MoreHosts === null) return <span className="muted" title={r.Unit === "ms" ? "Latency does not grow in step with hosts" : r.Kind === "aggr" ? "Depends on which aggregate new LUNs go to" : "Hosts on this array not known"}>–</span>;
        return <span title={`Room for about ${r.MoreHosts} more hosts like the ${r.Hosts} on it now, spread evenly`} className={r.MoreHosts === 0 ? "crit" : undefined}>{num(r.MoreHosts)}</span>;
      },
    }),
  ] as never[];
}

function useParams() {
  const [sp, setSp] = useSearchParams();
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setSp(n, { replace: true });
  };
  return [sp, update] as const;
}

export function HeadroomView() {
  const present = usePresent();
  const [sp, update] = useParams();
  const g = (k: string) => sp.get(k) ?? "";
  const q = g("q"), kind = g("kind"), platform = g("platform"), state = g("state"), array = g("array"), sort = g("sort");
  const win = windows.includes(g("window")) ? g("window") : "90d";
  const filter = { q, platform, state, array, window: win === "90d" ? "" : win };
  // Counts per kind and the array summary: the same filter without the kind (limit 1: the server counts all).
  const head = useQuery({
    queryKey: ["headroomk", filter],
    queryFn: ({ signal }) => api<Headroom>(`/api/capacity/headroom${qs({ ...filter, limit: 1 })}`, signal),
    staleTime: 60_000, placeholderData: keepPreviousData,
  });
  const url = useMemo(() => (offset: number, limit: number) => `/api/capacity/headroom${qs({ ...filter, kind, sort, offset, limit })}`,
    [q, kind, platform, state, array, sort, win]);
  if (head.isPending) return <Loading what="performance headroom" />;
  if (head.isError) return <Failed error={head.error} />;
  const h = head.data;
  const k = h.Kinds ?? {};
  const arrs = (h.Arrays ?? []).slice(0, 6);
  return (
    <>
      {h.Errors?.length ? <ErrLine onRetry={() => void head.refetch()}>Could not read <ErrText list={h.Errors} sep=", " />.</ErrLine> : null}
      {h.NotRead?.map((e) => <div key={e} className="note" role="status">{e}</div>)}
      {arrs.length > 0 && (
        <section className="pn" aria-labelledby="h-hr-arr">
          <div className="ph"><h2 id="h-hr-arr">What runs out first<span className="count">per array</span></h2>
            <span className="note">Limits: FE director {h.Limits.director}%, FE port {h.Limits.port}%, ONTAP {h.Limits.node}% of the optimal point, PowerFlex {h.Limits.pool} ms (Settings &gt; Thresholds)</span></div>
          <div className="scroll">
            <table className="st-tbl">
              <thead><tr><th>Array</th><th className="n">Hosts</th><th>Reaches its limit first</th><th>Room for more hosts</th><th className="n">Over now</th></tr></thead>
              <tbody>
                {arrs.map((a) => (
                  <tr key={a.Platform + a.Array}>
                    <td><ArrayLink name={a.Array} tab="frontend" platform={a.Platform}>{where(a.Platform, a.Array)}</ArrayLink></td>
                    <td className="n">{a.Hosts ? num(a.Hosts) : <span className="muted">–</span>}</td>
                    <td>{a.DaysLeft != null ? <>{a.Soonest} <b className={a.DaysLeft < 30 ? "crit" : a.DaysLeft < 90 ? "warn" : undefined}>{a.DaysLeft === 0 ? "now" : `in ${num(Math.round(a.DaysLeft))} d`}</b></> : <span className="muted">nothing rising</span>}</td>
                    <td>{a.MoreHosts != null ? <><b className={a.MoreHosts === 0 ? "crit" : undefined}>{num(a.MoreHosts)}</b> <span className="muted">average hosts ({a.Limiting} limits)</span></> : <span className="muted">–</span>}</td>
                    <td className={`n${a.Over ? " crit" : ""}`}>{a.Over || <span className="muted">0</span>}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      <section className="pn pb st-1l" aria-label="Performance headroom">
        <ListFilters f={{ q, array, vc: "" }} set={(kv) => update(kv as Record<string, string>)} placeholder="Find director, port, pool" arrays clear={[]}>
          <Select size="sm" label="Platform" prefix="Platform" value={platform} onChange={(v) => update({ platform: v })}
            options={[{ value: "", label: "All" }, ...Object.entries(platformName).filter(([v]) => hasPlatform(present, v)).map(([v, l]) => ({ value: v, label: l }))]} />
          <Select size="sm" label="State" prefix="State" value={state} onChange={(v) => update({ state: v })} options={states.map(([v, l]) => ({ value: v, label: l }))} />
          <Select size="sm" label="Trend from" prefix="Trend" value={win} onChange={(v) => update({ window: v === "90d" ? "" : v })}
            options={windows.map((w) => ({ value: w, label: w.replace("d", " days") }))} />
        </ListFilters>
        <div className="st-bar" style={{ padding: "8px 0" }}>
          <Chips label="Kind" value={kind} onChange={(v) => update({ kind: v })}
            options={kinds.filter(([v]) => (k[v] ?? 0) > 0 || kind === v).map(([v, l]) => ({ value: v, label: l, count: k[v] ?? 0 }))} />
          {array && <ArrayLink className="linkish st-push" name={array} tab="frontend">Open {arrayLabel(array)}</ArrayLink>}
        </div>
        <PagedTable<HeadroomRow>
          queryKey={["headroom", filter, kind, sort]}
          url={url}
          columns={columns()}
          sort={sort || "days"}
          onSort={(v) => update({ sort: v === "days" ? "" : v })}
          sortable={{ name: "name", busy: "-busy", left: "left", growth: "-growth", days: "days", hosts: "hosts" }}
          label="rows"
          onClear={q || state || platform || array || kind ? () => update({ q: "", state: "", platform: "", array: "", kind: "" }) : undefined}
          height={600}
          rowHeight={46}
          fit
          uniform
        />
        <p className="note" style={{ margin: "6px 0 0", fontSize: 12.5 }}>
          Busy: the busiest daily 95th percentile of the last 7 days. Trend: a robust line over {win.replace("d", " days")}, counted only when it really rises.
          More hosts: what is left divided by an average host's share, spread over every director (port, node) of the array.
        </p>
      </section>
    </>
  );
}
