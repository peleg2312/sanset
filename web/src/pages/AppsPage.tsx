import "./storage.css";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { bytes, num, qs, type AppRow } from "../api";
import { appsQ } from "../components/AppSelect";
import { FilterInput } from "../components/FilterInput";
import { Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";

// Apps: showback per application. Apps come from Settings > Apps (rules and
// CSV tags); storage without a tag takes the app of the VMs that use it.

type Key = "app" | "owner" | "vms" | "slow" | "hosts" | "luns" | "groups" | "size" | "used" | "growth";

const val = (a: AppRow, k: Key): number | string =>
  k === "app" ? a.App.toLowerCase() : k === "owner" ? a.Owner.toLowerCase() : k === "vms" ? a.VMs : k === "slow" ? a.Slow ?? -1
    : k === "hosts" ? a.Hosts : k === "luns" ? a.LUNs : k === "groups" ? a.Groups : k === "used" ? a.Used ?? -1 : k === "growth" ? a.Growth ?? -Infinity : a.Bytes;

function Written({ a }: { a: AppRow }) {
  if (a.Used === null || !a.UsedOf) return <span className="muted">–</span>;
  const p = Math.round((a.Used / a.UsedOf) * 100);
  // No bar: at laptop width it pushed the table into a side scroll. The % carries the colour only when high.
  return <span title={`${p}% of ${bytes(a.UsedOf)} given`}>{bytes(a.Used) || "0"} <span className={p >= 90 ? "crit" : p >= 80 ? "warn" : "muted"}>{p}%</span></span>;
}

export function AppsPage() {
  const [sp, setSp] = useSearchParams();
  const q = sp.get("q") ?? "";
  // Sort lives in the URL (?sort=-size), so Back and a shared link keep it.
  const sort = sp.get("sort") ?? "-size";
  const sk = sort.replace(/^-/, "") as Key;
  const desc = sort.startsWith("-");
  const setSort = (k: Key, d: boolean) => { const n = new URLSearchParams(sp); n.set("sort", `${d ? "-" : ""}${k}`); setSp(n, { replace: true }); };
  const d = useQuery(appsQ);
  if (d.isPending) return <Loading what="applications" />;
  if (d.isError) return <Failed error={d.error} />;
  const s = d.data;
  const rows = s.Apps.filter((a) => !q || a.App.toLowerCase().includes(q.toLowerCase()) || a.Owner.toLowerCase().includes(q.toLowerCase()))
    .sort((a, b) => { const x = val(a, sk), y = val(b, sk); const c = x < y ? -1 : x > y ? 1 : 0; return desc ? -c : c; });
  const totalVMs = s.Apps.reduce((n, a) => n + a.VMs, 0) + s.None.VMs;
  // Slow VMs of every app plus those with no app, so the strip matches the table's column.
  const slow = s.Apps.reduce((n, a) => n + (a.Slow ?? 0), 0) + (s.None.Slow ?? 0);
  const worst = [...s.Apps].sort((a, b) => (b.Slow ?? 0) - (a.Slow ?? 0))[0];
  const th = (k: Key, label: string, n = true, tip?: string) => {
    const on = sk === k;
    return (
      <th className={n ? "n" : undefined} aria-sort={on ? (desc ? "descending" : "ascending") : undefined} title={tip}>
        <button type="button" className={on ? "on" : undefined} onClick={() => (on ? setSort(k, !desc) : setSort(k, k !== "app" && k !== "owner"))}>
          {label}<span className="sortmark" aria-hidden="true">{on ? (desc ? "↓" : "↑") : "↕"}</span>
        </button>
      </th>
    );
  };
  const line = (a: AppRow, none = false) => {
    const app = none ? "-" : a.App;
    return (
      <tr key={app} className={none ? "ap-none" : undefined}>
        <td>
          {/* The name opens the app's VMs (its LUNs when it has no VMs, like OpenShift): one click to the list. */}
          <Link to={a.VMs > 0 ? `/vms${qs({ app })}` : `/luns${qs({ app })}`} title={`Show the ${a.VMs > 0 ? "VMs" : "LUNs"}${none ? " with no app" : ` of ${a.App}`}`}><b>{none ? "No app" : a.App}</b></Link>
          <span className="sub">{none ? "no rule, tag or user with one" : a.Owner || "no owner team"}</span></td>
        <td className="n">{a.VMs ? <Link to={`/vms${qs({ app })}`}>{num(a.VMs)}</Link> : <span className="muted">0</span>}{!none && a.VMs > a.Tagged && <span className="sub" title="Got the app from their cluster, not their name or tag">{a.Tagged ? `${num(a.VMs - a.Tagged)} via cluster` : "all via cluster"}</span>}</td>
        <td className="n">{a.Slow === null ? <span className="muted">–</span> : a.Slow > 0 ? <Link to={`/vms${qs({ app, slow: "1" })}`} style={{ color: "var(--critical)", fontWeight: 600 }} title={`Show the slow VMs${none ? " with no app" : ` of ${a.App}`}`}>{num(a.Slow)}</Link> : <span className="muted">0</span>}</td>
        <td className="n">{a.Hosts ? num(a.Hosts) : <span className="muted">0</span>}</td>
        <td className="n">{a.LUNs ? <Link to={`/luns${qs({ app })}`}>{num(a.LUNs)}</Link> : <span className="muted">0</span>}</td>
        <td className="n">{a.Groups ? <Link to={`/capacity${qs({ view: "groups", app })}`}>{num(a.Groups)}</Link> : <span className="muted">0</span>}</td>
        <td className="n">{bytes(a.Bytes) || "0"}</td>
        <td className="n"><Written a={a} /></td>
        <td className="n">{a.Growth === null ? <span className="muted">–</span> : Math.abs(a.Growth) < 2 ** 30 ? <span className="muted">flat</span> : `${a.Growth > 0 ? "+" : "−"}${bytes(Math.abs(a.Growth))}`}</td>
      </tr>
    );
  };
  return (
    <>
      <div className="st-head">
        <div><h1>Apps<small>{num(s.Apps.length)} application{s.Apps.length === 1 ? "" : "s"}</small></h1><Purpose /></div>
        <p className="note" title="Storage with no tag takes the app of the VMs that use it.">From {num(s.Rules)} rule{s.Rules === 1 ? "" : "s"} and {num(s.Tags)} tag{s.Tags === 1 ? "" : "s"} in <Link to="/settings?tab=apps">Settings</Link>.</p>
      </div>
      {s.MetricsErr && <div className="err">Written space or slow VMs unavailable: {s.MetricsErr}</div>}
      {s.Apps.length === 0 ? (
        <section className="pn"><p className="empty">No apps yet. Add a rule (VM name ^sap-prd- is SAP) or a CSV in <Link to="/settings?tab=apps">Settings, Apps</Link>.</p></section>
      ) : (
        <>
          {/* Same stat strip as Reclaim: coverage, slow now, tagged storage; each one click to its list. */}
          <div className="st-kpis">
            <Link className="kpi" to={`/vms${qs({ app: "-" })}`} title="Show the VMs with no app">
              <b>{totalVMs ? `${Math.round(((totalVMs - s.None.VMs) / totalVMs) * 100)}%` : "–"}</b>
              <div><span>VMs with an app</span><small>{num(s.None.VMs)} of {num(totalVMs)} have none</small></div>
            </Link>
            {slow > 0 ? (
              <Link className="kpi" to={`/vms${qs({ slow: "1" })}`} title="Show the slow VMs">
                <b className="crit">{num(slow)}{s.SlowCapped ? "+" : ""}</b>
                <div><span>VMs slow now</span><small>{worst?.Slow ? `most in ${worst.App} (${num(worst.Slow)})` : "none in an app"}</small></div>
              </Link>
            ) : (
              <div className="kpi"><b>{s.Apps.some((a) => a.Slow !== null) ? "0" : "–"}</b><div><span>VMs slow now</span><small>{s.Apps.some((a) => a.Slow !== null) ? "no app has one" : "no latency numbers"}</small></div></div>
            )}
            <div className="kpi">
              <b>{bytes(s.Bytes - s.None.Bytes) || "0"}</b>
              <div><span>Storage with an app</span><small>of {bytes(s.Bytes) || "0"} given</small></div>
            </div>
          </div>
          <section className="pn">
            <div className="ph">
              <h2>Applications{q && <span className="count">{num(rows.length)} of {num(s.Apps.length)}</span>}</h2>
              <div className="tools">
                <FilterInput className="inp sm" style={{ width: 220 }} type="search" aria-label="App or owner" value={q} placeholder="Find app or owner" onCommit={(v) => { const n = new URLSearchParams(sp); if (v) n.set("q", v); else n.delete("q"); setSp(n, { replace: true }); }} />
              </div>
            </div>
            <div className="scroll">
              <table className="ap-tbl">
                <thead><tr>{th("app", "App and owner", false)}{th("vms", "VMs")}{th("slow", "Slow now")}{th("hosts", "Hosts")}{th("luns", "LUNs")}{th("groups", "Groups")}{th("size", "Given", true, "LUN size. A LUN shared by apps counts for the app most of its VMs have.")}{th("used", "Written", true, "PowerMax allocated, and % of given")}{th("growth", "30 days", true, "Change in written space over the last 30 days")}</tr></thead>
                <tbody>
                  {rows.map((a) => line(a))}
                  {!q && (s.None.VMs > 0 || s.None.LUNs > 0) && line(s.None, true)}
                </tbody>
              </table>
              {rows.length === 0 && <div className="empty">No app matches.</div>}
            </div>
          </section>
        </>
      )}
    </>
  );
}
