import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { bytes, fmtDateTime, num } from "../format";
import { enc } from "../data/client";
import { arrayLabel } from "../data/perf";
import { dellCapQ, pflexStateQ, pmaxAlertsQ, sloComplianceQ, sloQ, type DellPool, type PmaxAlertsResp, type SLORow } from "../data/dell";
import { arrayLabel } from "../data/perf";
import { SortTh } from "./SortTh";
import { Chips } from "./Chips";
import { FilterInput } from "./FilterInput";

// PowerMax alerts, service levels, capacity in Dell terms and PowerFlex MDM/SDS/disk state
// (docs/powermax-alerts.md, docs/powermax-slo.md, docs/capacity.md "In Dell terms").
// Not read is said as "not read", never as 0 or fine.

const nr = <span className="note" title="Not sent by this source or release">not read</span>;
const b = (v?: number | null) => (v == null ? nr : bytes(v));
const ratio = (v?: number | null) => (v == null ? nr : `${v.toFixed(1)}:1`);
const pc = (v?: number | null) => (v == null ? nr : `${Math.round(v)}%`);
const ms = (v?: number | null) => (v == null ? "–" : v < 10 ? v.toFixed(2) : v.toFixed(1));
const lvlClass = (l: string) => (l === "crit" ? "crit" : l === "warn" ? "warn" : undefined);

/** Open alerts table, for the array page (one array) and Events (all arrays). */
export function PmaxAlertTable({ r, title = "Alerts from Unisphere", showArray }: { r: PmaxAlertsResp; title?: string; showArray?: boolean }) {
  return (
    <section className="pn fadein" aria-label={title}>
      <div className="ph">
        <h2>{title}<span className="count">{r.Read ? num(r.Total) : "not read"}</span></h2>
        <span className="note">open, not acknowledged{r.Open != null ? ` · ${num(r.Open)} open at the last hourly count` : ""}</span>
      </div>
      {r.Unread && r.Unread.length > 0 && <p className="note warn pad">Alert list not read from {r.Unread.join(", ")}{r.Note ? `: ${r.Note}` : ""}</p>}
      {r.Items.length === 0 ? (
        <p className="note pad">{!r.Read ? r.Note ?? "The alert list was not read: the state of directors, ports and drives is unknown." : "No open alerts."}</p>
      ) : (
        <div className="scroll">
          <table className="ev-tbl">
            <thead><tr><th>Severity</th>{showArray && <th>Array</th>}<th>About</th><th>What</th><th>Since</th></tr></thead>
            <tbody>
              {r.Items.map((a) => (
                <tr key={`${a.Instance}/${a.ID}`} title={`Alert ${a.ID} · ${a.Type || "type not sent"} · ${a.State || ""}`}>
                  <td className={lvlClass(a.Level)}>{a.Severity || "–"}</td>
                  {showArray && <td><Link to={`/arrays/${enc(a.Array)}`}>{arrayLabel(a.Array)}</Link></td>}
                  <td className={a.Object ? "mono" : undefined}>{a.Object ? <>{a.Object}{a.ObjectType && <span className="sub">{a.ObjectType}</span>}</> : a.ObjectType ? <span className="sub">{a.ObjectType === "Array" ? "the array" : a.ObjectType}</span> : "–"}</td>
                  <td>{a.Text}</td>
                  <td>{a.Created ? fmtDateTime(a.Created) : "–"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** Array page: open alerts of one PowerMax array. Hidden when none and read. */
export function PmaxAlerts({ array }: { array: string }) {
  const q = useQuery(pmaxAlertsQ(array));
  if (!q.data) return null;
  if (q.data.Read && q.data.Items.length === 0) return <p className="note pad">Unisphere alerts: none open for this array.</p>;
  return <PmaxAlertTable r={q.data} />;
}

function capRow(p: DellPool, name: string, pf: boolean) {
  return (
    <tr key={`${p.Array}/${p.Pool}`}>
      <td>{name}</td>
      <td className="r">{b(p.Usable)}</td>
      <td className="r">{b(p.Used)}</td>
      <td className="r">{pf ? b(p.Subscribed) : b(p.Allocated)}</td>
      <td className="r">{b(p.Subscribed)}</td>
      <td className={`r${p.OvercommitPct != null && p.OvercommitPct > 300 ? " warn" : ""}`}>{pc(p.OvercommitPct)}</td>
      <td className="r">{pf ? nr : ratio(p.DRR)}</td>
      <td className="r">{pf ? nr : pc(p.EffUsedPct)}</td>
      <td className="r">{pf ? nr : b(p.SnapUsed)}</td>
    </tr>
  );
}

/**
 * Capacity in Dell terms, per SRP or storage pool, plus the array total: usable, used, allocated,
 * subscribed, overcommit, data reduction, effective used and snapshot space.
 */
export function DellCapacity({ array }: { array?: string }) {
  const q = useQuery(dellCapQ(array));
  if (!q.data || (q.data.Pools.length === 0 && q.data.Totals.length === 0)) return null;
  const pf = q.data.Pools.length > 0 && q.data.Pools.every((p) => p.Platform === "powerflex");
  const rows = array ? q.data.Pools : q.data.Totals;
  return (
    <section className="pn fadein" aria-label="Capacity in Dell terms">
      <div className="ph">
        <h2>{array ? (pf ? "Storage pools in PowerFlex terms" : "SRPs in Unisphere terms") : "PowerMax and PowerFlex in Dell terms"}<span className="count">{num(rows.length)}</span></h2>
        <span className="note">{pf ? "Allocated = provisioned by volumes; PowerFlex data reduction and snapshot space are not read" : "Allocated = written by hosts; DRR = data reduction ratio"}</span>
      </div>
      <div className="scroll">
        <table className="ev-tbl">
          <thead><tr><th>{array ? (pf ? "Pool" : "SRP") : "Array or system"}</th><th className="r">Usable</th><th className="r">Used</th><th className="r">Allocated</th><th className="r">Subscribed</th>
            <th className="r" title="Subscribed as a share of usable">Overcommit</th><th className="r">DRR</th><th className="r" title="Effective used capacity, as Unisphere reports it">Effective used</th><th className="r">Snapshots</th></tr></thead>
          <tbody>
            {rows.map((p) => capRow(p, array ? p.Pool : p.Platform === "powerflex" ? `PowerFlex ${p.Array}` : arrayLabel(p.Array), p.Platform === "powerflex"))}
            {array && q.data.Totals.filter((t) => t.Array === array && q.data.Pools.length > 1).map((t) => capRow(t, "Whole array", t.Platform === "powerflex"))}
          </tbody>
        </table>
      </div>
      {q.data.Errors && q.data.Errors.length > 0 && <p className="note warn pad">Partly read: {q.data.Errors.join("; ")}</p>}
    </section>
  );
}

const sloStatus: Record<SLORow["Status"], string> = {
  over: "missing its level", within: "within", no_target: "no target (Optimized)", no_level: "no service level", no_latency: "no latency read",
};

/** Storage groups against their service level now: sortable, server-side paged. */
export function SloList({ array }: { array?: string }) {
  const [sort, setSort] = useState("");
  const [status, setStatus] = useState("over,no_level");
  const [text, setText] = useState("");
  const [offset, setOffset] = useState(0);
  const q = useQuery(sloQ({ array, status, q: text, sort, offset }));
  const d = q.data;
  const on = (s: string) => { setSort(s); setOffset(0); };
  return (
    <section className="pn fadein" aria-label="Service levels now">
      <div className="ph">
        <h2>Service levels now<span className="count">{d ? num(d.Total) : "…"}</span></h2>
        <span className="note">write response time, last 15 minutes, against the level's target{d?.Note ? ` · ${d.Note}` : ""}</span>
      </div>
      <div className="pad">
        <Chips label="Status" multi value={status} onChange={(v) => { setStatus(v); setOffset(0); }}
          options={(["over", "no_level", "within", "no_target", "no_latency"] as const).map((k) => ({ value: k, label: sloStatus[k], count: d?.Counts[k] ?? 0 }))} />
        <FilterInput value={text} onCommit={(v) => { setText(v); setOffset(0); }} placeholder="Storage group or owner" aria-label="Filter storage groups" />
      </div>
      {d && !d.Read && <p className="note warn pad">Service levels not read for any storage group.</p>}
      {d && d.Rows.length > 0 && (
        <div className="scroll">
          <table className="ev-tbl">
            <thead><tr>
              {!array && <SortTh id="array" sort={sort} onSort={on}>Array</SortTh>}
              <SortTh id="sg" sort={sort} onSort={on}>Storage group</SortTh>
              <SortTh id="level" sort={sort} onSort={on}>Level</SortTh>
              <th className="r">Target ms</th>
              <SortTh id="now" sort={sort} onSort={on} first="-" className="r">Now ms</SortTh>
              <SortTh id="ratio" sort={sort} onSort={on} first="-" className="r" title="Now divided by the target">x target</SortTh>
              <SortTh id="iops" sort={sort} onSort={on} first="-" className="r">IOPS</SortTh>
              <SortTh id="owner" sort={sort} onSort={on}>Owner</SortTh>
              <th>Status</th>
            </tr></thead>
            <tbody>
              {d.Rows.map((r) => (
                <tr key={`${r.Array}/${r.SG}`}>
                  {!array && <td>{r.Array}</td>}
                  <td><Link to={r.Link}>{r.SG}</Link></td>
                  <td>{r.Level || "none"}</td>
                  <td className="r">{ms(r.TargetMs)}</td>
                  <td className={`r${r.Status === "over" ? " crit" : ""}`}>{ms(r.NowMs)}</td>
                  <td className="r">{r.Ratio == null ? "–" : r.Ratio.toFixed(1)}</td>
                  <td className="r">{r.IOPS == null ? "–" : num(Math.round(r.IOPS))}</td>
                  <td>{r.Owner || "–"}</td>
                  <td className={r.Status === "over" ? "warn" : undefined}>{sloStatus[r.Status] ?? r.Status}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {d && d.Total > 50 && (
        <p className="note pad">
          {num(offset + 1)}–{num(Math.min(offset + 50, d.Total))} of {num(d.Total)}{" "}
          <button type="button" className="btn sm" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - 50))}>Previous</button>{" "}
          <button type="button" className="btn sm" disabled={offset + 50 >= d.Total} onClick={() => setOffset(offset + 50)}>Next</button>
        </p>
      )}
      {d && d.Rows.length === 0 && d.Read && <p className="note pad">No storage group in this view.</p>}
    </section>
  );
}

/** Share of 5-minute intervals within the service level, last 30 days, per level (and per owner). */
export function SloCompliance({ array }: { array: string }) {
  const q = useQuery(sloComplianceQ(array));
  const d = q.data;
  if (!d) return null;
  return (
    <section className="pn fadein" aria-label="Service level compliance, last 30 days">
      <div className="ph">
        <h2>Within service level, last {d.Days} days</h2>
        <span className="note">share of 5-minute intervals with write response time within the level{d.Note ? ` · ${d.Note}` : ""}</span>
      </div>
      {d.Levels.length === 0 ? <p className="note pad">{d.Errors?.length ? `Not read: ${d.Errors.join("; ")}` : "No storage group with a service level target."}</p> : (
        <div className="scroll">
          <table className="ev-tbl">
            <thead><tr><th>Level</th><th className="r">Within</th><th className="r">Groups</th></tr></thead>
            <tbody>
              {d.Levels.map((l) => (
                <tr key={l.Name}><td>{l.Name}</td><td className={`r${l.Pct < 95 ? " warn" : ""}`}>{l.Pct.toFixed(1)}%</td><td className="r">{num(l.Groups)}</td></tr>
              ))}
            </tbody>
          </table>
          {d.Owners.length > 0 && (
            <details className="pad"><summary>By owner ({num(d.Owners.length)})</summary>
              <table className="ev-tbl"><thead><tr><th>Owner</th><th>Level</th><th className="r">Within</th><th className="r">Groups</th></tr></thead>
                <tbody>{d.Owners.map((o) => <tr key={`${o.Name}/${o.Level}`}><td>{o.Name}</td><td>{o.Level}</td><td className={`r${o.Pct < 95 ? " warn" : ""}`}>{o.Pct.toFixed(1)}%</td><td className="r">{num(o.Groups)}</td></tr>)}</tbody>
              </table>
            </details>
          )}
          {d.Worst.length > 0 && <p className="note pad">Least often within: {d.Worst.slice(0, 5).map((w) => `${w.Name.split("/").pop()} ${w.Pct.toFixed(0)}%`).join(", ")}</p>}
        </div>
      )}
    </section>
  );
}

/** PowerFlex: MDM cluster, SDSs in maintenance and disks with errors. */
export function PflexState({ system }: { system: string }) {
  const q = useQuery(pflexStateQ(system));
  const d = q.data;
  if (!d) return null;
  if (!d.Read) return <p className="note pad">MDM cluster, SDS maintenance and disk error states: not read yet (snapshot built before they were collected).</p>;
  const mdm = d.MDM ?? [];
  const maint = (d.SDS ?? []).filter((s) => s.Maintenance && !/^nomaintenance$/i.test(s.Maintenance));
  const noMaint = (d.SDS ?? []).length > 0 && (d.SDS ?? []).every((s) => !s.Maintenance);
  const allDisks = d.Disks ?? [];
  // Same words as powerflex.DeviceErrorBad: anything but no error / normal is an error.
  const disks = allDisks.filter((x) => !!x.ErrorState && !/^(noerror|none|normal)$/i.test(x.ErrorState.trim()));
  return (
    <section className="pn fadein" aria-label="MDM cluster and storage server state">
      <div className="ph"><h2>MDM cluster and storage servers</h2></div>
      <div className="pad">
        {mdm.length === 0 ? <p className="note">MDM cluster state: not read.</p> : mdm.map((m) => (
          <p key={m.System} className={/degraded|notclustered|fail/i.test(m.State) ? "note warn" : "note"}>
            MDM cluster <b>{m.State || "state not read"}</b>{m.Mode ? ` · ${m.Mode}` : ""}{m.GoodNodes != null ? ` · ${m.GoodNodes} good nodes` : ""}{m.GoodReplicas != null ? ` · ${m.GoodReplicas} good replicas` : ""}{m.Versions ? ` · ${m.Versions}` : ""}
          </p>
        ))}
        <p className="note">
          SDS maintenance: {noMaint ? "not read" : maint.length === 0 ? "none in maintenance" : ""}
          {maint.map((s, i) => <span key={s.ID}>{i > 0 && ", "}<Link to={`/arrays/${enc(system)}?platform=powerflex&tab=frontend&q=${enc(s.Name)}`}>{s.Name}</Link> ({s.Maintenance})</span>)}
        </p>
        <p className="note">Disks with errors: {allDisks.length === 0 ? "not read" : disks.length === 0 ? "none" : disks.map((x) => `${x.Name || x.ID} on ${x.SDS} (${x.ErrorState})`).join(", ")}</p>
      </div>
    </section>
  );
}
