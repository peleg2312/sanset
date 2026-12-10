import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type PMonFinding, type PMonResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { matchText } from "../components/listFilter";

const sevTag: Record<string, [string, string]> = { crit: ["crit", "Critical"], warn: ["warn", "Warning"], info: ["info", "Note"] };
const sevRank: Record<string, number> = { crit: 0, warn: 1, info: 2 };

const kindLabel: Record<string, string> = {
  monitor_off: "Port monitor off", no_policy: "No policy", default_only: "Default policy only", missing_counter: "Counter not monitored",
  implicit_counter: "Default values", looser: "Looser", stricter: "Stricter", edge_core: "Edge / core", one_policy_all: "One policy for all",
  portguard_shut: "Portguard shut", portguard_flap: "Portguard flap", slowport_off: "Slowport off", slowport_high: "Slowport delay",
  no_syslog: "Not to syslog", twin_differs: "Differs from twin", majority_differs: "Differs from most", unknown_lines: "Unknown lines",
};

function Fix({ f }: { f: PMonFinding }) {
  if (!f.fix.length) return null;
  return (
    <details className="pm-fix">
      <summary>Config lines</summary>
      <pre className="mono">{f.fix.join("\n")}</pre>
    </details>
  );
}

// Port-monitor policy audit, from the daily config backups (docs/port-monitor.md). A tab of Switch configs.
export function PortMonitorAudit() {
  const [f, set] = useListFilters("", { fabric: "", sev: "", sw: "", kind: "" });
  const q = useQuery({ queryKey: ["portmonitor"], queryFn: ({ signal }) => api<PMonResp>("/api/fabric/portmonitor", signal), staleTime: 300_000 });
  if (q.isPending) return <Loading what="port-monitor audit" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  if (!d.available) return <div className="pn"><div className="pb note">{d.note || "No running-config copy yet."}</div></div>;
  const fabricOf = new Map(d.switches.map((s) => [s.switch, s.fabric]));
  // skip: the filter whose own options are being counted (each counts under the others).
  const keep = (x: PMonFinding, skip = "") => (!f.fabric || x.fabric === f.fabric) && (skip === "sev" || !f.sev || x.severity === f.sev) && (!f.sw || x.switch === f.sw)
    && (skip === "kind" || !f.kind || x.kind === f.kind) && (!f.q || matchText(f.q, x.switch, x.text, x.counter, x.policy));
  const rows = d.findings.filter((x) => keep(x)).sort((a, b) => (sevRank[a.severity] - sevRank[b.severity]) || a.switch.localeCompare(b.switch));
  const count = (by: "sev" | "kind", v: string) => d.findings.filter((x) => (by === "sev" ? x.severity : x.kind) === v && keep(x, by)).length;
  const kinds = [...new Set(d.findings.map((x) => x.kind))].sort((a, b) => (kindLabel[a] ?? a).localeCompare(kindLabel[b] ?? b));
  return (
    <>
      <section className="pn">
        <div className="ph"><h2 title="Active port-monitor policies per switch, from the newest config backup">Switches<span className="count">{num(d.counts.crit)} critical · {num(d.counts.warn)} warning · {num(d.counts.info)} notes</span></h2>
          <span className="note">Read from the daily config backup; no switch call. Compared with Cisco's sample policies{d.overrides ? ` (${num(d.overrides)} values set by the site)` : ""}, the fabric twin and most switches.</span></div>
        <table className="st-tbl">
          <thead><tr><th>Switch</th><th>Release</th><th title="Active policy on edge ports (array ports, hosts cabled to the switch)">Edge policy</th><th title="Active policy on core ports (ISLs and NPV uplinks such as UCS FIs)">Core policy</th><th title="system timeout slowport-monitor, ms">Slowport</th><th className="r">Critical</th><th className="r">Warning</th><th className="r">Notes</th><th>First issue</th></tr></thead>
          <tbody>
            {d.switches.map((s) => (
              <tr key={s.switch} className={f.sw === s.switch ? "sel" : undefined}>
                <td><Link to={`/fabric/${enc(s.switch)}?tab=changes`}>{s.switch}</Link> <span className={s.fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${s.fabric}`}>{s.fabric}</span></td>
                <td className="mono">{s.release || "–"}</td>
                <td className="mono">{!s.enabled ? <span className="tag crit">off</span> : s.edge || <span className="tag warn">none</span>}</td>
                <td className="mono">{!s.enabled ? <span className="tag crit">off</span> : s.core || <span className="tag warn">none</span>}</td>
                <td className="scp-nw">{["edge", "core"].map((t) => `${t} ${s.slowport?.[t] != null ? `${s.slowport[t]} ms` : "off"}`).join(", ")}</td>
                <td className={`r${s.crit ? " scp-warn" : ""}`}><button type="button" className="pm-link" onClick={() => set({ sw: s.switch, sev: "crit" })} disabled={!s.crit}>{num(s.crit)}</button></td>
                <td className="r"><button type="button" className="pm-link" onClick={() => set({ sw: s.switch, sev: "warn" })} disabled={!s.warn}>{num(s.warn)}</button></td>
                <td className="r"><button type="button" className="pm-link" onClick={() => set({ sw: s.switch, sev: "info" })} disabled={!s.info}>{num(s.info)}</button></td>
                <td className="pm-top" title={s.top.join("\n") || undefined}>{s.top[0] ?? <span className="tag ok">none</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
      <ListFilters f={f} set={set} className="solo" clear={["fabric", "sev", "sw", "kind"]} placeholder="Switch, counter or text" count={rows.length !== d.findings.length ? `${num(rows.length)} of ${num(d.findings.length)}` : undefined}>
        <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={["A", "B"].filter((x) => [...fabricOf.values()].includes(x)).map((x) => ({ value: x, label: `Fabric ${x}` }))} />
        <Chips label="Severity" value={f.sev} onChange={(v) => set({ sev: v })} options={(["crit", "warn", "info"] as const).map((x) => ({ value: x, label: sevTag[x][1], count: count("sev", x) }))} />
        <Chips label="Finding" value={f.kind} onChange={(v) => set({ kind: v })} options={kinds.map((k) => ({ value: k, label: kindLabel[k] ?? k, count: count("kind", k) }))} />
        {f.sw && <button type="button" className="pm-link" onClick={() => set({ sw: "" })}>Only {f.sw} ×</button>}
      </ListFilters>
      <section className="pn" aria-label="Findings">
        <div className="ph"><h2>Findings<span className="count">{num(rows.length)}</span></h2><span className="note">Config lines are text to review and paste yourself; SANset changes nothing.</span></div>
        {rows.length === 0 ? <div className="pb note">No finding with these filters.</div> : (
          <table className="fixed st-tbl pm-tbl">
            <thead><tr><th className="pm-sev">Severity</th><th className="pm-sw">Switch</th><th className="pm-kind">Finding</th><th>What and how to fix</th></tr></thead>
            <tbody>
              {rows.map((x, i) => (
                <tr key={`${x.switch}/${x.kind}/${x.type}/${x.counter}/${i}`}>
                  <td><span className={`tag ${sevTag[x.severity][0]}`}>{sevTag[x.severity][1]}</span></td>
                  <td>{x.switch} <span className={x.fabric === "B" ? "lane-b" : "lane-a"}>{x.fabric}</span></td>
                  <td>{kindLabel[x.kind] ?? x.kind}{x.type && <span className="sub">{x.type} ports{x.counter ? ` · ${x.counter}` : ""}</span>}</td>
                  <td className="pm-text">{x.text}<Fix f={x} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
      <details className="pn pm-ref">
        <summary>Reference values ({d.source})</summary>
        <p className="note">Poll interval, rising / falling threshold and event level per counter. Cisco's guide: <code>{d.source_url}</code>. Slowport-monitor {num(d.slowport_ms)} ms on core and edge. Override single values with <code>collector.port_monitor.reference</code>.</p>
        <table className="st-tbl">
          <thead><tr><th>Counter</th><th>Edge</th><th>Core</th></tr></thead>
          <tbody>
            {d.reference.map((r) => (
              <tr key={r.counter}><td className="mono">{r.counter}</td><td className="mono">{refText(r.edge)}</td><td className="mono">{refText(r.core)}</td></tr>
            ))}
          </tbody>
        </table>
      </details>
    </>
  );
}

function refText(v: PMonResp["reference"][number]["edge"]) {
  if (!v || v.off) return "not monitored";
  return `${v.poll}s ${v.mode} ${v.rising}/${v.rising_event} ↓${v.falling}/${v.falling_event}`;
}
