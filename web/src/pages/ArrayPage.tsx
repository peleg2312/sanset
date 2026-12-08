import "./storage.css";
import { useMemo, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  api, arrayHealthKind, arrayHref, arrayLabel, arrayPlatformName, bytes, enc, fmtTime, iopsShort, latState, ms, num, qs, ratio,
  type ArrayPageResp, type ArrayPlatform, type ArrayRow, type ArraysResp, type ArrayUnit, type ReplItem,
} from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { HealthBadge } from "../components/HealthBadge";
import { PathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";

// Front-end director % busy that is a warning and a problem (server: lim().DirBusyWarn / DirBusyBad defaults).
const BUSY_WARN = 50, BUSY_BAD = 70;

const busyTone = (v: number | null | undefined) => (v == null ? "" : v >= BUSY_BAD ? "crit" : v >= BUSY_WARN ? "warn" : "");
const pct = (v: number | null | undefined) => (v == null ? "–" : `${Math.round(v)}%`);
const usedShare = (r: { Used: number; Total: number }) => (r.Total > 0 ? r.Used / r.Total : null);
const days = (d: number | null | undefined) => (d == null ? "–" : d < 1 ? "<1 day" : `${num(Math.round(d))} days`);
const daysTone = (d: number | null | undefined) => (d == null ? "" : d < 30 ? "crit" : d < 90 ? "warn" : "");
const healthTone: Record<string, string> = { good: "ok", fair: "warn", poor: "crit" };

/** What an array's groups are called on its platform. */
const unitWord: Record<ArrayPlatform, [string, string]> = { powermax: ["storage group", "Storage groups"], powerflex: ["volume", "Volumes"], ontap: ["volume", "Volumes"] };
const sOf = (n: number, w: string) => `${num(n)} ${w}${n === 1 ? "" : "s"}`;
const title = (a: { Platform: ArrayPlatform; Name: string }) => (a.Platform === "powermax" ? arrayLabel(a.Name) : a.Name);

/** Used share with a thin bar; red past 95 %, amber past 85 %. */
function UsedBar({ used, total }: { used: number; total: number }) {
  if (!(total > 0)) return <span className="muted">–</span>;
  const s = used / total;
  const tone = s >= 0.95 ? "crit" : s >= 0.85 ? "warn" : "";
  return (
    <span className="ar-used" title={`${bytes(used)} of ${bytes(total)}`}>
      <span className={`ar-bar ${tone}`}><i style={{ width: `${Math.min(100, s * 100)}%` }} /></span>
      <b className={tone}>{Math.round(s * 100)}%</b><span className="sub">of {bytes(total)}</span>
    </span>
  );
}

/** Latency now and against its normal. */
function Lat({ now, normal }: { now: number | null; normal: number | null }) {
  if (now == null) return <span className="muted">–</span>;
  const st = latState(now, normal);
  return (
    <>
      <b className={st === "crit" ? "crit" : st === "warn" ? "warn" : undefined}>{ms(now)}</b>
      {normal != null && normal > 0 && <span className="sub">{ratio(now / Math.max(normal, 0.5))} normal {ms(normal)}</span>}
    </>
  );
}

// ArrayList: every array, PowerFlex system and NetApp cluster in one table, worst first.
export function ArrayList() {
  const [{ platform, q }, set] = useUrlState({ platform: "", q: "" });
  const lq = useQuery({ queryKey: ["arrays"], queryFn: ({ signal }) => api<ArraysResp>("/api/arrays", signal), refetchInterval: 60_000 });
  const rows = useMemo(() => {
    const t = q.trim().toLowerCase();
    return (lq.data?.Arrays ?? []).filter((a) => (!platform || a.Platform === platform) && (!t || `${a.Name} ${a.Label} ${arrayLabel(a.Name)}`.toLowerCase().includes(t)));
  }, [lq.data, platform, q]);
  const counts = lq.data?.Counts ?? {};
  const bad = (lq.data?.Arrays ?? []).filter((a) => a.Color === "poor" || a.Slow > 0).length;
  return (
    <div className="ar">
      <div className="st-head">
        <div>
          <h1>Arrays<small>{lq.data ? `${num(lq.data.Total)}${bad ? `, ${num(bad)} to look at` : ""}` : ""}</small></h1>
          <Purpose text="Every PowerMax array, PowerFlex system and NetApp cluster, worst first. Open one for its groups, capacity, front end, replication and hosts." />
        </div>
      </div>
      <StaleNote types={["unisphere", "powerflex"]} />
      <section className="pn">
        <div className="st-bar">
          <select className="sel" aria-label="Platform" value={platform} onChange={(e) => set({ platform: e.target.value })}>
            <option value="">All platforms</option>
            {(["powermax", "powerflex", "ontap"] as ArrayPlatform[]).map((p) => <option key={p} value={p}>{arrayPlatformName[p]} ({num(counts[p] ?? 0)})</option>)}
          </select>
          <input className="inp st-q" type="search" placeholder="Name or serial" aria-label="Find an array" value={q} onChange={(e) => set({ q: e.target.value })} />
          {lq.data && <span className="note st-push">as of {fmtTime(lq.data.At)}</span>}
        </div>
        {lq.isPending ? <Loading what="arrays" /> : lq.isError ? <Failed error={lq.error} onRetry={() => lq.refetch()} /> : (
          <div className="scroll">
            <table className="st-tbl st-1l ar-list">
              <thead>
                <tr>
                  <th>Array</th><th>Health</th><th>Capacity used</th><th className="n">Full in</th><th className="n">IOPS</th>
                  <th className="n" title="Storage groups or volumes slow now (write latency over the limit and its normal)">Slow now</th>
                  <th className="n">Worst latency</th><th className="n" title="Busiest front-end director, last 15 minutes (PowerMax)">FE busy</th>
                  <th className="n">LUNs</th><th className="n">Hosts</th><th className="n">Replication</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((a) => <ArrayListRow key={`${a.Platform}/${a.Name}`} a={a} />)}
                {rows.length === 0 && <tr><td colSpan={11} className="note">No array matches.</td></tr>}
              </tbody>
            </table>
          </div>
        )}
        {(lq.data?.Errors ?? []).length > 0 && <div className="st-foot"><span className="warn">Partly read: {lq.data!.Errors.join("; ")}</span></div>}
      </section>
    </div>
  );
}

function ArrayListRow({ a }: { a: ArrayRow }) {
  const href = arrayHref(a.Name);
  const word = unitWord[a.Platform][0];
  return (
    <tr className={a.Color === "poor" ? "ar-hot" : undefined}>
      <td>
        <Link to={href} className="ar-name">{title(a)}</Link>
        <span className="sub">{arrayPlatformName[a.Platform]}{a.Platform === "powermax" ? ` ${a.Name}` : ""}</span>
      </td>
      <td>{a.Score != null ? <Link className={`tag ${healthTone[a.Color ?? ""] ?? "info"}`} to={`/health?kind=${arrayHealthKind[a.Platform]}&q=${enc(a.Name)}&open=${enc(a.Name)}`} title={a.Top || "No open issue"}>{a.Score}{a.Uncertain ? "?" : ""}</Link> : <span className="muted" title="Health score not computed yet">–</span>}</td>
      <td><UsedBar used={a.Used} total={a.Total} /></td>
      <td className={`n ${daysTone(a.DaysLeft)}`} title={a.SoonestPool ? `Pool ${a.SoonestPool}` : undefined}>{days(a.DaysLeft)}</td>
      <td className="n">{a.IOPS != null ? iopsShort(a.IOPS) : "–"}</td>
      <td className="n">{a.Measured ? <Link to={arrayHref(a.Name, "groups")} className={a.Slow ? "crit" : "muted"}>{a.Slow ? num(a.Slow) : "none"}</Link> : <span className="muted">–</span>}
        <span className="sub">{a.Measured ? `of ${sOf(a.Measured, word)}` : ""}</span></td>
      <td className="n">{a.WorstNow != null ? <Lat now={a.WorstNow} normal={a.WorstNormal} /> : <span className="muted">–</span>}</td>
      <td className={`n ${busyTone(a.Busy)}`}>{a.Busy != null ? <Link to={arrayHref(a.Name, "frontend")} className={busyTone(a.Busy) || undefined}>{pct(a.Busy)}</Link> : <span className="muted">–</span>}</td>
      <td className="n">{a.LUNs ? num(a.LUNs) : <span className="muted">–</span>}</td>
      <td className="n">{a.Hosts ? num(a.Hosts) : <span className="muted">–</span>}</td>
      <td className="n">{a.ReplCrit + a.ReplWarn > 0
        ? <Link to={arrayHref(a.Name, "replication")} className={a.ReplCrit ? "crit" : "warn"}>{num(a.ReplCrit + a.ReplWarn)} of {num(a.Repl)}</Link>
        : a.Repl ? <span className="muted">{num(a.Repl)} ok</span> : <span className="muted">–</span>}</td>
    </tr>
  );
}

/** Tabs keyboard (WAI-ARIA): arrow keys, Home and End pick a tab. */
function tabKeys(keys: string[], cur: string, go: (k: string) => void) {
  return (e: KeyboardEvent) => {
    const i = keys.indexOf(cur), n = keys.length;
    const j = e.key === "ArrowRight" ? (i + 1) % n : e.key === "ArrowLeft" ? (i - 1 + n) % n : e.key === "Home" ? 0 : e.key === "End" ? n - 1 : -1;
    if (j < 0 || j === i) return;
    e.preventDefault();
    go(keys[j]);
    requestAnimationFrame(() => document.getElementById(`ar-tab-${keys[j]}`)?.focus());
  };
}

/** One header KPI; with go it is a button that opens its tab. */
function Kpi({ v, label, tone = "", go, on, title }: { v: ReactNode; label: ReactNode; tone?: string; go?: () => void; on?: boolean; title?: string }) {
  const body = <><b>{v}</b><div><span>{label}</span></div></>;
  return go
    ? <button type="button" className={`kpi ${tone}`} aria-pressed={on} onClick={go} title={title}>{body}</button>
    : <div className={`kpi ${tone}`} title={title}>{body}</div>;
}

const UNITS_SHOWN = 50;

// ArrayPage: everything about one array. Header KPIs, then tabs: storage groups (or volumes),
// capacity, front end (with the MDS port each FE port logs in to), replication, hosts and changes.
export function ArrayPage() {
  const { name = "" } = useParams();
  const q = useQuery({ queryKey: ["array", name], queryFn: ({ signal }) => api<ArrayPageResp>(`/api/arrays/${enc(name)}`, signal), refetchInterval: 60_000 });
  const [{ tab }, set] = useUrlState({ tab: "groups" });
  const [allUnits, setAllUnits] = useState(false);
  if (q.isPending) return <Loading what={arrayLabel(name)} />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const pm = d.Platform === "powermax", pf = d.Platform === "powerflex";
  const [uw, Uw] = unitWord[d.Platform];
  const tabs: [string, string][] = [["groups", Uw], ["capacity", "Capacity"], ["frontend", pf ? "Storage servers" : "Front end"],
    ...(pf ? [] : [["replication", "Replication"]] as [string, string][]), ["hosts", "Hosts"], ...(pm ? [["changes", "Changes"]] as [string, string][] : [])];
  const cur = tabs.some(([k]) => k === tab) ? tab : "groups";
  const go = (k: string) => set({ tab: k });
  const share = usedShare(d);
  const soon = d.PoolList.filter((p) => p.DaysLeft != null && p.DaysLeft < 90).length;
  const feBad = pm ? d.Directors.filter((x) => (x.Busy ?? 0) >= BUSY_WARN).length : pf ? d.FEPorts.filter((p) => p.State && !/normal|connected/i.test(p.State)).length : 0;
  const counts: Record<string, number> = { groups: d.Slow, capacity: soon, frontend: feBad, replication: d.ReplCrit + d.ReplWarn };
  const units = allUnits ? d.Units : d.Units.slice(0, UNITS_SHOWN);
  return (
    <div className="ar">
      <Link className="ar-back" to="/arrays">‹ Arrays</Link>
      <div className="ar-head">
        <h1>{title(d)}</h1>
        <span className="tag info">{arrayPlatformName[d.Platform]}</span>
        <HealthBadge kind={arrayHealthKind[d.Platform]} name={d.Name} />
        <span className="note">{pm ? `serial ${d.Name}` : ""}{d.Source && d.Source !== "harvest" ? `${pm ? " · " : ""}from ${d.Source}` : ""}</span>
        <div className="ar-acts">
          <Link className="btn sm" to={`/luns${qs({ array: d.Name })}`}>LUNs</Link>
          <Link className="btn sm" to={`/heatmap${qs({ array: d.Name })}`}>Heatmap</Link>
        </div>
        <Purpose text={`Its ${Uw.toLowerCase()}, capacity, ${pf ? "storage servers" : "front end"}${pf ? "" : ", replication"} and the hosts that use it.`} />
      </div>
      <StaleNote types={pm ? ["unisphere"] : pf ? ["powerflex"] : []} arrays={pm ? [d.Name] : undefined} systems={pf ? [d.Name] : undefined} />
      <div className="st-kpis ar-kpis">
        <Kpi v={share == null ? "–" : `${Math.round(share * 100)}%`} label={share == null ? "capacity used" : `used of ${bytes(d.Total)}`} tone={share != null && share >= 0.95 ? "crit" : share != null && share >= 0.85 ? "warn" : ""}
          go={() => go("capacity")} on={cur === "capacity"} />
        <Kpi v={days(d.DaysLeft)} label={d.SoonestPool ? `to full (${d.SoonestPool})` : "to full"} tone={daysTone(d.DaysLeft)} go={() => go("capacity")} on={false}
          title={d.DaysLeft == null ? "No pool is growing, or under 7 days of history" : undefined} />
        <Kpi v={d.IOPS != null ? iopsShort(d.IOPS) : "–"} label="IOPS now" title="Sum over its groups or volumes, last 15 minutes" />
        <Kpi v={d.WorstNow != null ? ms(d.WorstNow) : "–"} label={d.WorstNow != null ? (d.WorstNormal ? `worst, ${ratio(d.WorstNow / Math.max(d.WorstNormal, 0.5))} normal` : "worst write latency") : "worst write latency"}
          tone={latState(d.WorstNow, d.WorstNormal) === "crit" ? "crit" : latState(d.WorstNow, d.WorstNormal) === "warn" ? "warn" : ""} title={d.Worst ? `${uw} ${d.Worst}` : undefined} go={() => go("groups")} on={false} />
        <Kpi v={d.Measured ? num(d.Slow) : "–"} label={`slow ${uw}s`} tone={d.Slow ? "crit" : ""} go={() => go("groups")} on={cur === "groups"} />
        {pm ? <Kpi v={pct(d.Busy)} label={d.Queue != null ? `FE busy, queue ${pct(d.Queue)}` : "FE busy"} tone={busyTone(d.Busy)} go={() => go("frontend")} on={cur === "frontend"} title="Busiest front-end director, last 15 minutes" />
          : <Kpi v={num(d.Ports)} label={pf ? "storage servers" : "FC LIFs"} tone={feBad ? "warn" : ""} go={() => go("frontend")} on={cur === "frontend"} />}
      </div>

      <section className="pn ar-tabs" aria-label={`About ${title(d)}`}>
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label={`About ${title(d)}`} onKeyDown={tabKeys(tabs.map(([k]) => k), cur, go)}>
            {tabs.map(([k, label]) => (
              <button key={k} id={`ar-tab-${k}`} role="tab" type="button" aria-selected={cur === k} aria-controls="ar-panel" tabIndex={cur === k ? 0 : -1} onClick={() => go(k)}>
                {label}{counts[k] ? <small className="warn">{num(counts[k])}</small> : null}
              </button>
            ))}
          </div>
        </div>
        <div id="ar-panel" role="tabpanel" aria-labelledby={`ar-tab-${cur}`} className="fadein" key={cur}>
          {cur === "groups" && <UnitsTab d={d} units={units} all={allUnits} more={() => setAllUnits(true)} />}
          {cur === "capacity" && <CapacityTab d={d} />}
          {cur === "frontend" && <FrontEndTab d={d} />}
          {cur === "replication" && <ReplTab d={d} />}
          {cur === "hosts" && <HostsTab d={d} />}
          {cur === "changes" && <div className="ar-chg"><PathChanges related={`array:${d.Name}`} what={title(d)} /></div>}
        </div>
      </section>
      {d.Errors.length > 0 && <p className="note warn">Partly read: {d.Errors.join("; ")}</p>}
    </div>
  );
}

function unitLink(d: ArrayPageResp, u: ArrayUnit): string {
  if (d.Platform === "powermax") return `/luns${qs({ group: `${d.Name}/${u.ID}` })}`;
  return `/luns${qs({ array: d.Name, q: d.Platform === "ontap" ? u.ID.split("/").pop() : u.ID })}`;
}

function UnitsTab({ d, units, all, more }: { d: ArrayPageResp; units: ArrayUnit[]; all: boolean; more: () => void }) {
  const [uw, Uw] = unitWord[d.Platform];
  if (d.UnitsTotal === 0) return <div className="pb note">No {uw}s known on this {d.Platform === "powermax" ? "array" : "system"}.</div>;
  // A system the metrics know and the topology does not (NetApp without Harvest's labels): latency only.
  const inv = d.Units.some((u) => u.Bytes || u.Hosts || u.Pool);
  const pool = !inv ? "" : d.Platform === "powerflex" ? "Pool" : d.Platform === "ontap" ? "Aggregate" : "";
  const lunCol = inv && d.Platform !== "powerflex";
  return (
    <>
      {!inv && <div className="pb note">Not in the topology yet (its LUN and volume inventory was not read): latency and IOPS from the metrics only.</div>}
      <div className="scroll">
        <table className="st-tbl st-1l ar-units">
          <thead>
            <tr>
              <th>{Uw.replace(/s$/, "")}</th>{pool && <th>{pool}</th>}
              {lunCol && <th className="n">LUNs</th>}
              {inv && <><th className="n">Size</th><th className="n">Hosts</th></>}<th className="n">Write latency now</th><th className="n">IOPS</th><th />
            </tr>
          </thead>
          <tbody>
            {units.map((u) => (
              <tr key={u.ID} className={u.Slow ? "ar-hot" : undefined}>
                <td className="mono" title={u.ID}>{u.ID}{u.Slow && <span className="tag crit ar-tag">slow</span>}</td>
                {pool && <td>{u.Pool || <span className="muted">–</span>}</td>}
                {lunCol && <td className="n">{u.Volumes ? num(u.Volumes) : <span className="muted">–</span>}</td>}
                {inv && <><td className="n">{bytes(u.Bytes) || <span className="muted">–</span>}</td>
                <td className="n">{u.Hosts ? num(u.Hosts) : <span className="muted">–</span>}</td></>}
                <td className="n"><Lat now={u.Now} normal={u.Normal} /></td>
                <td className="n">{u.IOPS != null ? iopsShort(u.IOPS) : "–"}</td>
                <td className="n"><Link className="more" to={unitLink(d, u)}>LUNs</Link></td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="st-foot">
        <span>{num(units.length)} of {num(d.UnitsTotal)} {uw}s, slow first, then furthest from normal{d.Units.some((u) => u.Normal != null) ? "" : "; no 4-week normal yet, so slow means over the latency limit"}</span>
        {!all && d.Units.length > units.length && <button type="button" className="btn xs" onClick={more}>Show {num(d.Units.length)}</button>}
      </div>
    </>
  );
}

function CapacityTab({ d }: { d: ArrayPageResp }) {
  if (d.PoolList.length === 0) return <div className="pb note">No pool capacity read for this {d.Platform === "powermax" ? "array" : "system"}.</div>;
  const word = d.Platform === "powermax" ? "SRP" : d.Platform === "ontap" ? "Aggregate" : "Pool";
  return (
    <>
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>{word}</th><th>Used</th><th className="n">Free</th>{d.Platform === "powermax" && <th className="n">Subscribed</th>}<th className="n">Growth / day</th><th className="n">Full in</th><th /></tr></thead>
          <tbody>
            {d.PoolList.map((p) => (
              <tr key={p.Name}>
                <td className="mono">{p.Name}</td>
                <td><UsedBar used={p.Used} total={p.Total} /></td>
                <td className="n">{p.Total > 0 ? bytes(p.Total - p.Used) : "–"}</td>
                {d.Platform === "powermax" && <td className="n">{p.Subscribed && p.Total ? `${Math.round((p.Subscribed / p.Total) * 100)}%` : "–"}</td>}
                <td className="n">{p.GrowthPerDay > 0 ? bytes(p.GrowthPerDay) : <span className="muted">flat</span>}</td>
                <td className={`n ${daysTone(p.DaysLeft)}`}>{days(p.DaysLeft)}</td>
                <td className="n"><Link className="more" to={`/capacity${qs({ platform: p.Platform, pool: `${p.Platform}/${p.Array}/${p.Name}` })}`}>Forecast</Link></td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="st-foot"><span>Daily high over 90 days; the date is a straight-line fit.</span><Link className="more" to={`/capacity${qs({ platform: d.Platform })}`}>Capacity page</Link></div>
    </>
  );
}

/** The MDS switch port a front-end port logs in to, linking to that port on the switch page. */
function SwitchPortLink({ sw, port, fabric }: { sw?: string; port?: string; fabric?: string }) {
  if (!sw) return <span className="muted" title="No fabric login seen for this WWPN on a polled switch">not logged in</span>;
  return (
    <>
      <Link to={`/fabric/${enc(sw)}${qs({ port })}`} title={`Port ${port} on ${sw}`}>{sw} <span className="mono">{port}</span></Link>
      {fabric && <span className={`ar-fab ${fabric === "B" ? "lane-b" : "lane-a"}`}>{fabric}</span>}
    </>
  );
}

function FrontEndTab({ d }: { d: ArrayPageResp }) {
  if (d.Platform === "powerflex") {
    return d.FEPorts.length === 0 ? <div className="pb note">No storage servers (SDS) known on this system.</div> : (
      <div className="scroll">
        <table className="st-tbl st-1l">
          <thead><tr><th>Storage server (SDS)</th><th>State</th><th>Protection domain</th><th /></tr></thead>
          <tbody>
            {d.FEPorts.map((p) => {
              const bad = !!p.State && !/normal|connected/i.test(p.State);
              return (
                <tr key={p.Port} className={bad ? "ar-hot" : undefined}>
                  <td className="mono">{p.Port}</td>
                  <td>{p.State ? <span className={bad ? "tag crit" : "muted"}>{p.State}</span> : <span className="muted">–</span>}</td>
                  <td>{p.Director || <span className="muted">–</span>}</td>
                  <td className="n"><Link className="more" to={`/impact${qs({ kind: "sds", value: `${d.Name}/${p.Port}` })}`}>Impact if down</Link></td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    );
  }
  if (d.FEPorts.length === 0) {
    return <div className="pb note">{d.Platform === "ontap" ? "No FC LIFs known for this cluster (Harvest's fc_lif labels not read)." : "No front-end ports known for this array."}</div>;
  }
  const logged = d.FEPorts.filter((p) => p.Switch).length;
  return (
    <>
      {d.Platform === "powermax" && d.Directors.length > 0 && (
        <div className="pb ar-dirs">
          {d.Directors.map((x) => (
            <div key={x.ID} className={`ar-dir ${busyTone(x.Busy)}`} title={`${x.ID}: ${pct(x.Busy)} busy, queue ${pct(x.Queue)}, ${sOf(x.Ports, "port")}`}>
              <span className="mono">{x.ID}</span>
              <span className="ar-bar"><i style={{ width: `${Math.min(100, x.Busy ?? 0)}%` }} /></span>
              <b>{pct(x.Busy)}</b><small>queue {pct(x.Queue)}</small>
            </div>
          ))}
        </div>
      )}
      <div className="scroll">
        <table className="st-tbl st-1l ar-fe">
          <thead>
            <tr>
              <th>{d.Platform === "ontap" ? "LIF" : "Port"}</th><th>{d.Platform === "ontap" ? "Home node" : "Director"}</th>
              {d.Platform === "powermax" ? <th className="n">Busy</th> : <th>State</th>}
              <th>Logs in to (MDS port)</th><th>WWPN</th>{d.Platform === "powermax" && <th />}
            </tr>
          </thead>
          <tbody>
            {d.FEPorts.map((p, i) => (
              <tr key={`${p.Port}|${p.Switch}|${p.SwPort}|${i}`} className={busyTone(p.Busy) === "crit" ? "ar-hot" : undefined}>
                <td className="mono">{p.Port}</td>
                <td className="mono">{p.Director || <span className="muted">–</span>}</td>
                {d.Platform === "powermax" ? <td className={`n ${busyTone(p.Busy)}`}>{pct(p.Busy)}</td> : <td>{p.State || <span className="muted">–</span>}</td>}
                <td><SwitchPortLink sw={p.Switch} port={p.SwPort} fabric={p.Fabric} /></td>
                <td className="mono muted">{p.WWPN}</td>
                {d.Platform === "powermax" && <td className="n"><Link className="more" to={`/impact${qs({ kind: "arrayport", value: `${d.Name}/${p.Port}` })}`}>Impact if down</Link></td>}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="st-foot"><span>{num(logged)} of {num(d.FEPorts.length)} {d.Platform === "ontap" ? "LIFs" : "ports"} seen logged in to a polled MDS switch; busy is the last 15 minutes.</span></div>
    </>
  );
}

const replTag: Record<ReplItem["Severity"], string> = { crit: "crit", warn: "warn", ok: "ok" };

function ReplTab({ d }: { d: ArrayPageResp }) {
  const rows = [...d.Repl].sort((a, b) => ["crit", "warn", "ok"].indexOf(a.Severity) - ["crit", "warn", "ok"].indexOf(b.Severity));
  if (rows.length === 0) return <div className="pb note">No {d.Platform === "ontap" ? "SnapMirror relationship" : "SRDF group"} on this {d.Platform === "ontap" ? "cluster" : "array"}.</div>;
  return (
    <>
      <div className="scroll">
        <table className="st-tbl st-1l ar-repl">
          <thead><tr><th>State</th><th>{d.Platform === "ontap" ? "Destination" : "Storage group"}</th><th>{d.Platform === "ontap" ? "Source" : "Other side"}</th><th>Mode</th><th className="n">Lag</th><th>What</th></tr></thead>
          <tbody>
            {rows.map((r, i) => {
              const local = r.System === d.Name;
              const other = r.Kind === "srdf" ? (local ? r.Remote : r.System) : r.Source;
              return (
                <tr key={`${r.System}|${r.Object}|${r.Group}|${i}`} className={r.Severity === "crit" ? "ar-hot" : undefined}>
                  <td><span className={`tag ${replTag[r.Severity]}`}>{r.Problem || "ok"}</span></td>
                  <td className="mono">{r.Object}{r.Kind === "srdf" && <span className="sub">{local ? "R1 here" : "R2 here"}{r.Group ? ` · RDF group ${r.Group}` : ""}</span>}</td>
                  <td>{r.Kind === "srdf" && other ? <Link to={arrayHref(other)}>{arrayLabel(other)}</Link> : other || <span className="muted">–</span>}</td>
                  <td>{r.Mode || r.Schedule || <span className="muted">–</span>}</td>
                  <td className="n">{r.LagSec != null ? `${num(Math.round(r.LagSec))} s` : "–"}</td>
                  <td title={r.Text}>{r.Text}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <div className="st-foot"><span>{num(rows.length)} {d.Platform === "ontap" ? "relationships" : "replicated groups"}, problems first</span><Link className="more" to={`/replication${qs({ q: d.Name, show: "all" })}`}>Replication page</Link></div>
    </>
  );
}

const HOSTS_SHOWN = 25;

function HostsTab({ d }: { d: ArrayPageResp }) {
  const [all, setAll] = useState(false);
  if (d.HostsTotal === 0) return <div className="pb note">No ESXi host sees a LUN of this {d.Platform === "ontap" ? "cluster" : d.Platform === "powerflex" ? "system" : "array"}.</div>;
  const hosts = all ? d.Hosts : d.Hosts.slice(0, HOSTS_SHOWN);
  return (
    <div className="ar-hosts">
      <div>
        <div className="ar-sub"><h3>Clusters</h3><span className="note">{sOf(d.Clusters.length, "cluster")}</span></div>
        <div className="scroll">
          <table className="st-tbl st-1l">
            <thead><tr><th>Cluster</th><th className="n">Hosts</th><th className="n" title="LUNs of this array the cluster's busiest host sees">LUNs</th></tr></thead>
            <tbody>
              {d.Clusters.map((c) => (
                <tr key={c.Cluster}>
                  <td>{c.Cluster ? <Link to={`/vms${qs({ cluster: c.Cluster })}`}>{c.Cluster}</Link> : <span className="muted">no cluster</span>}</td>
                  <td className="n">{num(c.Hosts)}</td><td className="n">{num(c.LUNs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
      <div>
        <div className="ar-sub"><h3>ESXi hosts</h3><span className="note">{num(d.HostsTotal)}, most LUNs first</span></div>
        <div className="scroll">
          <table className="st-tbl st-1l">
            <thead><tr><th>Host</th><th>Cluster</th><th className="n">LUNs here</th></tr></thead>
            <tbody>
              {hosts.map((h) => (
                <tr key={`${h.VC}/${h.Host}`}>
                  <td><Link to={`/hosts/${enc(h.VC)}/${enc(h.Host)}`}>{h.Host}</Link> <span className="muted">{h.VC}</span></td>
                  <td>{h.Cluster || <span className="muted">–</span>}</td>
                  <td className="n">{num(h.LUNs)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!all && d.Hosts.length > hosts.length && <div className="st-foot"><span>{num(hosts.length)} of {num(d.HostsTotal)}</span><button type="button" className="btn xs" onClick={() => setAll(true)}>Show {num(d.Hosts.length)}</button></div>}
      </div>
    </div>
  );
}
