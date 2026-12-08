import "./fabric.css";
import "./events.css";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, fmtDateTime, num, shortNAA } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { critKinds, eventsQuery, srcLabel, type EventsResp, type LogPattern, type PatternsResp } from "../events";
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

function Patterns({ p }: { p: PatternsResp }) {
  return (
    <section className="pn fadein" id="patterns" aria-label="New log patterns">
      <div className="ph">
        <h2>New log patterns since yesterday<span className="count">{num(p.Patterns.length)}</span></h2>
        <span className="note">last 24 h against the {p.BaselineDays} days before; only new or ≥5× usual{p.Model ? ` · labels by ${p.Model}, counts by SANset` : ""}</span>
      </div>
      {p.Error ? <p className="note warn pad">{p.Error}</p> : p.Patterns.length === 0 ? <p className="note pad">Nothing new: every line of the last day matches a pattern of the week before, at its usual rate.</p> : (
        <div className="scroll">
          <table className="fixed ev-tbl">
            <thead><tr><th style={{ width: 92 }}>What</th><th style={{ width: 80 }}>From</th><th>Pattern</th><th className="r" style={{ width: 80 }}>Lines 24h</th><th className="r" style={{ width: 80 }} title="Average a day over the days before">Usual/day</th></tr></thead>
            <tbody>
              {p.Patterns.map((x: LogPattern, i) => (
                <tr key={i}>
                  <td>{x.Kind === "new" ? <span className="tag warn">new</span> : <span className="tag info">×{(x.Ratio ?? 0) >= 10 ? Math.round(x.Ratio ?? 0) : (x.Ratio ?? 0).toFixed(1)}</span>}</td>
                  <td>{srcLabel[x.Src] ?? x.Src}</td>
                  <td>
                    {x.Label && <b>{x.Label}</b>}
                    <div className="ev-tpl">{x.Template}</div>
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
      {p.Notes?.length ? <p className="note pad">{p.Notes.join(" ")}</p> : null}
    </section>
  );
}

// Events: storage events from syslog (ESXi, MDS, UCS, PowerFlex) and new log patterns.
export function EventsPage() {
  const [sp, setSp] = useSearchParams();
  const f = { since: sp.get("since") ?? "24h", kind: sp.get("kind") ?? "", host: sp.get("host") ?? "", naa: sp.get("naa") ?? "", switch: sp.get("switch") ?? "", port: sp.get("port") ?? "", q: sp.get("q") ?? "" };
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v); else n.delete(k);
    setFilters(setSp, sp, n);
  };
  const url = eventsQuery({ ...f, limit: "200" });
  const q = useQuery({ queryKey: ["events", url], queryFn: ({ signal }) => api<EventsResp>(url, signal), refetchInterval: 300_000 });
  const pq = useQuery({ queryKey: ["events-patterns"], queryFn: ({ signal }) => api<PatternsResp>("/api/events/patterns", signal), refetchInterval: 600_000 });
  if (q.isPending) return <Loading what="events" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const filters = (["host", "naa", "switch", "port", "q"] as const).filter((k) => f[k]);
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Events<small>{d.Configured ? `${num(d.RecentN)} storage events in the last ${d.Since}` : "off"}</small></h1><Purpose /></div>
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
              <li><b>QUEUE FULL</b> (D:0x28) means the array port's queue was full: ESXi throttles that device's queue, so the VM waits in the host while the array's own latency looks fine.</li>
              <li><b>Path dead</b>, <b>APD</b> and <b>PDL</b> mean I/O stalls until it fails over or the device comes back. <b>Port monitor</b> trips and <b>credit loss</b> on a switch port point at slow drain or a bad link.</li>
              <li>Counts are lines SANset parsed from syslog in VictoriaLogs. New log patterns are found by SANset (Drain); a model only adds the label when one is set up.</li>
            </ul>
          </details>
          {d.Error && <p className="note warn">{d.Error}</p>}
          <div className="ev-bar">
            <span className="seg sm" role="group" aria-label="How far back">
              {SINCE.map((s) => <button key={s} type="button" aria-pressed={f.since === s} onClick={() => set("since", s === "24h" ? "" : s)}>{s}</button>)}
            </span>
            <span className="ev-kinds">
              {d.Kinds.filter((k) => d.Totals[k.Kind] || f.kind === k.Kind).map((k) => (
                <a key={k.Kind} href="#" className={`ev-chip${critKinds.has(k.Kind) ? " crit" : ""}${f.kind === k.Kind ? " on" : ""}`} onClick={(e) => { e.preventDefault(); set("kind", f.kind === k.Kind ? "" : k.Kind); }}>
                  {k.Label} <b>{num(d.Totals[k.Kind] ?? 0)}</b>
                </a>
              ))}
            </span>
            {filters.map((k) => <span key={k} className="chip">{k} {f[k]} <a href="#" aria-label={`Clear ${k}`} onClick={(e) => { e.preventDefault(); set(k, ""); }}>×</a></span>)}
            {d.Truncated && <span className="note warn">Read capped at {num(d.Lines)} lines: counts are at least these.</span>}
          </div>
          {!f.host && !f.naa && !f.switch && pq.data && pq.data.Configured && <Patterns p={pq.data} />}
          <section className="pn fadein" aria-label="ESXi devices and paths">
            <div className="ph"><h2>ESXi: devices and paths<span className="count">{num(d.DevicesN)}</span></h2><span className="note">vmkernel and vobd, per host, device and path</span></div>
            {d.Devices.length === 0 ? <p className="note pad">No ESXi storage events.</p> : (
              <div className="scroll">
                <table className="ev-tbl">
                  <thead><tr><th>Host</th><th>Device</th><th>Path</th>{DEV_COLS.map((c) => <th key={c.t} className="r" title={c.title}>{c.t}</th>)}<th>Last</th></tr></thead>
                  <tbody>
                    {d.Devices.map((r, i) => (
                      <tr key={i} title={r.Sample}>
                        <td><a href="#" onClick={(e) => { e.preventDefault(); set("host", r.Host); }}>{r.Host}</a></td>
                        <td className="mono">{r.NAA ? <Link to={`/luns/${enc(r.NAA)}`} title={r.NAA}>{shortNAA(r.NAA)}</Link> : r.Datastore || "–"}</td>
                        <td className="mono">{r.Path || "–"}</td>
                        {DEV_COLS.map((c) => <Cnt key={c.t} n={sum(r.Counts, c.k)} crit={c.k.some((k) => critKinds.has(k))} />)}
                        <td>{fmtDateTime(r.Last)}{r.Code && <div className="note mono">{r.Code}</div>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
          <section className="pn fadein" aria-label="Switch and FI ports">
            <div className="ph"><h2>Fabric: switch and FI ports<span className="count">{num(d.PortsN)}</span></h2><span className="note">MDS and UCS syslog, per port</span></div>
            {d.Ports.length === 0 ? <p className="note pad">No fabric events.</p> : (
              <div className="scroll">
                <table className="ev-tbl">
                  <thead><tr><th>Switch</th><th>Port</th>{PORT_COLS.map((c) => <th key={c.t} className="r" title={c.title}>{c.t}</th>)}<th>Last</th></tr></thead>
                  <tbody>
                    {d.Ports.map((r, i) => (
                      <tr key={i} title={r.Sample}>
                        <td>{r.Src === "mds" ? <Link to={`/fabric/${enc(r.Switch)}${r.Port ? `?port=${enc(r.Port)}` : ""}`}>{r.Switch}</Link> : r.Switch} <span className="note">{srcLabel[r.Src]}</span></td>
                        <td className="mono">{r.Port || "switch"}</td>
                        {PORT_COLS.map((c) => <Cnt key={c.t} n={sum(r.Counts, c.k)} crit={c.k.some((k) => critKinds.has(k))} />)}
                        <td>{fmtDateTime(r.Last)}{r.Code && <div className="note mono">{r.Code}</div>}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
          <section className="pn fadein" aria-label="Latest events">
            <div className="ph"><h2>Latest<span className="count">{num(d.RecentN)}</span></h2><span className="note">newest first{d.RecentN > d.Recent.length ? `, first ${num(d.Recent.length)}` : ""}</span></div>
            {d.Recent.length === 0 ? <p className="note pad">No events{filters.length || f.kind ? " for this filter" : ""}.</p> : (
              <ul className="ev-lines">
                {d.Recent.map((e, i) => <li key={i} title={e.Line}><span className="ev-t">{fmtDateTime(e.Time)}</span> <span className="ev-h">{e.Host}</span> <span className="mono">{e.Line}</span></li>)}
              </ul>
            )}
          </section>
        </>
      )}
    </div>
  );
}
