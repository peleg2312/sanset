import "./storage.css";
import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { bytes, num, qs, type AppRow } from "../api";
import { appsQ } from "../components/AppSelect";
import { FilterInput } from "../components/FilterInput";
import { Failed, Loading } from "../components/Status";

// Apps: showback per application. Apps come from Settings > Apps (rules and
// CSV tags); storage without a tag takes the app of the VMs that use it.

type Key = "app" | "owner" | "vms" | "slow" | "hosts" | "luns" | "groups" | "size" | "used" | "growth";

const val = (a: AppRow, k: Key): number | string =>
  k === "app" ? a.App.toLowerCase() : k === "owner" ? a.Owner.toLowerCase() : k === "vms" ? a.VMs : k === "slow" ? a.Slow ?? -1
    : k === "hosts" ? a.Hosts : k === "luns" ? a.LUNs : k === "groups" ? a.Groups : k === "used" ? a.Used ?? -1 : k === "growth" ? a.Growth ?? -Infinity : a.Bytes;

function Written({ a }: { a: AppRow }) {
  if (a.Used === null || !a.UsedOf) return <span className="muted">–</span>;
  const p = Math.round((a.Used / a.UsedOf) * 100);
  return (
    <span className="ap-w">
      <span className="dbar"><span className={`dfill ${p >= 90 ? "crit" : p >= 80 ? "warn" : ""}`} style={{ width: `${Math.min(100, p)}%` }} /></span>
      <span>{bytes(a.Used) || "0"} <span className="muted">{p}%</span></span>
    </span>
  );
}

export function AppsPage() {
  const [sp, setSp] = useSearchParams();
  const q = sp.get("q") ?? "";
  const [sk, setSk] = useState<Key>("size");
  const [desc, setDesc] = useState(true);
  const d = useQuery(appsQ);
  if (d.isPending) return <Loading what="applications" />;
  if (d.isError) return <Failed error={d.error} />;
  const s = d.data;
  const rows = s.Apps.filter((a) => !q || a.App.toLowerCase().includes(q.toLowerCase()) || a.Owner.toLowerCase().includes(q.toLowerCase()))
    .sort((a, b) => { const x = val(a, sk), y = val(b, sk); const c = x < y ? -1 : x > y ? 1 : 0; return desc ? -c : c; });
  const totalVMs = s.Apps.reduce((n, a) => n + a.VMs, 0) + s.None.VMs;
  const slow = s.Apps.reduce((n, a) => n + (a.Slow ?? 0), 0);
  const worst = [...s.Apps].sort((a, b) => (b.Slow ?? 0) - (a.Slow ?? 0))[0];
  const th = (k: Key, label: string, n = true) => {
    const on = sk === k;
    return (
      <th className={n ? "n" : undefined} aria-sort={on ? (desc ? "descending" : "ascending") : undefined}>
        <button type="button" className={on ? "on" : undefined} onClick={() => { if (on) setDesc(!desc); else { setSk(k); setDesc(k !== "app" && k !== "owner"); } }}>
          {label}<span className="sortmark" aria-hidden="true">{on ? (desc ? "↓" : "↑") : "↕"}</span>
        </button>
      </th>
    );
  };
  const line = (a: AppRow, none = false) => {
    const app = none ? "-" : a.App;
    return (
      <tr key={app} className={none ? "ap-none" : undefined}>
        <td>{none ? <b>No app</b> : <b>{a.App}</b>}<span className="sub">{none ? "no rule, tag or user with one" : a.Owner || "no owner team"}</span></td>
        <td className="n"><Link to={`/vms${qs({ app })}`}>{num(a.VMs)}</Link>{!none && a.VMs > a.Tagged && <span className="sub">{num(a.VMs - a.Tagged)} by cluster</span>}</td>
        <td className="n">{a.Slow === null ? <span className="muted">–</span> : a.Slow > 0 ? <Link className="crit" to={`/vms${qs({ app, slow: "1" })}`}>{num(a.Slow)}</Link> : <span className="muted">0</span>}</td>
        <td className="n">{num(a.Hosts)}</td>
        <td className="n"><Link to={`/luns${qs({ app })}`}>{num(a.LUNs)}</Link></td>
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
        <h1>Apps<small>{num(s.Apps.length)} application{s.Apps.length === 1 ? "" : "s"}</small></h1>
        <p className="note">From {num(s.Rules)} rule{s.Rules === 1 ? "" : "s"} and {num(s.Tags)} tag{s.Tags === 1 ? "" : "s"} in <Link to="/settings?tab=apps">Settings</Link>. Storage with no tag takes the app of the VMs that use it.</p>
      </div>
      {s.MetricsErr && <div className="err">Written space or slow VMs unavailable: {s.MetricsErr}</div>}
      {s.Apps.length === 0 ? (
        <section className="pn"><p className="empty">No apps yet. Add rules (VM name ^sap-prd- is SAP) or import a CSV in <Link to="/settings?tab=apps">Settings, Apps</Link>.</p></section>
      ) : (
        <>
          <p className="st-lead">
            {num(totalVMs - s.None.VMs)} of {num(totalVMs)} VMs have an app.
            <span className="note">
              {" "}{slow > 0 && worst ? <>{num(slow)}{s.SlowCapped ? "+" : ""} slow now, most in <Link to={`/vms${qs({ app: worst.App, slow: "1" })}`}>{worst.App}</Link>. </> : s.Apps.some((a) => a.Slow !== null) ? "No app has a slow VM now. " : ""}
              {bytes(s.Bytes - s.None.Bytes)} of {bytes(s.Bytes)} given storage is tagged.
            </span>
          </p>
          <section className="pn pb">
            <div className="st-bar" style={{ padding: "0 0 8px" }}>
              <FilterInput className="inp st-q" aria-label="App or owner" value={q} placeholder="Find app or owner" onCommit={(v) => setSp(v ? { q: v } : {}, { replace: true })} />
              <span className="note" style={{ fontSize: 12.5 }}>Given is device size; written is PowerMax allocated. A device shared by apps counts for the app most of its VMs have.</span>
            </div>
            <div className="scroll">
              <table className="ap-tbl">
                <thead><tr>{th("app", "App and owner", false)}{th("vms", "VMs")}{th("slow", "Slow now")}{th("hosts", "Hosts")}{th("luns", "LUNs")}{th("groups", "Groups")}{th("size", "Given")}{th("used", "Written")}{th("growth", "Last 30 days")}</tr></thead>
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
