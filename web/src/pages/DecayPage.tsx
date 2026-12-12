// Slowly getting worse (internal/api/decay.go, docs/decay.md): objects whose
// latency, busy %, pool growth, errors or path losses crept up over 5 weeks.
// Alerts and the hour-of-week anomaly catch sudden change; this page catches creep.
import "./storage.css";
import { Link } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, lists, enc, num, qs, fmtDate, type DecayReport, type DecayRow } from "../api";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { ArrayLink } from "../components/ArrayLink";
import { Chips } from "../components/Chips";
import { FilterInput } from "../components/FilterInput";
import { Spark } from "../components/Stats";
import { ErrText } from "../components/ErrText";
import { useUrlState } from "../components/urlState";
import { objectHref, poolHref } from "../links";

const LIMIT = 50;
const kindOrder = ["array", "sg", "fe_dir", "fe_port", "pool", "pflex", "ontap", "switch", "esx_cluster"];
const kindName: Record<string, string> = {
  array: "Arrays", sg: "Storage groups", fe_dir: "FE directors", fe_port: "FE ports", pool: "Pools",
  pflex: "PowerFlex", ontap: "ONTAP", switch: "Switches", esx_cluster: "ESXi clusters",
};

const fmt = (v: number) => (Math.abs(v) >= 100 ? num(Math.round(v)) : Math.abs(v) >= 10 ? v.toFixed(1) : v.toFixed(2));

// Where a row leads: the object's own page or list.
function Obj({ r }: { r: DecayRow }) {
  switch (r.Kind) {
    case "sg":
      return <><Link to={objectHref("sg", { array: r.System, sg: r.Object })}>{r.Object}</Link><small className="dc-sub"><ArrayLink name={r.System} /></small></>;
    case "fe_dir": case "fe_port": {
      const to = r.Kind === "fe_dir" ? objectHref("director", { array: r.System, director: r.Object }) : objectHref("pmax-port", { array: r.System, port: r.Object });
      return <>{to ? <Link to={to}>{r.Object}</Link> : r.Object}<small className="dc-sub"><ArrayLink name={r.System} tab="frontend" /></small></>;
    }
    case "pool": {
      // The pool's own page: a PowerMax SRP (array serial), an ONTAP aggregate, else a PowerFlex pool.
      const to = poolHref(/^\d{9,}$/.test(r.System) ? "powermax" : /^aggr/i.test(r.Object) ? "ontap" : "powerflex", r.System, r.Object);
      return <>{to ? <Link to={to}>{r.Object}</Link> : r.Object}<small className="dc-sub"><ArrayLink name={r.System} /></small></>;
    }
    case "switch":
      return <><Link to={`/fabric/${enc(r.Object)}`}>{r.Object}</Link><small className="dc-sub">fabric {r.System}</small></>;
    case "esx_cluster":
      return <><Link to={objectHref("cluster", { vc: r.System, cluster: r.Object })}>{r.Object}</Link><small className="dc-sub"><Link to={`/vms${qs({ vc: r.System, cluster: r.Object })}`} title="Its VMs in the list">{r.System}</Link></small></>;
  }
  return <ArrayLink name={r.System} />;
}

export function DecayPage() {
  const [{ kind, q, offset }, setUrl] = useUrlState({ kind: "", q: "", offset: 0 });
  const rq = useQuery<DecayReport>({
    queryKey: ["decay", kind, q, offset],
    queryFn: ({ signal }) => api<DecayReport>(`/api/decay${qs({ kind: kind || undefined, q: q || undefined, offset: offset || undefined, limit: LIMIT })}`, signal).then((d) => lists(d, "Rows", "Errors", "Weeks", "Measures")),
    placeholderData: keepPreviousData,
    refetchInterval: 15 * 60_000,
  });
  if (rq.isPending) return <Loading what="the 5-week comparison" />;
  if (rq.isError) return <Failed error={rq.error} onRetry={() => rq.refetch()} />;
  const d = rq.data;
  const kinds = d.Kinds ?? {};
  const all = Object.values(kinds).reduce((a, b) => a + b, 0);
  const checked = d.Measures.reduce((a, m) => a + m.Checked, 0);
  const weeks = d.Weeks.map((w) => fmtDate(w));
  const opts = kindOrder.filter((k) => kinds[k] || kind.split(",").includes(k)).map((k) => ({ value: k, label: kindName[k], count: kinds[k] ?? 0 }));
  return (
    <>
      <div className="st-head">
        <div><h1>Slowly getting worse<small>{all ? `${num(all)} found` : checked ? "nothing found" : "no history yet"}</small></h1><Purpose everySite /></div>
        <details className="fz-how">
          <summary>How this works</summary>
          <ul className="fz-expl">
            <li>Each object is compared with <b>itself</b>: this week against 4 weeks ago, and the 3 weeks between. A week is a 7-day window: p95 for latency and busy, the average for IOPS and I/O size, the count for errors.</li>
            <li>A row shows when the change is at least the minimum below <b>and</b> at least that many times the old value, and at least 2 of the 4 weekly steps went up. One bad week is not creep: the alerts and the off-normal list cover that.</li>
            <li>Ranked by how many times worse. <b>Steady</b>: up 3 or 4 weeks of 4. Storage groups and FE ports: only the top movers.</li>
            <li>Weeks end on {weeks.join(", ")}. Worked out once an hour.</li>
          </ul>
          <table className="fixed dc-th">
            <thead><tr><th>Object</th><th>Measure</th><th className="r">Min change</th><th className="r">Min ratio</th><th className="r">Compared</th></tr></thead>
            <tbody>{d.Measures.map((m) => (
              <tr key={m.ID}><td>{m.KindLabel}</td><td>{m.What}</td><td className="r">{fmt(m.MinAbs)} {m.Unit}</td><td className="r">×{m.MinRel}</td><td className="r">{num(m.Checked)}</td></tr>
            ))}</tbody>
          </table>
        </details>
      </div>
      {d.Errors.length ? <p className="note warn">Some numbers could not be read: <ErrText list={d.Errors} /></p> : null}
      {d.DefChanged?.length ? <p className="note" title={d.DefChanged.join("\n")}>{d.DefChanged.length} left out: their rise is a step from a new definition at an upgrade (<Link to="/defchanges">Definition changes</Link>).</p> : null}
      <div className="dc-filters">
        {opts.length > 1 && <Chips label="Kind" multi value={kind} options={opts} onChange={(v) => setUrl({ kind: v, offset: 0 })} />}
        <FilterInput className="inp dc-q" value={q} onCommit={(v) => setUrl({ q: v, offset: 0 })} placeholder="Filter by name" aria-label="Filter by name" />
      </div>
      <section className="pn" aria-label="Slowly getting worse">
        <div className="ph"><h2>Worse than 4 weeks ago<span className="count">{num(d.Total)}</span></h2><span className="note">worst first, against its own past</span></div>
        {d.Rows.length ? (
          <table className="fixed dc-tbl">
            <thead><tr>
              <th>What</th><th>Measure</th><th title="Oldest week on the left">5 weeks</th>
              <th className="r">4 weeks ago</th><th className="r">This week</th><th className="r" title="This week over 4 weeks ago">Worse</th><th title="Weeks of 4 that went up">Trend</th>
            </tr></thead>
            <tbody>{d.Rows.map((r) => {
              const tone = r.Ratio >= 2 ? "crit" : "warn";
              return (
                <tr key={`${r.Measure}|${r.System}|${r.Object}`}>
                  <td><span className="dc-kind">{r.KindLabel}</span><Obj r={r} /></td>
                  <td>{r.What}</td>
                  <td title={r.Points.map((p, i) => `${weeks[i] ?? ""}: ${p == null ? "no data" : `${fmt(p)} ${r.Unit}`}`).join("\n")}><Spark points={r.Points.map((p) => p ?? 0)} state={tone} w={90} h={24} /></td>
                  <td className="r">{fmt(r.Then)} <small>{r.Unit}</small></td>
                  <td className={`r ${tone}`}>{fmt(r.Now)} <small>{r.Unit}</small></td>
                  <td className="r"><span className={`tag ${tone}`}>×{r.Ratio.toFixed(1)}</span></td>
                  <td>{r.Steady ? <span title={`Up ${r.UpWeeks} of 4 weeks`}>steady</span> : <span className="muted">up {r.UpWeeks} of 4 weeks</span>}</td>
                </tr>
              );
            })}</tbody>
          </table>
        ) : <p className="empty">{all ? "No row matches the filter." : checked ? `Nothing got slowly worse: ${num(checked)} objects compared with 4 weeks ago.` : "No history to compare yet: this needs 5 weeks of numbers."}</p>}
        {d.Total > LIMIT && (
          <p className="note dc-pager">
            {num(offset + 1)}–{num(Math.min(offset + LIMIT, d.Total))} of {num(d.Total)}{" "}
            <button type="button" className="more" disabled={offset === 0} onClick={() => setUrl({ offset: Math.max(0, offset - LIMIT) })}>Previous</button>{" "}
            <button type="button" className="more" disabled={offset + LIMIT >= d.Total} onClick={() => setUrl({ offset: offset + LIMIT })}>Next</button>
          </p>
        )}
      </section>
    </>
  );
}
