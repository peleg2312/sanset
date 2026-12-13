import "./storage.css";
import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, bytes, ms, num, qs, ratio, type CapSummary, type GroupCap, type Insights, type OffNormal, type OwnerCap } from "../api";
import { PagedTable } from "../components/PagedTable";
import { ArrayLink } from "../components/ArrayLink";
import { FilterInput } from "../components/FilterInput";
import { Select } from "../components/Select";
import { ErrLine, Failed, Loading } from "../components/Status";
import { setFilters } from "../components/urlState";
import { objectHref, unitHref } from "../links";

// Capacity by owner and by storage group. Given = provisioned (device sizes),
// written = allocated (Unisphere), both summed on the server.

// Dark mode sets --cap-sh0..7 (polish/dark-perf.css): deeper shades, so the white names keep 4.5:1 on a dark page.
const shades = ["#4b3a9c", "#6a5bb5", "#8a7fc8", "#a69ed6", "#463c55", "#6d6478", "#958da0", "#bbb5c4"].map((c, i) => `var(--cap-sh${i}, ${c})`);

function Written({ used, of }: { used: number | null; of: number }) {
  if (used === null || !of) return <span className="muted">–</span>;
  const p = Math.round((used / of) * 100);
  return (
    <span style={{ display: "inline-flex", alignItems: "center", justifyContent: "flex-end", gap: 0 }}>
      <span className="dbar" style={{ width: 70 }}><span className={`dfill ${p >= 90 ? "crit" : p >= 80 ? "warn" : ""}`} style={{ width: `${Math.min(100, p)}%` }} /></span>
      <span style={{ minWidth: 92, textAlign: "right" }}>{bytes(used) || "0"} <span className="muted">{p}%</span></span>
    </span>
  );
}

function Growth({ g }: { g: number | null }) {
  if (g === null) return <span className="muted">–</span>;
  if (Math.abs(g) < 2 ** 30) return <span className="muted">flat</span>;
  return <>{g > 0 ? "+" : "−"}{bytes(Math.abs(g))}</>;
}

const by = (b: string) => (b === "name" ? "from the group name" : b === "use" ? "by who uses it" : "nothing uses it");

const oc = createColumnHelper<OwnerCap>();
const ownerColumns = [
  oc.accessor("Owner", {
    id: "owner", header: "Owner", size: 220,
    cell: (c) => <><Link to={`/capacity${qs({ view: "groups", owner: c.getValue() })}`}><b>{c.getValue()}</b></Link><span className="sub">{by(c.row.original.By)}</span></>,
  }),
  oc.accessor("Bytes", { id: "size", header: "Given", size: 100, meta: { num: true }, cell: (c) => bytes(c.getValue()) || "0" }),
  oc.display({ id: "used", header: "Written", size: 200, meta: { num: true }, cell: (c) => <Written used={c.row.original.Used} of={c.row.original.UsedOf} /> }),
  oc.accessor("Growth", { id: "growth", header: "30 days", size: 110, meta: { num: true }, cell: (c) => <Growth g={c.getValue()} /> }),
  oc.accessor("Groups", { id: "groups", header: "Groups", size: 80, meta: { num: true }, cell: (c) => num(c.getValue()) }),
] as never[];

const gc = createColumnHelper<GroupCap>();
const groupColumns = [
  gc.accessor("Group", {
    id: "group", header: "Storage group", size: 220,
    cell: (c) => {
      const g = c.row.original;
      return g.Platform === "powermax"
        ? <><Link to={objectHref("sg", { array: g.Array, sg: g.Group })}><b>{g.Group}</b></Link><span className="sub"><ArrayLink name={g.Array} tab="capacity" /></span></>
        : <><b>{g.Group}</b><span className="sub">PowerFlex pool, <ArrayLink name={g.Array} tab="capacity" /></span></>;
    },
  }),
  gc.accessor("Owner", {
    id: "owner", header: "Owner", size: 190,
    cell: (c) => <>{c.row.original.Shared ? <span title={`Shared by ${num(c.row.original.Owners)} owners; the largest is ${c.getValue()}`}>{c.row.original.Shared}</span> : <Link to={`/capacity${qs({ view: "groups", owner: c.getValue() })}`}>{c.getValue()}</Link>}{c.row.original.Owners > 1 ? <span className="sub">{c.row.original.Shared ? <>largest <Link to={`/capacity${qs({ view: "groups", owner: c.getValue() })}`}>{c.getValue()}</Link></> : <>shared by {c.row.original.Owners}</>}</span> : c.row.original.OwnerBy !== "name" && <span className="sub">{by(c.row.original.OwnerBy)}</span>}</>,
  }),
  gc.accessor("Bytes", { id: "size", header: "Given", size: 100, meta: { num: true }, cell: (c) => bytes(c.getValue()) || "0" }),
  gc.display({ id: "used", header: "Written", size: 200, meta: { num: true }, cell: (c) => <Written used={c.row.original.Used} of={c.row.original.Bytes} /> }),
  gc.accessor("Growth", { id: "growth", header: "30 days", size: 110, meta: { num: true }, cell: (c) => <Growth g={c.getValue()} /> }),
  gc.accessor("Devices", { id: "devices", header: "LUNs", size: 90, meta: { num: true }, cell: (c) => num(c.getValue()) }),
] as never[];

function useParams() {
  const [sp, setSp] = useSearchParams();
  const update = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    setFilters(setSp, sp, n);
  };
  return [sp, update] as const;
}

const kindWord: Record<string, string> = { sg: "storage group", pflex: "PowerFlex volume", ontap: "NetApp volume" };

/** Where an off-normal object opens: its devices in the LUN list (NetApp: the volume on its cluster page). */
function offLink(o: OffNormal): string {
  return o.Kind === "sg" ? objectHref("sg", { array: o.System, sg: o.ID }) : o.Kind === "pflex" ? objectHref("pfvol", { system: o.System, volume: o.ID }) : unitHref("ontap", o.System, o.ID);
}

/** Off normal now, counted per owner (internal/api/anomaly_owner.go). Hidden when nothing is off normal. */
function OffByOwner() {
  const q = useQuery({ queryKey: ["insights"], queryFn: ({ signal }) => api<Insights>("/api/insights", signal), retry: false, staleTime: 60_000 });
  // Five rows at first: this is a latency list on a capacity tab, and the owners table is the main thing here.
  const [open, setOpen] = useState(false);
  const all = q.data?.ByOwner ?? [];
  if (all.length === 0) return null;
  const rows = open ? all : all.slice(0, 5);
  const more = (q.data!.ByOwnerTotal ?? all.length) - all.length;
  return (
    <section className="pn" aria-labelledby="h-offown">
      <div className="ph"><h2 id="h-offown">Off normal by owner<span className="count">{num(q.data!.ByOwnerTotal ?? rows.length)}</span></h2>
        <span className="note">Write latency now vs {q.data!.Seasonal ? "its normal for this hour of the week" : "its 4-week normal"}. NetApp volumes count under their SVM.</span></div>
      <div className="scroll">
        <table className="st-tbl">
          <thead><tr><th>Owner</th><th className="n">Off normal</th><th>Furthest off</th><th className="n">Now</th></tr></thead>
          <tbody>
            {rows.map((r) => {
              const w = r.Worst;
              const kinds = Object.entries(r.Kinds).map(([k, n]) => `${n} ${kindWord[k] ?? k}${n > 1 ? "s" : ""}`).join(", ");
              return (
                <tr key={r.Owner}>
                  <td>{r.By === "svm" ? r.Owner : <Link to={`/capacity${qs({ view: "groups", owner: r.Owner })}`}>{r.Owner}</Link>}</td>
                  <td className="n" title={kinds}>{num(r.Off)}{r.Seasonal < r.Off && <span className="note" title="Not enough history for an hour-of-week normal: judged by the 4-week median">{r.Seasonal === 0 ? ", all learning" : `, ${num(r.Off - r.Seasonal)} learning`}</span>}</td>
                  <td><Link to={offLink(w)}>{w.ID}</Link> <span className="note"><ArrayLink name={w.System} /></span></td>
                  <td className="n">{ms(w.NowMs)}{w.NoNormal ? <span className="note">, normal not known</span> : <>, <b>{ratio(w.Ratio)}</b></>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {(all.length > 5 || more > 0) && (
        <p className="note cap-more">
          {all.length > 5 && <button type="button" className="linkish" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Show fewer" : `Show all ${num(all.length)}`}</button>}
          {more > 0 && (open || all.length <= 5) && <> {num(more)} more owners with fewer objects off normal.</>}
        </p>
      )}
    </section>
  );
}

// A shared OpenShift group is owned by use: each namespace with a PVC on it is an owner. Say so ("ocp-prod-02, 181 namespaces").
function ownersText(g: { Owner: string; OwnerBy: string; Owners: number }): string {
  if (g.Owners <= 1) return g.Owner;
  if (g.OwnerBy === "use" && g.Owner.includes(" / ")) return `${g.Owner.split(" / ")[0]}, ${g.Owners} namespaces`;
  return `${g.Owners} owners`;
}

const sOf = (n: number, w: string) => `${num(n)} ${w}${n === 1 ? "" : "s"}`;

export function OwnersView() {
  const [sp, update] = useParams();
  const sort = sp.get("sort") ?? "";
  const q = sp.get("q") ?? "";
  const s = useQuery({ queryKey: ["capsummary"], queryFn: ({ signal }) => api<CapSummary>("/api/capacity/summary", signal) });
  const url = useMemo(() => (offset: number, limit: number) => `/api/capacity/owners${qs({ q, sort, offset, limit })}`, [q, sort]);
  if (s.isPending) return <Loading what="capacity by owner" />;
  if (s.isError) return <Failed error={s.error} />;
  const d = s.data;
  const top = d.Top ?? [];
  const shown = top.reduce((n, o) => n + o.Bytes, 0);
  const rest = d.Bytes - shown - d.NotInUse.Bytes;
  const first = top[0];
  return (
    <>
      {d.MetricsErr && <ErrLine onRetry={() => void s.refetch()}>Written space unavailable: {d.MetricsErr}</ErrLine>}
      <p className="st-lead" style={{ margin: 0 }}>
        {first ? <>{first.Owner} holds the most: {bytes(first.Bytes)} of {bytes(d.Bytes)} given to hosts.</> : "No storage known yet."}
        <span className="note">
          {" "}{num(d.Owners)} owners. {d.Used !== null ? <span title="Written: what hosts wrote, before data reduction. The Overview's pool used is after deduplication and compression, so it can be lower.">{bytes(d.Used)} written{d.UsedOf < d.Bytes ? ` (on the ${bytes(d.UsedOf)} that report it; PowerFlex volumes report none)` : ""}, before data reduction</span> : "written space not read yet"}
          {d.Growth !== null && d.Growth > 0 ? `, +${bytes(d.Growth)} in 30 days` : ""}.
          {d.NotInUse.Bytes > 0 && <> <Link to={`/capacity${qs({ view: "groups", owner: d.NotInUse.Owner })}`} title="The storage groups no ESXi cluster, OpenShift cluster or other host uses">{bytes(d.NotInUse.Bytes)} provisioned</Link> in {sOf(d.NotInUse.Groups, "storage group")} ({num(d.NotInUse.Devices)} devices) that no host uses. <Link to={`/reclaim${qs({ kind: "lun" })}`} title="LUNs that no VM, datastore, RDM or PV uses: a different list, counted by LUN with the space it gives back">Reclaim: unused LUNs</Link>.</>}
        </span>
      </p>
      {top.length > 0 && (
        <section className="pn">
          <div className="treemap st-treemap" aria-label="Share of given space by owner">
            {top.map((o, i) => (
              <Link key={o.Owner} className="tm" to={`/capacity${qs({ view: "groups", owner: o.Owner })}`}
                style={{ flex: `${o.Bytes} 1 0`, minWidth: 90, background: shades[i % shades.length], color: "#fff" }}>
                <b>{o.Owner}</b>{bytes(o.Bytes)}
              </Link>
            ))}
            {rest > 0 && <div className="tm rest" style={{ flex: `${Math.max(rest, d.Bytes * 0.06)} 1 0`, minWidth: 90 }}><b>{num(d.Owners - top.length - (d.NotInUse.Bytes ? 1 : 0))} others</b>{bytes(rest)}</div>}
            {d.NotInUse.Bytes > 0 && <Link className="tm warn" to={`/capacity${qs({ view: "groups", owner: d.NotInUse.Owner })}`} title="Provisioned space in storage groups no host uses" style={{ flex: `${Math.max(d.NotInUse.Bytes, d.Bytes * 0.06)} 1 0`, minWidth: 90 }}><b>Used by no host</b>{bytes(d.NotInUse.Bytes)}</Link>}
          </div>
        </section>
      )}
      {(d.Growers ?? []).length > 0 && (
        <section className="pn">
          <div className="ph"><h2>Growing fastest<span className="count">last 30 days</span></h2></div>
          <ul className="st-grow">
            {(d.Growers ?? []).map((g) => (
              <li key={g.Array + g.Group}>
                <span><Link to={objectHref("sg", { array: g.Array, sg: g.Group })}><b>{g.Group}</b></Link> <span className="muted"><ArrayLink className="cap-arr" name={g.Array} tab="capacity" />, {ownersText(g)}</span></span>
                <span className="dbar"><span className="dfill" style={{ width: `${Math.min(100, ((g.Growth ?? 0) / (d.Growers?.[0].Growth || 1)) * 100)}%`, background: "var(--grow-bar, #463c55)" }} /></span>
                <span>+{bytes(g.Growth ?? 0)} <span className="muted">{g.Used !== null ? `${Math.round((g.Used / g.Bytes) * 100)}% written` : ""}</span></span>
              </li>
            ))}
          </ul>
        </section>
      )}
      <OffByOwner />
      <section className="pn pb st-1l">
        <div className="st-bar" style={{ padding: "0 0 8px" }}>
          <FilterInput className="inp st-q" aria-label="Owner" value={q} placeholder="Find owner" onCommit={(v) => update({ q: v })} />
          <span className="note st-push" style={{ fontSize: 12.5 }} title="Owner comes from the group name, else from who uses it. Written is allocated space, from Unisphere.">Written: PowerMax only</span>
        </div>
        <PagedTable<OwnerCap>
          queryKey={["capowners", q, sort]}
          url={url}
          columns={ownerColumns}
          sort={sort || "-size"}
          onSort={(v) => update({ sort: v })}
          sortable={{ owner: "owner", size: "-size", used: "-used", growth: "-growth", groups: "-groups" }}
          label="owners"
          height={560}
          rowHeight={46}
        />
      </section>
    </>
  );
}

export function GroupsView() {
  const [sp, update] = useParams();
  const sort = sp.get("sort") ?? "";
  const owner = sp.get("owner") ?? "";
  const array = sp.get("array") ?? "";
  const q = sp.get("q") ?? "";
  const groups = useQuery({ queryKey: ["groups"], queryFn: ({ signal }) => api<{ Array: string; Devices: number }[]>("/api/groups", signal), retry: false });
  const arrays = useMemo(() => {
    const m = new Map<string, number>();
    for (const g of groups.data ?? []) m.set(g.Array, (m.get(g.Array) ?? 0) + 1);
    return [...m].sort((a, b) => b[1] - a[1]);
  }, [groups.data]);
  const url = useMemo(() => (offset: number, limit: number) => `/api/capacity/groups${qs({ q, owner, array, sort, offset, limit })}`, [q, owner, array, sort]);
  return (
    <>
      <section className="pn pb st-1l">
        <div className="st-bar" style={{ padding: "0 0 8px" }}>
          <FilterInput className="inp st-q" aria-label="Storage group" value={q} placeholder="Find storage group" onCommit={(v) => update({ q: v })} />
          <Select size="sm" label="Array" prefix="Array" value={array} onChange={(v) => update({ array: v })}
            options={[{ value: "", label: "All" }, ...arrays.map(([a, n]) => ({ value: a, label: arrayLabel(a), count: n })), ...(array && !arrays.some(([a]) => a === array) ? [{ value: array, label: arrayLabel(array) }] : [])]} />
          {owner && <button type="button" className="tog st-x" aria-pressed onClick={() => update({ owner: "" })} title="Remove this filter" aria-label={`Remove filter: owner ${owner}`}>Owner {owner}<span aria-hidden="true">×</span></button>}
          <span className="note st-push" style={{ fontSize: 12.5 }} title="Given: sum of LUN sizes. Written: allocated, from Unisphere.">Given: LUN sizes. Written: space the array allocated (PowerMax only).</span>
        </div>
        <PagedTable<GroupCap>
          queryKey={["capgroups", q, owner, array, sort]}
          url={url}
          columns={groupColumns}
          sort={sort || "-size"}
          onSort={(v) => update({ sort: v })}
          sortable={{ group: "group", owner: "owner", size: "-size", used: "-used", growth: "-growth", devices: "-devices" }}
          label="storage groups"
          height={640}
          rowHeight={46}
        />
      </section>
    </>
  );
}

export const capViews: [string, string][] = [["", "Overview"], ["graphs", "Graphs"], ["pools", "Pools"], ["owners", "Owners"], ["groups", "Storage groups"], ["headroom", "Performance headroom"]];
