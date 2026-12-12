import "./fabric.css";
import { ArrayFPIN } from "../components/ArrayFPIN";
import { PmaxAlertTable } from "../components/Dell";
import "./events.css";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, fmtDateTime, num, refLink, shortNAA } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { critKinds, eventsQuery, srcLabel, type EventsResp, type LogDeviceRow, type LogPattern, type PatternsResp } from "../events";
import { setFilters } from "../components/urlState";

const SINCE = ["1h", "6h", "24h", "7d"];
const DEV_COLS: { k: string[]; t: string; title: string }[] = [
  { k: ["queue-full"], t: "QUEUE FULL", title: "D:0x28 TASK SET FULL or D:0x8 BUSY: the array refused the command" },
  { k: ["scsi-sense"], t: "SCSI errors", title: "Other failed commands: aborts (H:0x5), check conditions with sense data" },
  { k: ["path-dead", "path-lost"], t: "Path dead", title: "Path went dead, or path redundancy degraded or lost" },
  { k: ["apd", "pdl", "lost-access"], t: "APD / PDL", title: "All paths down, permanent device loss, lost access to a volume" },
];
const PORT_COLS: { k: string[]; t: string; title: string }[] = [
  { k: ["pmon"], t: "Port monitor", title: "Port-monitor threshold reached or portguard action (%PMON)" },
  { k: ["link-failure", "fi-port"], t: "Link failure", title: "Link failure, loss of signal or sync" },
  { k: ["credit-loss"], t: "Credit loss", title: "B2B credit loss or credit loss recovery" },
  { k: ["fpin"], t: "FPIN", title: "Fabric Performance Impact Notification sent or received" },
  { k: ["zone-change"], t: "Zone", title: "Zoneset activated or zone database changed" },
  { k: ["port-down"], t: "Port down", title: "Other interface down: admin down, error disabled" },
];

const sum = (c: Record<string, number>, ks: string[]) => ks.reduce((a, k) => a + (c[k] ?? 0), 0);

function Cnt({ n, crit }: { n: number; crit?: boolean }) {
  return <td className={`n${n ? (crit ? " crit" : " warn") : ""}`}>{n ? num(n) : "–"}</td>;
}

// Rows shown before "Show all": the page used to be 8,600 px tall with every list open.
const FIRST = { dev: 10, devShort: 5, port: 10, pat: 5, lines: 20 };

// total: the section's full count when the server sent only the busiest n ("5 of 59", then "Show the 50 busiest", not "5 of 50 · Show all 50").
function More({ id, n, shown, open, toggle, total = n }: { id: string; n: number; shown: number; open: boolean; toggle: (k: string) => void; total?: number }) {
  if (n <= shown && !open) return null;
  const capped = total > n;
  return (
    <div className="fz-pager">
      <span>{open ? `${num(n)}${capped ? ` of ${num(total)}` : ""} shown` : `${num(shown)} of ${num(total)}`}</span>
      <button type="button" className="btn xs" aria-expanded={open} onClick={() => toggle(id)}>{open ? "Fewer" : capped ? `Show the ${num(n)} busiest` : `Show all ${num(n)}`}</button>
    </div>
  );
}

// Last time and its code on one line, so a row is one line high.
function Last({ t, code }: { t: string; code?: string }) {
  return <td className="evp-last">{fmtDateTime(t)}{code && <span className="note mono"> {code}</span>}</td>;
}

// The host page needs the vCenter, which syslog does not carry: the API adds it (HostRef) when the topology knows the host.
function HostPageLink({ host, rows }: { host: string; rows: LogDeviceRow[] }) {
  const short = host.split(".")[0].toLowerCase();
  const ref = rows.find((r) => r.HostRef && r.Host.split(".")[0].toLowerCase() === short)?.HostRef;
  return ref ? <Link className="evp-open" to={refLink("host", ref)}>Open host page</Link> : null;
}


function Patterns({ p, open, toggle }: { p: PatternsResp; open: boolean; toggle: (k: string) => void }) {
  const rows = open ? p.Patterns : p.Patterns.slice(0, FIRST.pat);
  return (
    <section className="pn fadein" id="patterns" aria-label="New log patterns">
      <div className="ph">
        <h2>New log patterns since yesterday<span className="count">{num(p.Patterns.length)}</span></h2>
        <span className="note" title={p.Model ? `Labels by ${p.Model}, counts by SANset` : undefined}>Last 24 h vs the {p.BaselineDays} days before: new lines, or 5× their usual rate</span>
      </div>
      {p.Error ? <p className="note warn pad">{p.Error}</p> : p.Patterns.length === 0 ? <p className="note pad">Nothing new: every line of the last day matches a pattern of the week before, at its usual rate.</p> : (
        <div className="scroll">
          <table className="fixed ev-tbl">
            <thead><tr><th style={{ width: 92 }}>What</th><th style={{ width: 80 }}>From</th><th>Pattern</th><th className="r" style={{ width: 80 }}>Lines 24h</th><th className="r" style={{ width: 80 }} title="Average a day over the days before">Usual/day</th></tr></thead>
            <tbody>
              {rows.map((x: LogPattern, i) => (
                <tr key={i}>
                  <td>{x.Kind === "new" ? <span className="tag warn" title="Not seen in the days before">new</span> : <span className="tag info" title="Times its usual rate">×{(x.Ratio ?? 0) >= 10 ? Math.round(x.Ratio ?? 0) : (x.Ratio ?? 0).toFixed(1)}</span>}</td>
                  <td>{srcLabel[x.Src] ?? x.Src}</td>
                  <td>
                    {x.Label && <b>{x.Label}</b>}
                    <div className="ev-tpl" title="<NUM> and <*> stand for the parts that change from line to line">{x.Template}</div>
                    {x.Why && <div className="ev-why">{x.Why}</div>}
                    <details className="ev-samples"><summary>{x.Samples.length} sample line{x.Samples.length === 1 ? "" : "s"}</summary><pre>{x.Samples.join("\n")}</pre></details>
                  </td>
                  <td className="n">{num(x.Hits)}</td>
                  <td className="n">{x.Kind === "new" ? "–" : x.PerDay < 1 ? "<1" : num(Math.round(x.PerDay))}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <More id="pat" n={p.Patterns.length} shown={rows.length} open={open} toggle={toggle} />
      {p.Notes?.length ? <p className="note pad">{p.Notes.join(" ")}</p> : null}
    </section>
  );
}

const filterLabel: Record<string, string> = { host: "Host", naa: "LUN", switch: "Switch", port: "Port", q: "Text" };

// Events: storage events from syslog (ESXi, MDS, UCS, PowerFlex) and new log patterns.
// Where it hurts first (LUN paths, switch ports), then what is new, then the raw lines.
export function EventsPage() {
  const [sp, setSp] = useSearchParams();
  const f = { since: sp.get("since") ?? "24h", kind: sp.get("kind") ?? "", host: sp.get("host") ?? "", naa: sp.get("naa") ?? "", switch: sp.get("switch") ?? "", port: sp.get("port") ?? "", q: sp.get("q") ?? "" };
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v); else n.delete(k);
    setFilters(setSp, sp, n);
  };
  // "Show all" per section lives in the URL (?all=dev,lines) so Back and a shared link keep it, as on Congestion.
  const open = new Set((sp.get("all") ?? "").split(",").filter(Boolean));
  const toggle = (k: string) => {
    const s = new Set(open);
    if (s.has(k)) s.delete(k); else s.add(k);
    set("all", [...s].join(","));
  };
  const url = eventsQuery({ ...f, limit: "200" });
  const q = useQuery({ queryKey: ["events", url], queryFn: ({ signal }) => api<EventsResp>(url, signal), refetchInterval: 300_000 });
  const pq = useQuery({ queryKey: ["events-patterns"], queryFn: ({ signal }) => api<PatternsResp>("/api/events/patterns", signal), refetchInterval: 600_000 });
  if (q.isPending) return <Loading what="events" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const filters = (["host", "naa", "switch", "port", "q"] as const).filter((k) => f[k]);
  // The API puts stalls (dead paths, APD, credit loss, link failure) before the louder QUEUE FULL rows.
  const devs = d.Devices;
  const ports = d.Ports;
  // A port with a stall (link failure, credit loss) must show on the first screen: then fewer ESXi rows come first.
  const portStall = ports.some((r) => PORT_COLS.some((c) => c.k.some((k) => critKinds.has(k)) && sum(r.Counts, c.k) > 0));
  const devRows = open.has("dev") ? devs : devs.slice(0, portStall ? FIRST.devShort : FIRST.dev);
  const portRows = open.has("port") ? ports : ports.slice(0, FIRST.port);
  const lines = open.has("lines") ? d.Recent : d.Recent.slice(0, FIRST.lines);
  const capNote = (shown: number, total: number) => (total > shown ? ` · the ${num(shown)} busiest of ${num(total)}` : "");
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Events<small>{d.Configured ? `${num(d.RecentN)} storage events in the last ${d.Since}` : "off"}</small></h1><Purpose everySite /></div>
      </div>
      {!d.Configured ? (
        <section className="pn">
          <div className="ph"><h2>Not set up</h2></div>
          <div className="pb">
            <p>{d.Help}</p>
            <p className="note">Syslog is pushed by the hosts and switches, so reading it adds no load to any source. Pointing syslog at SANset is a change on the ESXi, MDS, UCS and PowerFlex side (or a forward from the SIEM), made by those teams.</p>
          </div>
        </section>
      ) : (
        <>
          <details className="fz-how">
            <summary>How to read it</summary>
            <ul className="fz-expl">
              <li><b>QUEUE FULL</b> (D:0x28) means the array port's queue was full: ESXi throttles that LUN's queue, so the VM waits in the host while the array's own latency looks fine.</li>
              <li><b>Path dead</b>, <b>APD</b> (all paths down) and <b>PDL</b> (permanent device loss) mean I/O stalls until it fails over or the LUN comes back: red. <b>Port monitor</b> trips and <b>credit loss</b> on a switch port point at slow drain or a bad link.</li>
              <li>Rows with red counts come first. Click a host to see only its events. Counts are lines SANset parsed from syslog in VictoriaLogs. New log patterns are found by SANset (Drain); a model only adds the label when one is set up.</li>
            </ul>
          </details>
          {d.Error && <p className="note warn">{d.Error}</p>}
          <div className="ev-bar">
            <span className="seg sm" role="group" aria-label="How far back">
              {SINCE.map((s) => <button key={s} type="button" aria-pressed={f.since === s} onClick={() => set("since", s === "24h" ? "" : s)}>{s}</button>)}
            </span>
            <span className="ev-kinds" role="group" aria-label="Kind of event">
              {d.Kinds.filter((k) => d.Totals[k.Kind] || f.kind === k.Kind).map((k) => (
                <button key={k.Kind} type="button" aria-pressed={f.kind === k.Kind} title={f.kind === k.Kind ? "Show every kind" : `Show only ${k.Label}`}
                  className={`ev-chip evp-chip${critKinds.has(k.Kind) ? " crit" : ""}${f.kind === k.Kind ? " on" : ""}`} onClick={() => set("kind", f.kind === k.Kind ? "" : k.Kind)}>
                  {k.Label} <b>{num(d.Totals[k.Kind] ?? 0)}</b>
                </button>
              ))}
            </span>
            {filters.map((k) => (
              <span key={k} className="evp-filter">
                <button type="button" className="ss-chip" aria-pressed onClick={() => set(k, "")} title="Remove filter">{filterLabel[k]} {k === "naa" ? shortNAA(f[k]) : f[k]}<span className="ss-x" aria-hidden="true">×</span></button>
                {k === "host" && <HostPageLink host={f.host} rows={d.Devices} />}
                {k === "naa" && <Link className="evp-open" to={`/luns/${enc(f.naa)}`}>Open LUN page</Link>}
                {k === "switch" && <Link className="evp-open" to={`/fabric/${enc(f.switch)}`}>Open switch page</Link>}
              </span>
            ))}
            {d.Truncated && <span className="note warn">Read capped at {num(d.Lines)} lines: counts are at least these.</span>}
          </div>
          <section className="pn fadein" aria-label="ESXi LUNs and paths">
            <div className="ph"><h2>ESXi: LUNs and paths<span className="count">{num(d.DevicesN)}</span></h2><span className="note">vmkernel and vobd, per host, LUN and path{capNote(d.Devices.length, d.DevicesN)}</span></div>
            {devs.length === 0 ? <p className="note pad">No ESXi storage events{filters.length || f.kind ? " for this filter" : ` in the last ${d.Since}`}.</p> : (
              <div className="scroll">
                <table className="ev-tbl evp-tbl">
                  <thead><tr><th>Host</th><th>LUN</th><th title="HBA:channel:target:LUN as ESXi names the path">Path</th>{DEV_COLS.map((c) => <th key={c.t} className="r" title={c.title}>{c.t}</th>)}<th>Last</th></tr></thead>
                  <tbody>
                    {devRows.map((r, i) => (
                      <tr key={i} title={r.Sample}>
                        <td><a href={`?${new URLSearchParams({ ...Object.fromEntries(sp), host: r.Host })}`} title="Show only this host's events" onClick={(e) => { e.preventDefault(); set("host", r.Host); }}>{r.Host}</a>{r.HostRef && <> <Link className="evp-open" to={refLink("host", r.HostRef)} title="Open host page">↗</Link></>}</td>
                        <td className="mono">{r.NAA ? <Link to={`/luns/${enc(r.NAA)}`} title={r.NAA}>{shortNAA(r.NAA)}</Link> : r.Datastore || "–"}</td>
                        <td className="mono">{r.Path || "–"}</td>
                        {DEV_COLS.map((c) => <Cnt key={c.t} n={sum(r.Counts, c.k)} crit={c.k.some((k) => critKinds.has(k))} />)}
                        <Last t={r.Last} code={r.Code} />
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            <More id="dev" n={devs.length} total={d.DevicesN} shown={devRows.length} open={open.has("dev")} toggle={toggle} />
          </section>
          <section className="pn fadein" aria-label="Switch and FI ports">
            <div className="ph"><h2>Fabric: switch and FI ports<span className="count">{num(d.PortsN)}</span></h2><span className="note">MDS and UCS syslog, per port{capNote(d.Ports.length, d.PortsN)}</span></div>
            {ports.length === 0 ? <p className="note pad">No fabric events{filters.length || f.kind ? " for this filter" : ` in the last ${d.Since}`}.</p> : (
              <div className="scroll">
                <table className="ev-tbl evp-tbl">
                  <thead><tr><th>Switch</th><th>Port</th>{PORT_COLS.map((c) => <th key={c.t} className="r" title={c.title}>{c.t}</th>)}<th>Last</th></tr></thead>
                  <tbody>
                    {portRows.map((r, i) => (
                      <tr key={i} title={r.Sample}>
                        <td>{r.Src === "mds" ? <Link to={`/fabric/${enc(r.Switch)}`}>{r.Switch}</Link> : r.Switch} <span className="note">{srcLabel[r.Src]}</span></td>
                        <td className="mono">{r.Src === "mds" && r.Port ? <Link to={`/fabric/${enc(r.Switch)}?port=${enc(r.Port)}`} title="Open this port on the switch page">{r.Port}</Link> : r.Port || "switch"}</td>
                        {PORT_COLS.map((c) => <Cnt key={c.t} n={sum(r.Counts, c.k)} crit={c.k.some((k) => critKinds.has(k))} />)}
                        <Last t={r.Last} code={r.Code} />
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
            <More id="port" n={ports.length} total={d.PortsN} shown={portRows.length} open={open.has("port")} toggle={toggle} />
          </section>
          {!f.host && !f.naa && !f.switch && pq.data && pq.data.Configured && <Patterns p={pq.data} open={open.has("pat")} toggle={toggle} />}
          <section className="pn fadein" aria-label="Latest events">
            <div className="ph"><h2>Latest lines<span className="count">{num(d.RecentN)}</span></h2><span className="note">newest first{d.RecentN > d.Recent.length ? `; the page reads the newest ${num(d.Recent.length)}` : ""}</span></div>
            {d.Recent.length === 0 ? <p className="note pad">No events{filters.length || f.kind ? " for this filter" : ""}.</p> : (
              <ul className="ev-lines">
                {lines.map((e, i) => <li key={i} title={e.Line}><span className="ev-t">{fmtDateTime(e.Time)}</span> <span className="ev-h">{e.Host}</span> <span className="mono">{e.Line}</span></li>)}
              </ul>
            )}
            <More id="lines" n={d.Recent.length} shown={lines.length} open={open.has("lines")} toggle={toggle} />
          </section>
        </>
      )}
      {d.ArrayFPIN && (d.ArrayFPIN.RowsN > 0 || d.ArrayFPIN.Read > 0) && <ArrayFPIN r={d.ArrayFPIN} />}
      {d.ArrayAlerts && <PmaxAlertTable r={d.ArrayAlerts} title="PowerMax alerts" showArray />}
    </div>
  );
}
