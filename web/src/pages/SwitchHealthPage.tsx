import "./fabric.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type HealthCheck, type SwitchHealth, type SwitchHealthResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";

// Grid headers stay on one line at laptop width; the full check name is on hover and in Findings.
const shortCol: Record<string, string> = {
  cores: "Cores", locks: "Locks", fcns: "Name server", creditloss: "Credit loss", uptime: "Reloads",
};
import { Purpose } from "../components/Purpose";

const tagOf: Record<HealthCheck["state"], [string, string]> = {
  fail: ["crit", "Fail"], warn: ["warn", "Warn"], pass: ["ok", "Pass"], unknown: ["info", "–"],
};

function readAgo(t: string) {
  const h = (Date.now() - Date.parse(t)) / 3_600_000;
  if (!(h >= 0)) return "";
  return h < 1 ? "read under an hour ago" : `read ${Math.round(h)} h ago`;
}

// Pass is a quiet dot, so the few Fail and Warn pills stand out in a grid of 100+ cells.
function Cell({ c }: { c: HealthCheck }) {
  const [cls, label] = tagOf[c.state];
  return (
    <td className="sh-cell" title={c.reason}>
      {c.state === "pass" ? <span className="sh-pass" role="img" aria-label="Pass" /> : <span className={`tag ${cls}`}>{label}</span>}
    </td>
  );
}

function SwitchName({ s }: { s: SwitchHealth }) {
  // Same quiet fabric letter as the congestion, optics and fabric tables.
  return <><Link to={`/fabric/${enc(s.Switch)}`}>{s.Switch}</Link> <span className={s.Fabric === "B" ? "lane-b" : "lane-a"} title={`Fabric ${s.Fabric}`}>{s.Fabric}</span></>;
}

// MDS switch health: the checks TAC runs first, read every few hours with plain show commands.
export function SwitchHealthPage() {
  const q = useQuery({ queryKey: ["switch-health"], queryFn: ({ signal }) => api<SwitchHealthResp>("/api/fabric/switch-health", signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="switch health" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const cols = d.Switches.find((s) => s.Checks.length)?.Checks.map((c) => [c.name, c.title]) ?? [];
  const findings = d.Switches.flatMap((s) => s.Checks.filter((c) => c.state === "fail" || c.state === "warn").map((c) => ({ s, c })))
    .sort((a, b) => (a.c.state === b.c.state ? 0 : a.c.state === "fail" ? -1 : 1));
  const total = d.Switches.length;
  // One "read 4 h ago" for the page when every switch was read in the same hour, not one per row.
  const ages = new Set(d.Switches.filter((s) => s.Checks.length).map((s) => readAgo(s.ReadAt)));
  const oneAge = ages.size === 1 ? [...ages][0] : "";
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Switch health<small>{d.Fail + d.Warn ? `${num(d.Fail + d.Warn)} of ${num(total)} switches need a look` : `${num(total)} switches, all fine`}{oneAge ? `, ${oneAge}` : ""}</small></h1><Purpose /></div>
      </div>
      <StaleNote types={["mds"]} />
      <details className="fz-how">
        <summary>How to read it</summary>
        <ul className="fz-expl">
          <li>CPU, memory, bootflash, core files, locks, name server, modules, credit loss and reloads, read every few hours with show commands only.</li>
          <li><b>Core file</b>: a process crashed. Send it to TAC, then clear it.</li>
          <li><b>Zone or CFS lock</b> nobody is using blocks every zoning change in the fabric until it is committed or cleared.</li>
          <li><b>–</b>: the switch's release did not answer that command; <code>sanset probe</code> shows which.</li>
        </ul>
      </details>
      {d.Errors?.length ? <p className="note warn">Some readings are missing: {d.Errors.join("; ")}</p> : null}
      {!total && <section className="pn cg-empty"><p>No MDS switches yet. Add them in <Link to="/sources">Sources</Link>.</p></section>}
      {findings.length > 0 && (
        <section className="pn cg-sec fadein" aria-label="Findings">
          <div className="ph"><h2>Findings<span className="count">{d.FailChecks ? `${num(d.FailChecks)} fail` : ""}{d.FailChecks && d.WarnChecks ? " · " : ""}{d.WarnChecks ? `${num(d.WarnChecks)} warn` : ""}</span></h2></div>
          <table className="fixed cg-tbl sh-find">
            <thead><tr><th>Switch</th><th>Check</th><th>Why</th></tr></thead>
            <tbody>
              {findings.map(({ s, c }) => (
                <tr key={`${s.Switch}/${c.name}`} className={c.state === "fail" ? "hot" : undefined}>
                  <td><SwitchName s={s} /></td>
                  <td><span className={`tag ${tagOf[c.state][0]}`}>{tagOf[c.state][1]}</span> {c.title}</td>
                  <td className="sh-why">{c.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
      {total > 0 && (
        <section className="pn cg-sec fadein" aria-label="All switches">
          <div className="ph"><h2>All switches<span className="count">{num(d.Pass)} pass{d.Unread ? ` · ${num(d.Unread)} not read yet` : ""}</span></h2></div>
          <div className="sh-wrap">
            <table className="cg-tbl sh-grid">
              <thead><tr><th>Switch</th>{cols.map(([n, t]) => <th key={n} className="sh-cell" title={t}>{shortCol[n] ?? t}</th>)}</tr></thead>
              <tbody>
                {d.Switches.map((s) => (
                  <tr key={s.Switch}>
                    <td><SwitchName s={s} />{(!oneAge || !s.Checks.length) && <span className="sub">{s.Checks.length ? readAgo(s.ReadAt) : "not read yet"}</span>}</td>
                    {s.Checks.length ? s.Checks.map((c) => <Cell key={c.name} c={c} />) : cols.map(([n]) => <td key={n} className="sh-cell">–</td>)}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </div>
  );
}
