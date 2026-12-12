import "./storage.css";
import { ErrText } from "../components/ErrText";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, arrayLabel, bytes, num, qs, type ProtResp, type ReplCount, type ReplItem, type ReplicationResp } from "../api";
import { ArrayLink } from "../components/ArrayLink";
import { Failed, Loading } from "../components/Status";
import { ListFilters } from "../components/ListFilters";
import { SortTh } from "../components/SortTh";
import { Purpose } from "../components/Purpose";
import { hasPlatform, usePresent } from "../components/present";
import { setFilters } from "../components/urlState";
import { noCopyText, replicationPurpose, replicationQuiet } from "../sitetext";
import { objectHref, unitHref } from "../links";

const PAGE = 100;

const kinds: { kind: ReplItem["Kind"]; title: string; note: string }[] = [
  { kind: "srdf", title: "PowerMax SRDF", note: "per storage group and RDF group" },
  { kind: "snapmirror", title: "NetApp SnapMirror", note: "per relationship" },
  { kind: "snapshots", title: "Snapshot sprawl", note: "SnapVX per storage group, ONTAP per volume" },
];

function dur(s: number | null | undefined): string {
  if (s == null) return "–";
  if (s < 120) return `${Math.round(s)}s`;
  if (s < 7200) return `${Math.round(s / 60)}m`;
  if (s < 48 * 3600) return `${(s / 3600).toFixed(1).replace(/\.0$/, "")}h`;
  return `${Math.round(s / 86400)}d`;
}

// "Asynchronous" and "Synchronous" cut off at laptop width; the full word is on hover.
function shortMode(m: string): string {
  return m.replace(/^asynchronous/i, "Async").replace(/^synchronous/i, "Sync").replace(/^async_mirror$/i, "async mirror");
}

function ago(unix: number | null): string {
  return unix ? `${dur(Date.now() / 1000 - unix)} ago` : "–";
}

function sys(it: ReplItem) {
  return <ArrayLink name={it.System} title={it.System}>{it.Platform === "PowerMax" ? arrayLabel(it.System) : it.System}</ArrayLink>;
}

function object(it: ReplItem) {
  // RDF group under the storage group: one column less, so array names fit at laptop width.
  if (it.Platform === "PowerMax") return <><Link to={objectHref("sg", { array: it.System, sg: it.Object })} title={`${it.Object}: open the storage group`}>{it.Object}</Link>{it.Kind === "srdf" && it.Group ? <small className="rp-sub" title="RDF group">RDF {it.Group}</small> : null}</>;
  // A SnapMirror destination "svm:volume": its volume page when SANset has it (the API sets Href; a DR cluster known only from Harvest has none).
  return it.Href ? <Link className="mono" to={it.Href} title={it.Object}>{it.Object}</Link> : <span className="mono" title={it.Object}>{it.Object}</span>;
}

function Tile({ title, c, on, click }: { title: string; c: ReplCount; on: boolean; click: () => void }) {
  const bad = c.Crit + c.Warn;
  return (
    <button type="button" className={`kpi${c.Crit ? " crit" : c.Warn ? " warn" : ""}`} aria-pressed={on} onClick={click} title={on ? "Show all kinds" : `Show only ${title}`}>
      <b>{bad ? num(bad) : c.Total ? "OK" : "–"}</b>
      <div><span>{title}</span><small>{bad ? `${[c.Crit ? `${num(c.Crit)} critical` : "", c.Warn ? `${num(c.Warn)} warning` : ""].filter(Boolean).join(", ")} of ${num(c.Total)}` : `${num(c.Total)} checked`}</small></div>
    </button>
  );
}

function Row({ it }: { it: ReplItem }) {
  const lagBad = it.LagSec != null && it.LimitSec ? it.LagSec > it.LimitSec : false;
  return (
    <tr title={it.Text}>
      <td><span className={`tag ${it.Severity}`}>{it.Problem || "OK"}</span></td>
      <td>{sys(it)}</td>
      <td>{object(it)}</td>
      {it.Kind === "srdf" && (
        <>
          <td><ArrayLink name={it.Remote} title={`Remote array ${it.Remote}`} /></td>
          <td title={it.Mode}>{shortMode(it.Mode)}{it.State ? <small className="rp-sub">{it.State}</small> : null}</td>
          <td className={`r${lagBad ? " warn" : ""}`}>{it.LagSec != null ? dur(it.LagSec) : it.Mode.toLowerCase().includes("async") ? "–" : "sync"}</td>
          <td className="r">{it.Tracks ? num(Math.round(it.Tracks)) : "–"}</td>
        </>
      )}
      {it.Kind === "snapmirror" && (
        <>
          <td className="mono" title={it.Source}>{it.Source}</td>
          <td>{it.Schedule || "none"}<small className="rp-sub">{shortMode(it.Mode)}</small></td>
          <td className={`r${lagBad ? " warn" : ""}`}>{dur(it.LagSec)}</td>
          <td className="r">{ago(it.LastTransfer)}</td>
          <td className="r">{it.TransferBytes ? bytes(it.TransferBytes) : "–"}</td>
        </>
      )}
      {it.Kind === "snapshots" && (
        <>
          <td>{it.Platform}</td>
          <td className="r">{it.Snapshots != null ? num(it.Snapshots) : "–"}</td>
          <td className="r">{it.SnapPct != null ? `${it.SnapPct}%` : "–"}</td>
          <td className="rp-why">{it.Text}</td>
        </>
      )}
    </tr>
  );
}

const heads: Record<ReplItem["Kind"], string[]> = {
  srdf: ["Storage group", "Remote array", "Mode", "Lag", "Tracks behind"],
  snapmirror: ["Destination", "Source", "Schedule", "Lag", "Last transfer", "Size"],
  snapshots: ["Group or volume", "Platform", "Snapshots", "Space", "Why"],
};

// Replication health: SRDF pairs, SnapMirror relationships and snapshot sprawl, problems first.
export function ReplicationPage() {
  const [sp, setSp] = useSearchParams();
  const kind = (sp.get("kind") ?? "") as ReplItem["Kind"] | "";
  const all = sp.get("show") === "all";
  const text = sp.get("q") ?? "";
  const array = sp.get("array") ?? "";
  const sort = sp.get("sort") ?? "";
  const offset = Number(sp.get("offset") ?? 0) || 0;
  const set = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    if (!("offset" in kv)) n.delete("offset");
    setFilters(setSp, sp, n);
  };
  // Only what the site replicates with: no "SRDF 0 checked, OK" where there is no PowerMax.
  const present = usePresent();
  const pmax = hasPlatform(present, "powermax"), na = hasPlatform(present, "netapp");
  const url = `/api/replication${qs({ kind, show: all ? "all" : "", q: text, array, sort, offset, limit: PAGE })}`;
  const q = useQuery({ queryKey: ["replication", url], queryFn: ({ signal }) => api<ReplicationResp>(url, signal), refetchInterval: 60_000, placeholderData: keepPreviousData });
  if (q.isPending) return <Loading what="replication" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const bad = d.SRDF.Crit + d.SRDF.Warn + d.SnapMirror.Crit + d.SnapMirror.Warn + d.Snapshots.Crit + d.Snapshots.Warn;
  // Nothing read (no topology yet, or no pair anywhere): not "all healthy".
  const quiet = replicationQuiet(pmax, na, d.SRDF.Total + d.SnapMirror.Total + d.Snapshots.Total);
  return (
    <>
      <div className="st-head">
        <div><h1>Replication<small>{bad ? `${num(bad)} problem${bad === 1 ? "" : "s"}` : quiet.head}</small></h1><Purpose text={replicationPurpose(pmax, na)} /></div>
        <details className="fz-how rp-how">
          <summary>What counts as a problem</summary>
          <ul className="fz-expl">
            {pmax && <li><b>SRDF</b>: not Synchronized or Consistent, or SRDF/A lag over {dur(d.SRDFLagWarn)}. State hourly, lag every 5 minutes.</li>}
            {na && <li><b>SnapMirror</b>: unhealthy, or lag over twice its schedule (from Harvest).</li>}
            <li><b>Snapshots</b>: {d.SnapWarn}+ on a group or volume, or past their reserve.</li>
          </ul>
        </details>
      </div>
      {d.Errors?.length ? <p className="note warn">Some data is missing: <ErrText list={d.Errors} /></p> : null}
      <div className="st-kpis">
        {pmax && <Tile title="SRDF" c={d.SRDF} on={kind === "srdf"} click={() => set({ kind: kind === "srdf" ? "" : "srdf" })} />}
        {na && <Tile title="SnapMirror" c={d.SnapMirror} on={kind === "snapmirror"} click={() => set({ kind: kind === "snapmirror" ? "" : "snapmirror" })} />}
        <Tile title="Snapshots" c={d.Snapshots} on={kind === "snapshots"} click={() => set({ kind: kind === "snapshots" ? "" : "snapshots" })} />
      </div>
      <section className="pn" aria-label="Filters">
        <ListFilters f={{ q: text, array, vc: "", kind: kind as string }} clear={["kind"]} set={(kv) => set(kv as Record<string, string>)} placeholder="Array, group or volume"
          arrays={Object.entries(d.Systems ?? {}).sort((a, b) => a[0].localeCompare(b[0], undefined, { numeric: true })).map(([k, n]) => ({ value: k, label: /^\d{12}$/.test(k) ? arrayLabel(k) : k, count: n }))}>
          <div className="seg sm" role="group" aria-label="Which rows">
            <button type="button" aria-pressed={!all} onClick={() => set({ show: "" })}>Problems</button>
            <button type="button" aria-pressed={all} onClick={() => set({ show: "all" })}>All</button>
          </div>
          {kind && <button type="button" className="ss-chip" aria-pressed onClick={() => set({ kind: "" })} title="Remove filter">{kinds.find((x) => x.kind === kind)?.title ?? kind}<span className="ss-x" aria-hidden="true">×</span></button>}
        </ListFilters>
      </section>
      {!d.Items.length && (
        <section className="pn rp-empty">
          <p>{all || text ? "Nothing matches." : quiet.body}</p>
        </section>
      )}
      {kinds.map(({ kind: k, title, note }) => {
        const rows = d.Items.filter((it) => it.Kind === k);
        if (!rows.length) return null;
        return (
          <section key={k} className="pn rp-sec fadein" aria-label={title}>
            <div className="ph"><h2>{title}<span className="count">{num(rows.length)}</span></h2><span className="note">{note}</span></div>
            <table className={`fixed rp-tbl rp-${k}`} style={{ opacity: q.isPlaceholderData ? 0.5 : 1 }}>
              {/* Shares, not px: at 1180 the fixed px left the storage group ~40 px ("S..." over five lines). */}
              {k === "srdf" && <colgroup><col style={{ width: "12%" }} /><col style={{ width: "17%" }} /><col /><col style={{ width: "17%" }} /><col style={{ width: "11%" }} /><col style={{ width: "7%" }} /><col style={{ width: "12%" }} /></colgroup>}
              {/* Snapshots: room for the full array name and group or volume; the Why column wraps. */}
              {k === "snapshots" && <colgroup><col style={{ width: "13%" }} /><col style={{ width: "18%" }} /><col /><col style={{ width: "10%" }} /><col style={{ width: "10%" }} /><col style={{ width: "7%" }} /><col style={{ width: "27%" }} /></colgroup>}
              <thead>
                <tr><th>State</th><SortTh id="system" sort={sort} onSort={(v) => set({ sort: v })}>{k === "snapmirror" ? "Cluster" : k === "srdf" ? "Array" : "System"}</SortTh>{heads[k].map((h, i) => {
                  const cls = (k === "srdf" && i >= 3) || (k === "snapmirror" && i >= 3) || (k === "snapshots" && (i === 2 || i === 3)) ? "r" : "";
                  return i === 0 ? <SortTh key={h} id="object" sort={sort} onSort={(v) => set({ sort: v })}>{h}</SortTh>
                    : h === "Lag" ? <SortTh key={h} id="lag" first="-" className={cls} sort={sort} onSort={(v) => set({ sort: v })}>{h}</SortTh>
                    : <th key={h} className={cls} title={h === "Tracks behind" ? "Data still owed to the remote array (128 KB tracks)" : undefined}>{h}</th>;
                })}</tr>
              </thead>
              <tbody>{rows.map((it) => <Row key={`${it.Kind}/${it.System}/${it.Object}/${it.Group}`} it={it} />)}</tbody>
            </table>
            {/* The worst row's reading, named, so it is not read as true of every row. */}
            {k !== "snapshots" && rows[0].Severity !== "ok" && <p className="note rp-foot"><b>{rows[0].Object}</b>: {rows[0].Text}</p>}
          </section>
        );
      })}
      {d.Total > PAGE && (
        <div className="st-foot">
          <span>{num(offset + 1)} to {num(offset + d.Items.length)} of {num(d.Total)}</span>
          <span style={{ display: "flex", gap: 6 }}>
            <button type="button" className="btn xs" disabled={offset === 0} onClick={() => set({ offset: String(Math.max(0, offset - PAGE)) })}>Previous</button>
            <button type="button" className="btn xs" disabled={offset + PAGE >= d.Total} onClick={() => set({ offset: String(offset + PAGE) })}>Next</button>
          </span>
        </div>
      )}
      <Protection system={array} text={text} />
    </>
  );
}

const platLabel: Record<string, string> = { powermax: "PowerMax groups", netapp: "ONTAP volumes", openshift: "OpenShift PVs" };
const PROT_PAGE = 25;

/** Protection gaps (docs/protection.md): storage with no copy at all, by owner.
 * The page's array and search filters apply here too: a filtered page shows no other array's gaps. */
function Protection({ system, text }: { system: string; text: string }) {
  const present = usePresent();
  const [platform, setPlatform] = useState("");
  const [owner, setOwner] = useState("");
  const [offset, setOffset] = useState(0);
  const q = useQuery({
    queryKey: ["protection", platform, owner, system, text, offset],
    queryFn: ({ signal }) => api<ProtResp>(`/api/protection${qs({ platform, owner, system, q: text, offset, limit: PROT_PAGE })}`, signal),
    placeholderData: keepPreviousData, retry: false,
  });
  useEffect(() => setOffset(0), [system, text]); // a new filter starts at page 1
  const drawn = q.isSuccess;
  useEffect(() => {
    if (drawn && location.hash === "#protection") requestAnimationFrame(() => document.getElementById("protection")?.scrollIntoView({ block: "start" }));
  }, [drawn]);
  if (q.isError) return <section className="pn" id="protection"><div className="ph"><h2>No copy at all</h2></div><p className="note pad">Not available: {String(q.error)} <button type="button" className="btn xs" onClick={() => q.refetch()}>Retry</button></p></section>;
  const d = q.data;
  if (!d) return null;
  const counts = Object.entries(d.Counts ?? {});
  return (
    <section className="pn rp-sec" id="protection" aria-labelledby="h-prot">
      <div className="ph">
        <h2 id="h-prot">No copy at all<span className="count">{num(d.Total)}</span>{system || text ? <span className="note"> {[system && (/^\d{12}$/.test(system) ? arrayLabel(system) : system), text && `“${text}”`].filter(Boolean).join(", ")}</span> : null}</h2>
        <span className="note">{noCopyText(hasPlatform(present, "powermax"), hasPlatform(present, "netapp"))} Owners from the capacity owner rules.</span>
      </div>
      <div className="seg sm" role="group" aria-label="Platform" style={{ margin: "0 12px 8px" }}>
        <button type="button" aria-pressed={!platform} onClick={() => { setPlatform(""); setOffset(0); }}>All</button>
        {counts.map(([p, c]) => (
          <button key={p} type="button" aria-pressed={platform === p} onClick={() => { setPlatform(p); setOffset(0); }} title={`${num(c.Gaps)} of ${num(c.Checked)} checked have no copy`}>
            {platLabel[p] ?? p}<small>{num(c.Gaps)}</small>
          </button>
        ))}
      </div>
      {d.Owners.length > 0 && (
        <p className="note pad">
          Most uncopied: {d.Owners.slice(0, 8).map((o) => (
            <button key={o.Owner} type="button" className={`chip${owner === o.Owner ? " on" : ""}`} aria-pressed={owner === o.Owner} onClick={() => { setOwner(owner === o.Owner ? "" : o.Owner); setOffset(0); }}>
              {o.Owner} {bytes(o.Bytes)}
            </button>
          ))}
        </p>
      )}
      {d.Items.length === 0 ? <div className="empty">{owner || platform || system || text ? "Nothing matches these filters." : "Everything checked has a copy."}</div> : (
        <table className="st-tbl fixed" style={{ opacity: q.isPlaceholderData ? 0.5 : 1 }}>
          <colgroup><col style={{ width: 212 }} /><col /><col style={{ width: 100 }} /><col style={{ width: "22%" }} /><col style={{ width: "28%" }} /></colgroup>
          <thead><tr><th>System</th><th>Object</th><th className="r">Size</th><th>Owner</th><th>Why</th></tr></thead>
          <tbody>
            {d.Items.map((it) => (
              <tr key={it.Platform + it.System + it.Object}>
                <td style={{ whiteSpace: "nowrap" }}>{it.Platform === "powermax" || it.Platform === "netapp" ? <ArrayLink name={it.System} title={it.System} /> : it.System}</td>
                <td>{it.Platform === "powermax" && unitHref(it.Platform, it.System, it.Object) ? <Link to={unitHref(it.Platform, it.System, it.Object)}>{it.Object}</Link> : <span title={it.Backing}>{it.Object}</span>}
                  {it.Devices ? <span className="note"> {num(it.Devices)} LUN{it.Devices === 1 ? "" : "s"}</span> : null}
                  {it.PVs ? <span className="note" title="OpenShift PVs on it: counted with it, once"> · OpenShift {it.Claims}{it.PVs > 3 ? ` +${num(it.PVs - 3)} more` : ""}</span> : null}</td>
                <td className="r">{it.Bytes ? bytes(it.Bytes) : "–"}</td>
                <td title={it.OwnerBy === "name" ? "from an owner rule" : "who uses it"}>{it.Owner}</td>
                <td className="note">{it.Backing ? `${it.Backing}: ` : ""}{it.Why}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {d.Total > PROT_PAGE && (
        <div className="st-foot">
          <span>{num(offset + 1)} to {num(offset + d.Items.length)} of {num(d.Total)}</span>
          <span style={{ display: "flex", gap: 6 }}>
            <button type="button" className="btn xs" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - PROT_PAGE))}>Previous</button>
            <button type="button" className="btn xs" disabled={offset + PROT_PAGE >= d.Total} onClick={() => setOffset(offset + PROT_PAGE)}>Next</button>
          </span>
        </div>
      )}
      {(d.NotChecked?.length ?? 0) > 0 && <p className="note pad">Not checked: {d.NotChecked!.join("; ")}.</p>}
    </section>
  );
}
