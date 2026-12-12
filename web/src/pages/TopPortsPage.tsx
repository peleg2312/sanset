import { isPortChannel } from "../islkind";
import "./fabric.css";
import { ErrText } from "../components/ErrText";
import { Link } from "react-router-dom";
import { topPortsUnread } from "../coldstart";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, arrayLabel, enc, num, qs, refLink, type TopPort, type TopPortsResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { Select } from "../components/Select";
import { SortTh } from "../components/SortTh";
import { ArrayLink, ArrayPortLink } from "../components/ArrayLink";
import { rate } from "../components/PortTraffic";
import { waitPct } from "./CongestionPage";
import { Answer, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import { glossary } from "../glossary";
import { fiHrefIn } from "../links";

// Top ports (NDFC SAN "Performance"): busiest and most troubled ports, from the MDS counters (docs/fabric-pages.md).
const byOpts = [
  { value: "load", label: "Busiest" },
  { value: "errors", label: "CRC errors" },
  { value: "txwait", label: "TxWait" },
];
const kindLabel: Record<string, string> = { host: "Hosts", storage: "Storage ports", isl: "ISLs" };
const windowText: Record<string, string> = { "1h": "last hour", "24h": "last 24 hours" };
// The column each ranking sorts by.
const byCol: Record<string, string> = { load: "busy", errors: "crc", txwait: "txwait" };
const colBy: Record<string, string> = { busy: "load", crc: "errors", txwait: "txwait" };
const emptyText: Record<string, string> = { load: "No port carried traffic", errors: "No port counted CRC errors", txwait: "No port waited for credits" };

const pct = (v: number) => (v > 0 ? `${(Math.min(v, 1) * 100).toFixed(v < 0.1 ? 1 : 0)}%` : "–"); // a share of line rate: at most 100%

function Connected({ p }: { p: TopPort }) {
  const more = p.Hosts > 1 ? <span className="note"> · {num(p.Hosts)} hosts</span> : null;
  // A port-channel member has no login of its own (audit F132): name its channel and what the channel connects to.
  if (p.Member && !p.Host && !p.Array) {
    const to = p.Link === "fi" && fiHrefIn(p.Attached) ? <Link to={fiHrefIn(p.Attached)}>{p.Attached}</Link> : p.Link === "isl" ? "ISL" : p.Attached;
    return <span><span className="note">member of </span><Link className="mono" to={`/fabric/${enc(p.Switch)}?port=${enc(p.Member)}`}>{p.Member}</Link>{to ? <> → {to}</> : null}{more}</span>;
  }
  if (p.Link === "fi") return <span title={p.WWPN}>{fiHrefIn(p.Attached) ? <Link to={fiHrefIn(p.Attached)}>{p.Attached}</Link> : p.Attached}{more}</span>;
  if (p.Host) return <><Link to={refLink("host", p.Host)} title={p.WWPN}>{p.Attached || p.Host}</Link>{more}</>;
  if (p.Array) return <><ArrayLink name={p.Array} title={`${arrayLabel(p.Array)} ${p.ArrayPort ?? ""}`} />{p.ArrayPort && <> <ArrayPortLink array={p.Array} port={p.ArrayPort} /></>}</>;
  if (p.Link === "isl") return <span className="muted">{isPortChannel(p.Port) ? "ISL port-channel" : "ISL"}</span>;
  if (p.Link === "core") return <span className="muted">core switch (NPV uplink)</span>;
  if (!p.Attached) return <span className="muted">nothing logged in</span>;
  return <span className="mono" title={p.Attached}>{p.Attached.replace(/\b(?:[0-9a-f]{2}:){7}[0-9a-f]{2}\b/i, (w) => `…${w.slice(-8)}`)}</span>;
}

/** Plain answer: does any port in this ranking hurt servers, and what to do about it. */
function TopAnswer({ d, by, unread }: { d: TopPortsResp; by: string; unread?: boolean }) {
  // Not one port of the SAN carried traffic in the window: the switch counters were not collected
  // (first minutes after a start, MDS sources failing, VictoriaMetrics empty), never a green "OK".
  if (unread) return (
    <Answer tone="none" headline={<>No port traffic collected for this window.</>} lines={[
      { label: "Why", body: <>No MDS port counters are stored: the switches were not read yet (first minutes after a start) or the MDS sources fail. <Link to="/sources?open=mds">Sources</Link> says which.</> },
    ]} />
  );
  const busy = d.Ports.filter((p) => p.Util >= d.UtilBad).length;
  const wait = d.Ports.filter((p) => p.TxWaitPct >= 10).length;
  const crc = d.Ports.filter((p) => p.CRC > 0).length;
  const warn = d.Ports.filter((p) => (p.Util >= d.UtilWarn && p.Util < d.UtilBad) || (p.TxWaitPct >= 1 && p.TxWaitPct < 10)).length;
  const tone: Tone = !d.Ports.length ? "ok" : busy || wait || crc ? "crit" : warn ? "warn" : "ok";
  const parts = [busy && `${num(busy)} nearly full`, wait && `${num(wait)} waiting a lot`, crc && `${num(crc)} with errors`].filter(Boolean).join(", ");
  const all = d.Ports.length < d.Total && [busy, wait, crc].some((n) => n === d.Ports.length);
  const headline = tone === "crit" ? <>{all ? "At least " : ""}{parts}{busy ? ` (over ${Math.round(d.UtilBad * 100)}% of their speed)` : ""}{all ? `: the whole top ${num(d.Ports.length)}` : " in this list"}.</>
    : tone === "warn" ? <>No port is in trouble, {num(warn)} {warn === 1 ? "is" : "are"} getting busy.</>
    : <>No port in this list is full, waiting or losing data.</>;
  const next = [
    crc ? <>A port with <Term k="crc">CRC errors</Term> needs a cable or <Term k="sfp">optic</Term> check by the SAN network team.</> : null,
    wait ? <>A port with high <Term k="txwait">TxWait</Term> has a slow device behind it; <Link to="/congestion">Congestion</Link> shows which one and who it hurts.</> : null,
    busy ? <>A nearly full port slows every server on it: spread the load or add a cable.</> : null,
  ].filter(Boolean);
  return (
    <Answer tone={tone} headline={headline} lines={[
      { label: "What this shows", body: <>The SAN switch ports that carry the most traffic{by === "errors" ? ", or count the most errors" : by === "txwait" ? ", or wait the most" : ""}. A port connects a server <Term k="hba">HBA</Term>, an array port or another switch (<Term k="isl">ISL</Term>).</> },
      ...(next.length ? [{ label: "What to do", body: <>{next.map((n, i) => <span key={i}>{i ? " " : ""}{n}</span>)}</> }] : []),
    ]} />
  );
}

export function TopPortsPage() {
  const [f, set] = useListFilters("", { by: "load", kind: "", fabric: "", window: "24h" });
  const by = f.by || "load";
  const q = useQuery({
    queryKey: ["top-ports", by, f.kind, f.fabric, f.window, f.q],
    queryFn: ({ signal }) => api<TopPortsResp>(`/api/fabric/top${qs({ by, kind: f.kind || "all", fabric: f.fabric, window: f.window, q: f.q, limit: 50 })}`, signal),
    placeholderData: keepPreviousData,
    refetchInterval: 60_000,
  });
  if (q.isPending) return <Loading what="top ports" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const kinds = d.Kinds ?? {};
  const th = (id: string, label: string, title?: string) => (
    <SortTh id={id} sort={`-${byCol[by]}`} onSort={() => set({ by: colBy[id] })} first="-" title={title} className="r">{label}</SortTh>
  );
  // Nothing read from any switch in the window (PortsRead, all filters off): "not collected", for every ranking.
  const unread = d.PortsRead != null ? d.PortsRead === 0 : topPortsUnread(by, f.q, f.fabric, kinds, d.Total);
  // One port universe across the fabric pages (UX audit F136): "N of <switch ports>", port-channels apart, the window named.
  const phys = d.Total - (d.Channels ?? 0);
  const ports = d.Total ? `${num(phys)}${d.SwitchPorts ? ` of ${num(d.SwitchPorts)}` : ""} port${(d.SwitchPorts ?? phys) === 1 ? "" : "s"}${d.Channels ? ` + ${num(d.Channels)} port-channel${d.Channels === 1 ? "" : "s"}` : ""}` : unread ? "not read yet" : "no ports";
  const sub = `${ports}${f.kind ? ` · ${kindLabel[f.kind].toLowerCase()}` : ""}, ${windowText[d.Window] ?? d.Window}`;
  return (
    <div className="fz tp">
      <div className="fz-head">
        <div><h1>Top ports<small>{sub}</small></h1><Purpose /></div>
      </div>
      <StaleNote types={["mds"]} />
      <TopAnswer d={d} by={by} unread={unread} />
      <ListFilters f={f} set={set} clear={["kind", "fabric"]} className="solo" placeholder="Switch, port, host or WWPN"
        count={d.Total > d.Ports.length ? `top ${num(d.Ports.length)} of ${num(d.Total)}` : undefined}>
        <Chips label="Rank by" value={by} onChange={(v) => set({ by: v || "load" })} options={byOpts} />
        <Chips label="Port kind" value={f.kind} onChange={(v) => set({ kind: v })} options={["host", "storage", "isl"].filter((k) => k !== "isl" || (kinds.isl ?? 0) > 0 || f.kind === "isl").map((k) => ({ value: k, label: kindLabel[k], count: kinds[k] ?? 0 }))} />
        <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={[{ value: "A", label: "Fabric A" }, { value: "B", label: "Fabric B" }]} />
        <Select size="sm" label="Window" prefix="Window" value={f.window} onChange={(v) => set({ window: v })} options={[{ value: "1h", label: "Last hour" }, { value: "24h", label: "Last 24 h" }]} />
      </ListFilters>
      {d.Errors?.length ? <p className="note warn">Some counters are missing: <ErrText list={d.Errors} /></p> : null}
      {by === "txwait" && !d.TxWait && <p className="note">No switch reports TxWait (needs NX-OS 8.5+ and the detailed counters).</p>}
      {!d.Ports.length ? (
        <section className="pn cg-empty"><p>{unread ? "Port counters not read from any switch yet." : <>{emptyText[by]}{f.kind || f.fabric || f.q ? " that matches these filters" : ""} in the {windowText[d.Window] ?? d.Window}.{by !== "load" && <> Good news. <Link to={`/top-ports${qs({ window: f.window === "24h" ? "" : f.window })}`}>See the busiest ports</Link>.</>}</>}</p></section>
      ) : (
        <section className={`pn fadein${q.isPlaceholderData ? " stale" : ""}`} aria-label="Top ports" aria-busy={q.isPlaceholderData}>
          <div className="scroll">
            <table className="fixed tp-tbl">
              <thead>
                <tr>
                  <th className="r tp-n">#</th><th>Port</th><th>Connected to</th><th className="r">Speed</th>
                  <th className="r" title="Received by the switch port, average and peak 5 minutes">Rx</th>
                  <th className="r" title="Sent by the switch port, average and peak 5 minutes">Tx</th>
                  {th("busy", "Busy", `${glossary.busy.text} The busier direction; average and peak.`)}
                  {th("txwait", "TxWait", glossary.txwait.text)}
                  {th("crc", "CRC", `${glossary.crc.text} Counted in the window.`)}
                </tr>
              </thead>
              <tbody>
                {d.Ports.map((p, i) => (
                  <tr key={`${p.Switch}/${p.Port}`}>
                    <td className="r tp-n note">{i + 1}</td>
                    <td className="mono"><Link to={`/fabric/${enc(p.Switch)}?port=${enc(p.Port)}`}>{p.Switch} {p.Port}</Link> <span className={p.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${p.Fabric}`}>{p.Fabric}</span></td>
                    <td className="tp-to"><Connected p={p} /></td>
                    <td className="r" title={p.Speed || undefined}>{p.Speed ? p.Speed.replace(/\s*Gbps$/i, "G") : "–"}</td>
                    <td className="r">{rate(p.RxAvg)}<div className="note">peak {rate(p.RxPeak)}</div></td>
                    <td className="r">{rate(p.TxAvg)}<div className="note">peak {rate(p.TxPeak)}</div></td>
                    <td className={`r${p.Util >= d.UtilBad ? " crit" : p.Util >= d.UtilWarn ? " warn" : ""}`}>{pct(p.Util)}<div className="note">peak {pct(p.UtilPeak)}</div></td>
                    <td className={`r${p.TxWaitPct >= 10 ? " crit" : p.TxWaitPct >= 1 ? " warn" : ""}`}>{waitPct(p.TxWaitPct)}</td>
                    <td className={`r${p.CRC > 0 ? " crit" : ""}`}>{p.CRC > 0 ? num(Math.round(p.CRC)) : "–"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      <p className="note">Busy is the busier direction against line rate; ports with no known speed show none. Hosts includes UCS FI uplinks, which carry many hosts. Port traffic over time is on each port's card.</p>
    </div>
  );
}
