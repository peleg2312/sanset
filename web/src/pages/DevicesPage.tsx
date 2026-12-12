import { arrayPortHref } from "../data/objects";
import "./fabric.css";
import "./zones.css";
import { useMemo } from "react";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import { api, arrayLabel, enc, num, qs, type DevicesResp, type EndDevice } from "../api";
import { href } from "../base";
import { PagedTable } from "../components/PagedTable";
import { ListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { useUrlState } from "../components/urlState";
import { Purpose } from "../components/Purpose";
import { Answer, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import type { DevicesSummary } from "../api";
import { StaleNote } from "../components/Stale";
import { ExportCSV } from "../components/ExportCSV";
import { Failed } from "../components/Status";

const kinds: [string, string][] = [["host", "Hosts"], ["storage", "Array ports"], ["fi", "FI uplinks"], ["unknown", "Unknown"]];

// Cells use plain anchors: PagedTable routes them.
function what(d: EndDevice) {
  if (d.Host && d.VC) return <><a href={href(`/hosts/${enc(d.VC)}/${enc(d.Host)}`)}>{d.Host}</a><span className="sub">ESXi host, {d.VC}{d.HBA ? ` · ${d.HBA}` : ""}</span></>;
  if (d.Kind === "storage" && d.Array) return <><a href={href(`/arrays/${enc(d.Array)}`)}>{d.Platform === "ontap" ? d.Array : arrayLabel(d.Array)}</a> <a className="mono" href={href(arrayPortHref(d.Array, d.ArrayPort ?? "", d.Platform))}>{d.ArrayPort}</a><span className="sub">{d.Platform === "ontap" ? "NetApp FC LIF" : "PowerMax front-end port"}</span></>;
  if (d.Kind === "fi") return <>FI {d.FI}<span className="sub">UCS uplink {d.FIPort}</span></>;
  if (d.Kind === "host") return <>{d.Server || "Host initiator"}<span className="sub">{d.Server ? `UCS vHBA ${d.HBA ?? ""}` : "not an ESXi host SANset reads"}</span></>;
  return <><span className="muted">Unknown</span><span className="sub">not a host, array or FI SANset reads</span></>;
}

const col = createColumnHelper<EndDevice>();
const columns = [
  col.accessor("WWPN", { id: "wwpn", header: "WWPN", size: 210, meta: { title: "The SAN address of this HBA or array port. Below it, the friendly name (device-alias) if the SAN team set one" }, cell: (c) => <><span className="mono">{c.getValue()}</span><span className="sub">{c.row.original.Alias ? <>alias <span className="mono">{c.row.original.Alias}</span></> : c.row.original.FCAlias ? <>fcalias <span className="mono">{c.row.original.FCAlias}</span></> : "no device-alias or fcalias"}</span></> }),
  col.accessor("Text", { id: "what", header: "What it is", size: 250, cell: (c) => what(c.row.original) }),
  col.accessor("Port", {
    id: "port", header: "Switch port", size: 170, cell: (c) => {
      const d = c.row.original;
      return <><a className="mono" href={href(`/fabric/${enc(d.Switch)}?port=${enc(d.Port)}`)}>{d.Switch} {d.Port}</a><span className="sub"><span className={d.Fabric === "B" ? "lane-b" : "lane-a"}>Fabric {d.Site ? `${d.Site} ` : ""}{d.Fabric}</span>{d.Speed ? ` · ${d.Speed}` : ""}</span></>;
    },
  }),
  col.accessor("VSAN", { id: "vsan", header: "VSAN / FCID", meta: { title: "VSAN: a virtual SAN inside a switch. FCID: the short address the switch gave this login." }, size: 110, cell: (c) => <>{c.getValue()}<span className="sub mono">{c.row.original.FCID || "–"}</span></> }),
  col.accessor("Zones", { id: "zones", header: "Zones", size: 100, meta: { num: true, title: "Zones this device is in. A device in no zone reaches nothing" }, cell: (c) => c.getValue() ? <a href={href(`/zones${qs({ q: c.row.original.WWPN })}`)}>{num(c.getValue())}</a> : <span className="tag warn" title="Logged in but in no active zone: it reaches nothing">no zone</span> }),
] as never[];

/** Plain answer: does every logged-in device reach something, and what to do with the ones that do not.
 * FI uplinks are never zoned (the servers behind them log in and are zoned themselves), so they do not count. */
function DevicesAnswer({ s, nz, filtered, set }: { s: DevicesSummary; nz?: DevicesSummary; filtered: boolean; set: (kv: Record<string, string>) => void }) {
  const unknown = s.Kinds?.unknown ?? 0;
  const k = nz?.Kinds ?? {};
  const fiOnly = k.fi ?? 0;
  const lost = nz ? (k.host ?? 0) + (k.storage ?? 0) + (k.unknown ?? 0) : s.NotZoned;
  const tone: Tone = s.Devices === 0 ? "none" : lost ? "warn" : "ok";
  const headline = lost
    ? <>{filtered ? "In this filter, " : ""}<button type="button" className="linkish" onClick={() => set({ notzoned: "1" })}>{num(lost)} logged-in device{lost === 1 ? " is" : "s are"} in no zone</button>: {lost === 1 ? "it reaches" : "they reach"} no storage.</>
    : <>{filtered ? "In this filter, every" : "Every"} logged-in server and array port is in at least one zone.</>;
  return (
    <Answer tone={tone} headline={headline} lines={[
      { label: "What this shows", body: <>Every server <Term k="hba">HBA</Term>, array port and <Term k="fi">fabric interconnect</Term> uplink plugged in to a SAN switch, found by its <Term k="wwpn">WWPN</Term>. A device missing here is unplugged or down.{fiOnly ? ` The ${num(fiOnly)} FI uplinks in no zone are normal: the servers behind them are zoned.` : ""}</> },
      ...(lost || unknown ? [{ label: "What to do", body: <>{lost ? "A new server or array port needs a zone before it can use storage: ask the SAN network team. An old one can be unplugged. " : ""}{unknown ? <><button type="button" className="linkish" onClick={() => set({ kind: "unknown" })}>{num(unknown)} unknown</button> are not a host, array or FI that SANset reads; check them by alias.</> : null}</> }] : []),
    ]} />
  );
}

export function DevicesPage() {
  const [f, set] = useUrlState({ q: "", array: "", vc: "", fabric: "", sw: "", kind: "", notzoned: "", sort: "" });
  const params = useMemo(() => ({ q: f.q, fabric: f.fabric, switch: f.sw, kind: f.kind, notzoned: f.notzoned, sort: f.sort }), [f.q, f.fabric, f.sw, f.kind, f.notzoned, f.sort]);
  const sum = useQuery({ queryKey: ["devices-sum", params], queryFn: ({ signal }) => api<DevicesResp>(`/api/fabric/devices${qs({ ...params, limit: 0 })}`, signal), placeholderData: keepPreviousData });
  const nz = useQuery({ queryKey: ["devices-nz", params], queryFn: ({ signal }) => api<DevicesResp>(`/api/fabric/devices${qs({ ...params, notzoned: "1", limit: 0 })}`, signal), placeholderData: keepPreviousData });
  const url = useMemo(() => (offset: number, limit: number) => `/api/fabric/devices${qs({ ...params, offset, limit })}`, [params]);
  const s = sum.data?.Summary;
  const active = !!(f.q || f.fabric || f.sw || f.kind || f.notzoned);
  const clear = () => set({ q: "", fabric: "", sw: "", kind: "", notzoned: "" });
  const fabrics = Object.entries(s?.Fabrics ?? {}).sort(([a], [b]) => a.localeCompare(b));
  if (sum.isError && !sum.data) return <Failed error={sum.error} onRetry={() => sum.refetch()} />;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>End devices<small>{s ? `${num(s.Devices)} logins on ${num(s.Switches.length)} switch${s.Switches.length === 1 ? "" : "es"}` : "…"}</small></h1><Purpose /></div>
        <div className="fz-acts"><ExportCSV path={url} total={sum.data?.Total} what="logins" /><Link className="btn sm" to="/zones">Zones</Link></div>
      </div>
      <StaleNote types={["mds"]} />
      {s && s.Devices > 0 && <DevicesAnswer s={s} nz={nz.data?.Summary} filtered={active} set={set} />}
      {s && s.Devices === 0 ? (
        <section className="pn cg-empty"><p>No logins. SANset reads <span className="mono">show flogi database</span> hourly from each MDS switch; check the switches on the Sources page.</p></section>
      ) : (
        <>
          <section className="pn">
            <ListFilters f={f} set={set} clear={["fabric", "sw", "kind", "notzoned"]} placeholder="WWPN, alias, host or port">
              {fabrics.length > 0 && <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={fabrics.map(([k, n]) => ({ value: k, label: `Fabric ${k.replace("/", " ")}`, count: n }))} />}
              {s && s.Switches.length > 1 && <Select size="sm" label="Switch" prefix="Switch" value={f.sw} onChange={(v) => set({ sw: v })} options={[{ value: "", label: "All" }, ...s.Switches.map((x) => ({ value: x, label: x }))]} />}
            </ListFilters>
            <div className="ss-bar zn-flagbar">
              <span className="note">Show:</span>
              <Chips label="Kind" value={f.kind} onChange={(v) => set({ kind: v })} options={kinds.map(([k, l]) => ({ value: k, label: l, count: s?.Kinds[k] ?? 0 }))} />
              <Chips label="Zoning" value={f.notzoned} onChange={(v) => set({ notzoned: v })} options={[{ value: "1", label: "In no zone", count: s?.NotZoned ?? 0 }]} />
            </div>
          </section>
          <section className="pn pb st-1l">
            <PagedTable<EndDevice>
              queryKey={["devices", params]}
              url={url}
              columns={columns}
              sort={f.sort || "port"}
              onSort={(v) => set({ sort: v === "port" ? "" : v })}
              sortable={{ wwpn: "wwpn", what: "what", port: "port", vsan: "vsan", zones: "zones" }}
              label="logins"
              note="By switch and port. Each FLOGI or FDISC login is one row."
              onClear={active ? clear : undefined}
              rowHeight={50}
              fit
              uniform
            />
          </section>
        </>
      )}
    </div>
  );
}
