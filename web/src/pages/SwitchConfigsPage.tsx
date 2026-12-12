import "./fabric.css";
import type { ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, lists, enc, num } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { PortMonitorAudit } from "./PortMonitorAudit";

type Off = { switch: string; missing: string[]; extra: string[] };
type Rule = { rule: { name: string; match: string; fabric?: string }; switches: number; agree: number; ref: string; off: Off[] };
type Twin = { A: string; B: string; Differences: number; OnlyA: string[]; OnlyB: string[] };
type Row = { Switch: string; Day: string; Summary: string; Added: number; Removed: number };
export type Resp = { Available: boolean; Switches: number; Rules: Rule[]; Twins: Twin[]; Changes: Row[]; Defaults: boolean };

const sw = (n: string) => <Link to={`/fabric/${enc(n)}?tab=changes`}>{n}</Link>;

const views: [string, string][] = [["", "Compare"], ["pmon", "Port monitor"]];

// Every switch's config backup at once: golden rules, fabric twins, last week's changes;
// tab Port monitor: the port-monitor policy audit (docs/port-monitor.md).
export function SwitchConfigsPage() {
  const [sp, setSp] = useSearchParams();
  const view = sp.get("tab") === "pmon" ? "pmon" : "";
  const tabs = (
    <div className="tabs" role="tablist" aria-label="Switch config views">
      {views.map(([v, l]) => (
        <button key={v} type="button" role="tab" aria-selected={view === v}
          onClick={() => setSp(v ? new URLSearchParams({ tab: v }) : new URLSearchParams(), { replace: true })}>{l}</button>
      ))}
    </div>
  );
  if (view === "pmon") {
    return (
      <div className="fz">
        <div className="fz-head">
          <div><h1>Switch configs<small>port-monitor policy audit</small></h1><Purpose everySite /></div>
          {tabs}
        </div>
        <PortMonitorAudit />
      </div>
    );
  }
  return <CompareView tabs={tabs} />;
}

function CompareView({ tabs }: { tabs: ReactNode }) {
  const q = useQuery({ queryKey: ["config-compare"], queryFn: ({ signal }) => api<Resp>("/api/config-compare", signal).then((d) => lists(d, "Rules")), staleTime: 300_000 });
  if (q.isPending) return <Loading what="switch configs" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const bad = d.Rules.filter((r) => r.off.length).length;
  // Rules not met first, then the rest in their order from Settings.
  const rules = [...d.Rules].sort((a, b) => Number(b.off.length > 0) - Number(a.off.length > 0));
  const twinsOff = d.Twins.filter((t) => t.Differences).length;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Switch configs<small>{d.Available ? `${num(d.Switches)} switches, ${bad ? `${num(bad)} golden rule${bad > 1 ? "s" : ""} not met` : "golden rules met"}` : "no backup yet"}</small></h1><Purpose everySite /></div>
        {tabs}
      </div>
      {!d.Available ? <div className="pn"><div className="pb note">No running-config copy yet. The collector reads one per switch per day (01:00-03:00 UTC).</div></div> : (
        <>
          <section className="pn">
            <div className="ph"><h2 title="Parts of the config every switch should have the same">Golden rules<span className="count">{bad ? `${num(bad)} not met` : "all met"}</span></h2><span className="note">{d.Defaults ? "Built-in rules; change them in " : "From "}<Link to="/settings?tab=golden">Settings, Golden rules</Link>. Reference = the most common lines.</span></div>
            <table className="st-tbl">
              <thead><tr><th>Rule</th><th title="The config lines this rule compares: this line and the lines under it">Config section</th><th>Scope</th><th className="r" title="Switches whose lines match the reference">Alike</th><th title="Switches that differ; −missing +extra lines against the reference">Differs</th></tr></thead>
              <tbody>
                {rules.map((r) => (
                  <tr key={r.rule.name}>
                    <td>{r.rule.name}</td>
                    <td className="mono" style={{ whiteSpace: "nowrap" }}>{r.rule.match.trim()}</td>
                    <td style={{ whiteSpace: "nowrap" }}>{r.rule.fabric ? `Fabric ${r.rule.fabric}` : "Both fabrics"}</td>
                    <td className={`r${r.off.length ? " scp-warn" : ""}`} style={{ whiteSpace: "nowrap" }}>{num(r.agree)} / {num(r.switches)}</td>
                    <td>{r.off.length === 0 ? <span className="tag ok">none</span> : r.off.map((o, i) => <span key={o.switch}>{i > 0 && ", "}{sw(o.switch)} <span className="note" title={[o.missing.length && `${o.missing.length} line${o.missing.length === 1 ? "" : "s"} missing: ${o.missing.join(" | ")}`, o.extra.length && `${o.extra.length} extra: ${o.extra.join(" | ")}`].filter(Boolean).join("\n")}>(−{o.missing.length} +{o.extra.length})</span></span>)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
          <section className="pn">
            <div className="ph"><h2 title="Each fabric A switch should be set up like its fabric B twin">Fabric twins<span className="count">{twinsOff ? `${num(twinsOff)} of ${num(d.Twins.length)} differ` : `${num(d.Twins.length)} alike`}</span></h2><span className="note">Names, WWNs, VSAN ids, addresses and zoning left out.</span></div>
            {d.Twins.length === 0 ? <div className="pb note">No twin pairs found: switch names do not pair up across fabric A and B.</div> : (
            <table className="st-tbl">
              <thead><tr><th>Fabric A</th><th>Fabric B</th><th className="r">Lines differ</th><th>First difference</th></tr></thead>
              <tbody>
                {d.Twins.map((t) => (
                  <tr key={t.A}>
                    <td>{sw(t.A)}</td><td>{sw(t.B)}</td>
                    <td className={`r${t.Differences ? " scp-warn" : ""}`}>{num(t.Differences)}</td>
                    <td className="mono cfg-first" title={[...t.OnlyA.map((l) => `only on ${t.A}: ${l}`), ...t.OnlyB.map((l) => `only on ${t.B}: ${l}`)].slice(0, 20).join("\n") || undefined}>{t.OnlyA[0] ? `only ${t.A}: ${t.OnlyA[0]}` : t.OnlyB[0] ? `only ${t.B}: ${t.OnlyB[0]}` : ""}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            )}
          </section>
          <section className="pn">
            <div className="ph"><h2>Changes, last 7 days<span className="count">{num(d.Changes.length)}</span></h2><Link className="note" to="/history?kind=config">All in What changed</Link></div>
            {d.Changes.length === 0 ? <div className="pb note">No config change in the last 7 days.</div> : (
              <table className="st-tbl">
                <thead><tr><th>Day</th><th>Switch</th><th>Change</th><th className="r">Lines</th></tr></thead>
                <tbody>
                  {d.Changes.map((c) => (
                    <tr key={c.Switch + c.Day}>
                      <td className="scp-nw">{c.Day}</td>
                      <td><Link to={`/fabric/${enc(c.Switch)}?tab=changes&cfg=${c.Day}`}>{c.Switch}</Link></td>
                      <td>{c.Summary}</td>
                      <td className="r scp-nw"><span className="cfg-add">+{num(c.Added)}</span> <span className="cfg-del">−{num(c.Removed)}</span></td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>
        </>
      )}
    </div>
  );
}
