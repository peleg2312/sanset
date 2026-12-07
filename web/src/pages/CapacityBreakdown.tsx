import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, bytes, num, qs, type CapSummary, type GroupCap, type OwnerCap } from "../api";
import { PagedTable } from "../components/PagedTable";
import { useDebounced } from "../components/SearchBox";
import { Failed, Loading } from "../components/Status";

// Capacity by owner and by storage group. Given = provisioned (device sizes),
// written = allocated (Unisphere), both summed on the server.

const shades = ["#4b3a9c", "#6a5bb5", "#8a7fc8", "#a69ed6", "#463c55", "#6d6478", "#958da0", "#bbb5c4"];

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
    id: "owner", header: "Owner",
    cell: (c) => <><Link to={`/capacity${qs({ view: "groups", owner: c.getValue() })}`}><b>{c.getValue()}</b></Link><span className="sub">{by(c.row.original.By)}</span></>,
  }),
  oc.accessor("Bytes", { id: "size", header: "Given", meta: { num: true }, cell: (c) => bytes(c.getValue()) || "0" }),
  oc.display({ id: "used", header: "Written", meta: { num: true }, cell: (c) => <Written used={c.row.original.Used} of={c.row.original.UsedOf} /> }),
  oc.accessor("Growth", { id: "growth", header: "Last 30 days", meta: { num: true }, cell: (c) => <Growth g={c.getValue()} /> }),
  oc.accessor("Groups", { id: "groups", header: "Groups", meta: { num: true }, cell: (c) => num(c.getValue()) }),
] as never[];

const gc = createColumnHelper<GroupCap>();
const groupColumns = [
  gc.accessor("Group", {
    id: "group", header: "Storage group",
    cell: (c) => {
      const g = c.row.original;
      return g.Platform === "powermax"
        ? <><Link to={`/luns${qs({ group: `${g.Array}/${g.Group}` })}`}><b>{g.Group}</b></Link><span className="sub">{arrayLabel(g.Array)}</span></>
        : <><b>{g.Group}</b><span className="sub">PowerFlex pool, {g.Array}</span></>;
    },
  }),
  gc.accessor("Owner", {
    id: "owner", header: "Owner",
    cell: (c) => <><Link to={`/capacity${qs({ view: "groups", owner: c.getValue() })}`}>{c.getValue()}</Link>{c.row.original.Owners > 1 ? <span className="sub">shared by {c.row.original.Owners}</span> : c.row.original.OwnerBy !== "name" && <span className="sub">{by(c.row.original.OwnerBy)}</span>}</>,
  }),
  gc.accessor("Bytes", { id: "size", header: "Given", meta: { num: true }, cell: (c) => bytes(c.getValue()) || "0" }),
  gc.display({ id: "used", header: "Written", meta: { num: true }, cell: (c) => <Written used={c.row.original.Used} of={c.row.original.Bytes} /> }),
  gc.accessor("Growth", { id: "growth", header: "Last 30 days", meta: { num: true }, cell: (c) => <Growth g={c.getValue()} /> }),
  gc.accessor("Devices", { id: "devices", header: "Devices", meta: { num: true }, cell: (c) => num(c.getValue()) }),
] as never[];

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

export function OwnersView() {
  const [sp, update] = useParams();
  const sort = sp.get("sort") ?? "";
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const s = useQuery({ queryKey: ["capsummary"], queryFn: ({ signal }) => api<CapSummary>("/api/capacity/summary", signal) });
  const url = useMemo(() => (offset: number, limit: number) => `/api/capacity/owners${qs({ q: dq, sort, offset, limit })}`, [dq, sort]);
  if (s.isPending) return <Loading what="capacity by owner" />;
  if (s.isError) return <Failed error={s.error} />;
  const d = s.data;
  const top = d.Top ?? [];
  const shown = top.reduce((n, o) => n + o.Bytes, 0);
  const rest = d.Bytes - shown - d.NotInUse.Bytes;
  const first = top[0];
  return (
    <>
      <div className="pagehead">
        <div>
          <h1>{first ? `${first.Owner} holds the most: ${bytes(first.Bytes)} of ${bytes(d.Bytes)}` : "No storage known yet"}</h1>
          <p className="note" style={{ margin: "6px 0 0" }}>
            {num(d.Owners)} owners, {d.Used !== null ? `${bytes(d.Used)} written of ${bytes(d.UsedOf)} given` : "written space not read yet"}
            {d.Growth !== null && d.Growth > 0 ? `, +${bytes(d.Growth)} in 30 days` : ""}.
            {d.NotInUse.Bytes > 0 && <> {bytes(d.NotInUse.Bytes)} is given but <Link to="/reclaim">not in use</Link>.</>}
          </p>
        </div>
      </div>
      {d.MetricsErr && <div className="err">Written space unavailable: {d.MetricsErr}</div>}
      {top.length > 0 && (
        <section className="pn">
          <div className="treemap" aria-label="Share of given space by owner">
            {top.map((o, i) => (
              <Link key={o.Owner} className="tm" to={`/capacity${qs({ view: "groups", owner: o.Owner })}`}
                style={{ flex: `${o.Bytes} 1 0`, minWidth: 90, background: shades[i % shades.length], color: "#fff" }}>
                <b>{o.Owner}</b>{bytes(o.Bytes)}
              </Link>
            ))}
            {rest > 0 && <div className="tm rest" style={{ flex: `${Math.max(rest, d.Bytes * 0.06)} 1 0`, minWidth: 90 }}><b>{num(d.Owners - top.length - (d.NotInUse.Bytes ? 1 : 0))} others</b>{bytes(rest)}</div>}
            {d.NotInUse.Bytes > 0 && <Link className="tm" to="/reclaim" style={{ flex: `${Math.max(d.NotInUse.Bytes, d.Bytes * 0.06)} 1 0`, minWidth: 90, background: "#f5dfb7" }}><b>Not in use</b>{bytes(d.NotInUse.Bytes)}</Link>}
          </div>
        </section>
      )}
      {(d.Growers ?? []).length > 0 && (
        <section className="pn">
          <div className="ph"><h2>Growing fastest, last 30 days</h2></div>
          <ul className="rows" style={{ padding: "0 18px 12px" }}>
            {(d.Growers ?? []).map((g) => (
              <li key={g.Array + g.Group} style={{ gridTemplateColumns: "minmax(0,380px) minmax(0,1fr) auto" }}>
                <span><Link to={`/luns${qs({ group: `${g.Array}/${g.Group}` })}`}><b>{g.Group}</b></Link> <span className="muted">{arrayLabel(g.Array)}, {g.Owners > 1 ? `shared by ${g.Owners} owners` : g.Owner}</span></span>
                <span className="dbar" style={{ width: "100%" }}><span className="dfill warn" style={{ width: `${Math.min(100, ((g.Growth ?? 0) / (d.Growers?.[0].Growth || 1)) * 100)}%` }} /></span>
                <span>+{bytes(g.Growth ?? 0)} <span className="muted">{g.Used !== null ? `${Math.round((g.Used / g.Bytes) * 100)}% written` : ""}</span></span>
              </li>
            ))}
          </ul>
        </section>
      )}
      <section className="pn filters" aria-label="Filters">
        <label className="fl" style={{ flex: "1 1 280px" }}>Owner
          <input className="inp" type="search" value={q} placeholder="Part of the name" onChange={(e) => { setQ(e.target.value); update({ q: e.target.value }); }} />
        </label>
      </section>
      <section className="pn pb">
        <PagedTable<OwnerCap>
          queryKey={["capowners", dq, sort]}
          url={url}
          columns={ownerColumns}
          sort={sort || "-size"}
          onSort={(v) => update({ sort: v })}
          sortable={{ owner: "owner", size: "-size", used: "-used", growth: "-growth", groups: "-groups" }}
          label="owners"
          height={560}
        />
      </section>
      <p className="note">
        {d.Rules ? "Owner comes from the storage group name (the owners rules in config)" : "Owner comes from the storage group name (SG_ and _RDM dropped)"}; where the name does not say, from the
        vSphere cluster or OpenShift namespace that uses it. Written space is PowerMax only; PowerFlex volumes count in given space.
      </p>
    </>
  );
}

export function GroupsView() {
  const [sp, update] = useParams();
  const sort = sp.get("sort") ?? "";
  const owner = sp.get("owner") ?? "";
  const array = sp.get("array") ?? "";
  const [q, setQ] = useState(sp.get("q") ?? "");
  const dq = useDebounced(q, 250);
  const groups = useQuery({ queryKey: ["groups"], queryFn: ({ signal }) => api<{ Array: string; Devices: number }[]>("/api/groups", signal), retry: false });
  const arrays = useMemo(() => {
    const m = new Map<string, number>();
    for (const g of groups.data ?? []) m.set(g.Array, (m.get(g.Array) ?? 0) + 1);
    return [...m].sort((a, b) => b[1] - a[1]);
  }, [groups.data]);
  const url = useMemo(() => (offset: number, limit: number) => `/api/capacity/groups${qs({ q: dq, owner, array, sort, offset, limit })}`, [dq, owner, array, sort]);
  return (
    <>
      <div className="pagehead"><h1>{owner ? `Storage groups of ${owner}` : "Storage groups by size"}</h1></div>
      <section className="pn filters" aria-label="Filters">
        <label className="fl" style={{ flex: "1 1 280px" }}>Storage group
          <input className="inp" type="search" value={q} placeholder="Part of the name" onChange={(e) => { setQ(e.target.value); update({ q: e.target.value }); }} />
        </label>
        <label className="fl">Array
          <select className="sel" value={array} onChange={(e) => update({ array: e.target.value })}>
            <option value="">All arrays</option>
            {arrays.map(([a, n]) => <option key={a} value={a}>{arrayLabel(a)} ({num(n)})</option>)}
          </select>
        </label>
        {owner && (
          <div className="fl">Owner
            <div className="togs"><button type="button" className="tog" aria-pressed onClick={() => update({ owner: "" })}>{owner}</button></div>
          </div>
        )}
      </section>
      <section className="pn pb">
        <PagedTable<GroupCap>
          queryKey={["capgroups", dq, owner, array, sort]}
          url={url}
          columns={groupColumns}
          sort={sort || "-size"}
          onSort={(v) => update({ sort: v })}
          sortable={{ group: "group", owner: "owner", size: "-size", used: "-used", growth: "-growth", devices: "-devices" }}
          label="storage groups"
          height={640}
        />
      </section>
      <p className="note">Given is the sum of the group's device sizes; written is what Unisphere reports allocated. A device in a parent and a child group shows in both.</p>
    </>
  );
}

export const capViews: [string, string][] = [["", "Pools"], ["owners", "Owners"], ["groups", "Storage groups"]];
