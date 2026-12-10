import "./fabric.css";
import { ErrText } from "../components/ErrText";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type HealthCheck, type SwitchHealth, type SwitchHealthResp } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";

// Grid headers stay on one line at laptop width; the full check name is on hover and in Findings.
const shortCol: Record<string, string> = {
  cores: "Cores", locks: "Locks", fcns: "FCNS", creditloss: "Credit loss", uptime: "Reloads",
};
import { Purpose } from "../components/Purpose";
import { ListFilters, useListFilters } from "../components/ListFilters";
import { Chips } from "../components/Chips";
import { SortTh, sortRows } from "../components/SortTh";
import { facetOpts, matchText, type RowFilters } from "../components/listFilter";

const stateRank: Record<string, number> = { fail: 0, warn: 1, unknown: 2, pass: 3 };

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
  const [f, set] = useListFilters("", { fabric: "", state: "" });
  const q = useQuery({ queryKey: ["switch-health"], queryFn: ({ signal }) => api<SwitchHealthResp>("/api/fabric/switch-health", signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="switch health" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  // Each filter's options count under the others: Fabric B shows B's switch states, a state the fabrics that have it.
  const filters: RowFilters<SwitchHealth> = {
    fabric: f.fabric && ((s) => s.Fabric === f.fabric),
    state: f.state && ((s) => s.State === f.state),
    q: f.q && ((s) => matchText(f.q, s.Switch, ...s.Checks.filter((c) => c.state !== "pass").map((c) => c.title))),
  };
  const keep = (s: SwitchHealth) => Object.values(filters).every((t) => !t || t(s));
  const stateN = new Map(facetOpts(d.Switches, filters, "state", (s) => s.State, { selected: f.state }).map((o) => [o.value, o.count ?? 0]));
  const shown = sortRows(d.Switches.filter(keep), f.sort, { sw: (s) => s.Switch, state: (s) => stateRank[s.State] ?? 9 });
  const cols = d.Switches.find((s) => s.Checks.length)?.Checks.map((c) => [c.name, c.title]) ?? [];
  const findings = shown.flatMap((s) => s.Checks.filter((c) => c.state === "fail" || c.state === "warn").map((c) => ({ s, c })))
    .sort((a, b) => (a.c.state === b.c.state ? 0 : a.c.state === "fail" ? -1 : 1));
  const total = d.Switches.length;
  // One "read 4 h ago" for the page when every switch was read in the same hour, not one per row.
  const ages = new Set(d.Switches.filter((s) => s.Checks.length).map((s) => readAgo(s.ReadAt)));
  const oneAge = ages.size === 1 ? [...ages][0] : "";
  return (
    <div className="fz">
      <div className="fz-head">
        <div><h1>Switch health<small>{d.Fail + d.Warn ? `${num(d.Fail + d.Warn)} of ${num(total)} switches need a look` : d.Pass === total ? `${num(total)} switches, all fine` : d.Pass ? `${num(d.Pass)} of ${num(total)} switches fine, ${num(d.Unread)} not read yet` : `${num(total)} switches, none read yet`}{oneAge ? `, ${oneAge}` : ""}</small></h1><Purpose /></div>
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
      {d.Errors?.length ? <p className="note warn">Some readings are missing: <ErrText list={d.Errors} /></p> : null}
      {!total && <section className="pn cg-empty"><p>No MDS switches yet. Add them in <Link to="/sources">Sources</Link>.</p></section>}
      {total > 0 && (
        <ListFilters f={f} set={set} className="solo" clear={["fabric", "state"]} placeholder="Switch or check" count={shown.length !== total ? `${num(shown.length)} of ${num(total)}` : undefined}>
          <Chips label="Fabric" value={f.fabric} onChange={(v) => set({ fabric: v })} options={facetOpts(d.Switches, filters, "fabric", (s) => s.Fabric, { label: (k) => `Fabric ${k}`, selected: f.fabric, byName: true })} />
          <Chips label="State" value={f.state} onChange={(v) => set({ state: v })} options={(["fail", "warn", "pass"] as const).filter((k) => stateN.has(k)).map((k) => ({ value: k, label: tagOf[k][1], count: stateN.get(k) }))} />
        </ListFilters>
      )}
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
          <div className="ph"><h2>All switches<span className="count">{num(d.Pass)} pass{d.Unread ? ` · ${num(d.Unread)} not read yet` : ""}</span></h2>
          </div>
          <div className="sh-wrap">
            <table className="cg-tbl sh-grid">
              <thead><tr><SortTh id="sw" sort={f.sort} onSort={(v) => set({ sort: v })}>Switch</SortTh>{cols.map(([n, t]) => <th key={n} className="sh-cell" title={n === "fcns" ? `${t}: the fabric name server (FCNS), which tells hosts where their storage is` : t}>{shortCol[n] ?? t}</th>)}</tr></thead>
              <tbody>
                {shown.map((s) => (
                  <tr key={s.Switch}>
                    <td><SwitchName s={s} />{(!oneAge || !s.Checks.length) && <span className="sub">{s.Checks.length ? readAgo(s.ReadAt) : s.Why ? `not read yet: ${s.Why}` : "not read yet"}</span>}</td>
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
