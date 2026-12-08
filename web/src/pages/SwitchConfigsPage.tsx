import "./fabric.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";

type Off = { switch: string; missing: string[]; extra: string[] };
type Rule = { rule: { name: string; match: string; fabric?: string }; switches: number; agree: number; ref: string; off: Off[] };
type Twin = { A: string; B: string; Differences: number; OnlyA: string[]; OnlyB: string[] };
type Row = { Switch: string; Day: string; Summary: string; Added: number; Removed: number };
type Resp = { Available: boolean; Switches: number; Rules: Rule[]; Twins: Twin[]; Changes: Row[]; Defaults: boolean };

const sw = (n: string) => <Link to={`/fabric/${enc(n)}#config`}>{n}</Link>;

// Every switch's config backup at once: golden rules, fabric twins, last week's changes.
export function SwitchConfigsPage() {
  const q = useQuery({ queryKey: ["config-compare"], queryFn: ({ signal }) => api<Resp>("/api/config-compare", signal), staleTime: 300_000 });
  if (q.isPending) return <Loading what="switch configs" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const bad = d.Rules.filter((r) => r.off.length).length;
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Switch configs<small>{d.Available ? `${num(d.Switches)} switches, ${bad ? `${num(bad)} golden rule${bad > 1 ? "s" : ""} not met` : "golden rules met"}` : "no backup yet"}</small></h1><Purpose /></div>
      </div>
      {!d.Available ? <div className="pn"><div className="pb note">No running-config copy yet. The collector reads one per switch per day (01:00-03:00 UTC).</div></div> : (
        <>
          <section className="pn">
            <div className="ph"><h2>Golden rules</h2><span className="note">{d.Defaults ? "built-in rules; change them in Settings > Golden rules" : "from Settings > Golden rules"}. Reference = the most common lines.</span></div>
            <table className="st-tbl">
              <thead><tr><th>Rule</th><th>Lines under</th><th>Scope</th><th className="r">Alike</th><th>Differs</th></tr></thead>
              <tbody>
                {d.Rules.map((r) => (
                  <tr key={r.rule.name}>
                    <td>{r.rule.name}</td>
                    <td className="mono">{r.rule.match.trim()}</td>
                    <td>{r.rule.fabric ? `Fabric ${r.rule.fabric}` : "Both fabrics"}</td>
                    <td className="r">{num(r.agree)} / {num(r.switches)}</td>
                    <td>{r.off.length === 0 ? <span className="tag ok">none</span> : r.off.map((o, i) => <span key={o.switch}>{i > 0 && ", "}{sw(o.switch)} <span className="note">(−{o.missing.length} +{o.extra.length})</span></span>)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
          <section className="pn">
            <div className="ph"><h2>Fabric twins</h2><span className="note">Fabric A switch vs its fabric B twin; names, WWNs, VSAN ids, addresses and zoning left out.</span></div>
            <table className="st-tbl">
              <thead><tr><th>Fabric A</th><th>Fabric B</th><th className="r">Lines differ</th><th>First difference</th></tr></thead>
              <tbody>
                {d.Twins.map((t) => (
                  <tr key={t.A}>
                    <td>{sw(t.A)}</td><td>{sw(t.B)}</td>
                    <td className="r">{t.Differences ? <b className="cfg-del">{num(t.Differences)}</b> : "0"}</td>
                    <td className="mono cfg-first">{t.OnlyA[0] ? `A: ${t.OnlyA[0]}` : t.OnlyB[0] ? `B: ${t.OnlyB[0]}` : ""}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
          <section className="pn">
            <div className="ph"><h2>Changes, last 7 days<span className="count">{num(d.Changes.length)}</span></h2><Link className="note" to="/history?kind=config">All in What changed</Link></div>
            {d.Changes.length === 0 ? <div className="pb note">No config change in the last 7 days.</div> : (
              <table className="st-tbl">
                <thead><tr><th>Day</th><th>Switch</th><th>Change</th><th className="r">Lines</th></tr></thead>
                <tbody>
                  {d.Changes.map((c) => (
                    <tr key={c.Switch + c.Day}>
                      <td className="nw">{c.Day}</td>
                      <td><Link to={`/fabric/${enc(c.Switch)}?cfg=${c.Day}#config`}>{c.Switch}</Link></td>
                      <td>{c.Summary}</td>
                      <td className="r nw"><span className="cfg-add">+{num(c.Added)}</span> <span className="cfg-del">−{num(c.Removed)}</span></td>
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
