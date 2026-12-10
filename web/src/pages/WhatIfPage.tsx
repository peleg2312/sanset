import { useEffect, useId, useMemo, useState, type KeyboardEvent } from "react";
import { useQuery } from "@tanstack/react-query";
import { ErrLine } from "../components/Status";
import "./storage.css";
import { Purpose } from "../components/Purpose";
import { useUrlState } from "../components/urlState";
import { api, arrayLabel, bytes, enc, num, postJSON, type WhatIfExample, type WhatIfReq, type WhatIfResp, type WIArray, type WICandidate, type WIOption, type WIRow } from "../api";
import { WhatIfDSClusters, WhatIfScope } from "./WhatIfDSClusters";
import { ArrayLink } from "../components/ArrayLink";
import { Link } from "react-router-dom";

/** A PowerMax serial links to its array page; a switch to its fabric page; anything else is plain text. */
function Sys({ s }: { s: string }) {
  if (/^\d{9,}$/.test(s)) return <ArrayLink name={s} />;
  if (/^mds-/i.test(s)) return <Link to={`/fabric/${enc(s)}`}>{s}</Link>;
  return <>{arrayLabel(s)}</>;
}

type Action = WhatIfReq["Action"];
const actions: [Action, string][] = [["scale", "Scale load"], ["move", "Move"], ["clone", "Clone"], ["new", "New workload"]];
const kindLabel: Record<string, string> = { sg: "group", pfvol: "PowerFlex vol", navol: "NetApp vol", vm: "VM", namespace: "namespace", cluster: "cluster", array: "array" };
const rowKind: Record<WIRow["Kind"], string> = { pool: "Capacity", fedir: "FE directors", feport: "FE ports", wp: "Write pending", isl: "ISLs", srdf: "SRDF" };
const stateCls: Record<string, string> = { bad: "crit", warn: "warn", ok: "ok", nodata: "info", info: "info" };
const verdictCls: Record<WhatIfResp["Verdict"], string> = { over: "crit", tight: "warn", fits: "ok", unknown: "" };
const verdictWord: Record<WhatIfResp["Verdict"], string> = { over: "Does not fit", tight: "Tight", fits: "Fits", unknown: "Not enough data" };
const fitText: Record<WICandidate["Fit"], string> = { both: "Both fabrics", one: "One fabric", none: "Not zoned", "n/a": "Not checked" };

const pct = (v?: number | null) => (v == null ? "—" : `${v.toFixed(0)}%`);
const val = (v: number | null, unit: string) => (v == null ? "—" : unit === "%" ? `${v.toFixed(0)}%` : `${num(Math.round(v))} ${unit}`);

/** Typed text -> objects; the kind prefix stays so the API knows what it is. */
function objKey(o: WIOption) {
  if (o.Kind === "sg") return `sg:${o.System}/${o.Name}`;
  if (o.Kind === "namespace") return `namespace:${o.System}/${o.Name}`;
  // Volume names repeat across PowerFlex systems and NetApp clusters/SVMs (System is "cluster/svm"): name the one picked.
  if ((o.Kind === "pfvol" || o.Kind === "navol") && o.System) return `${o.Kind}:${o.System}/${o.Name}`;
  return `${o.Kind}:${o.Name}`;
}

function useOptions(q: string) {
  const [dq, setDq] = useState(q);
  useEffect(() => { const t = setTimeout(() => setDq(q), 200); return () => clearTimeout(t); }, [q]);
  return useQuery({
    queryKey: ["whatif-options", dq], enabled: dq.trim().length >= 2, staleTime: 60_000,
    queryFn: ({ signal }) => api<WIOption[]>(`/api/whatif/options?q=${enc(dq.trim())}&limit=6`, signal),
  });
}

/** Picker: type a group, volume, VM or namespace name and pick it. */
function Picker({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const [q, setQ] = useState("");
  // Escape or leaving the picker closes the suggestions, so they do not sit over the fields below.
  const [shut, setShut] = useState(false);
  const listId = useId();
  const opts = useOptions(q);
  const list = (opts.data ?? []).filter((o) => !["cluster", "array"].includes(o.Kind) && !value.includes(objKey(o)));
  const add = (k: string) => { if (k && !value.includes(k)) onChange([...value, k]); setQ(""); };
  const open = !shut && q.trim().length >= 2 && list.length > 0;
  const optBtn = (el: EventTarget) => (el as HTMLElement).closest(".wi-pick")?.querySelectorAll<HTMLButtonElement>(".wi-opts button") ?? [];
  // Arrow keys walk the suggestions (and back to the field from the first one); Escape closes them.
  const keys = (e: KeyboardEvent<HTMLElement>) => {
    if (e.key === "Escape" && open) { e.preventDefault(); setShut(true); (e.currentTarget.closest(".wi-pick")?.querySelector(".wi-q") as HTMLElement | null)?.focus(); return; }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const bs = [...optBtn(e.target)];
    if (!bs.length) return;
    e.preventDefault();
    const i = bs.indexOf(e.target as HTMLButtonElement);
    if (e.key === "ArrowDown") bs[Math.min(i + 1, bs.length - 1)].focus();
    else if (i > 0) bs[i - 1].focus();
    else (e.currentTarget.closest(".wi-pick")?.querySelector(".wi-q") as HTMLElement | null)?.focus();
  };
  return (
    <div className="wi-pick" onKeyDown={keys} onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setShut(true); }}>
      <div className="wi-chips">
        {value.map((v) => (
          <span key={v} className="chip">{v.replace(/^(sg|pfvol|navol|vm|namespace):/, (m) => `${kindLabel[m.slice(0, -1)] ?? m} `)}
            <button type="button" className="wi-x" aria-label={`Remove ${v}`} onClick={() => onChange(value.filter((x) => x !== v))}>×</button></span>
        ))}
        <input className="inp sm wi-q" value={q} placeholder={value.length ? "Add another" : "Storage group, volume, VM (vm:name) or namespace"} aria-label="Find what to simulate"
          aria-expanded={open} aria-controls={listId} onFocus={() => setShut(false)}
          onChange={(e) => { setQ(e.target.value); setShut(false); }}
          onKeyDown={(e) => { if (e.key === "Enter") { e.preventDefault(); add(list[0] ? objKey(list[0]) : q.trim()); } }} />
      </div>
      {!shut && q.trim().length >= 2 && !opts.isFetching && opts.isSuccess && list.length === 0 && (
        <p className="note wi-nomatch">{/^vm:/i.test(q.trim()) ? <>Enter adds VM <b>{q.trim().slice(3)}</b>{q.includes("/") ? "" : " in every vCenter that has one (vm:vcenter/name for one)"}.</> : <>No group, volume or namespace matches. VMs are not listed: type vm:vcenter/name and press Enter.</>}</p>
      )}
      {open && (
        <ul className="wi-opts" id={listId} aria-label="Matches">
          {list.map((o) => (
            <li key={o.Kind + o.System + o.Name}><button type="button" onClick={() => add(objKey(o))}>
              <span className="tag info">{kindLabel[o.Kind] ?? o.Kind}</span> <b>{o.Name}</b> <span className="muted">{arrayLabel(o.System)} {o.Extra}</span>
            </button></li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** Before -> after as two bars against the limits. */
function Bar({ label, before, after, warn, bad }: { label: string; before?: number; after?: number; warn: number; bad: number }) {
  if (before == null && after == null) return <div className="wi-bar"><span>{label}</span><span className="muted">no data</span></div>;
  const cls = (v?: number) => (v == null ? "" : v >= bad ? "crit" : v >= warn ? "warn" : "");
  const w = (v?: number) => `${Math.min(100, Math.max(0, v ?? 0))}%`;
  return (
    <div className="wi-bar">
      <span>{label}</span>
      <span className="wi-track" title={`limit ${bad}%`}>
        <span className="wi-before" style={{ width: w(before) }} />
        <span className={`wi-after dfill ${cls(after)}`} style={{ width: w(after) }} />
        <span className="wi-lim" style={{ left: `${Math.min(100, bad)}%` }} />
      </span>
      <span className="wi-num">{pct(before)} → <b className={cls(after) ? `wi-${cls(after)}` : undefined}>{pct(after)}</b></span>
    </div>
  );
}

function ArrayCard({ a, lim }: { a: WIArray; lim: WhatIfResp["Limits"] }) {
  const l = (k: string, d: [number, number]) => lim?.[k] ?? d;
  const name = a.Platform === "powermax" ? arrayLabel(a.System) : `${a.System}/${a.Pool}`;
  return (
    <div className={`wi-card wi-card-${stateCls[a.State] ?? "ok"}`}>
      <div className="wi-card-h"><b title={a.System}>{a.Platform === "powermax" ? <ArrayLink name={a.System} /> : name}</b><span className="muted">{a.Role === "same" ? "" : a.Role}</span></div>
      <Bar label="Pool" before={a.CapBefore} after={a.CapAfter} warn={l("pool", [85, 95])[0]} bad={l("pool", [85, 95])[1]} />
      {a.Platform === "powermax" && <>
        <Bar label="Director" before={a.DirBefore} after={a.DirAfter} warn={l("fedir", [60, 80])[0]} bad={l("fedir", [60, 80])[1]} />
        <Bar label="Port" before={a.PortBefore} after={a.PortAfter} warn={l("feport", [50, 70])[0]} bad={l("feport", [50, 70])[1]} />
      </>}
    </div>
  );
}

function Rows({ rows }: { rows: WIRow[] }) {
  const [all, setAll] = useState(false);
  const groups = useMemo(() => {
    const m = new Map<string, WIRow[]>();
    for (const r of rows) m.set(r.Kind, [...(m.get(r.Kind) ?? []), r]);
    return [...m.entries()];
  }, [rows]);
  return (
    <table className="plan-tbl wi-tbl">
      <thead><tr><th>Resource</th><th>Array / switch</th><th className="wi-r">Before</th><th className="wi-r">After</th><th>Busiest hour</th><th>Note</th></tr></thead>
      {groups.map(([k, rs]) => {
        const shown = all || rs.length <= 8 ? rs : rs.slice(0, 8);
        return (
          <tbody key={k}>
            <tr className="wi-grp"><th colSpan={6}>{rowKind[k as WIRow["Kind"]]} <span className="muted">{rs.length}</span></th></tr>
            {shown.map((r) => (
              <tr key={r.Kind + r.System + r.ID + r.Side}>
                <td>{r.Label}{r.Fabric && <span className={`tag info wi-fab-${r.Fabric}`}>{r.Fabric}</span>}</td>
                <td className="wi-sys" title={r.System}><Sys s={r.System} />{r.Side === "same" || r.Side === "path" ? null : <span className="muted"> {r.Side}</span>}</td>
                <td className="wi-r">{val(r.Before, r.Unit)}{r.DaysBefore != null && <div className="muted">{num(Math.round(r.DaysBefore))} d</div>}</td>
                <td className={`wi-r wi-${stateCls[r.State]}`}><b>{val(r.After, r.Unit)}</b>{r.DaysAfter != null && <div>{num(Math.round(r.DaysAfter))} d</div>}</td>
                <td className="muted">{r.PeakAt}</td>
                <td className="muted">{r.Note}</td>
              </tr>
            ))}
            {shown.length < rs.length && <tr><td colSpan={6}><button type="button" className="linkish" onClick={() => setAll(true)}>Show all {rs.length}</button></td></tr>}
          </tbody>
        );
      })}
    </table>
  );
}

function Placement({ c: all, onPick }: { c: WICandidate[]; onPick: (target: string) => void }) {
  const [more, setMore] = useState(false);
  const c = more ? all : all.slice(0, 10);
  return (<>
    <table className="plan-tbl wi-tbl">
      <thead><tr><th>#</th><th>Array or pool</th><th>Paths</th><th className="wi-r">Pool after</th><th className="wi-r">Director after</th><th className="wi-r">Port after</th><th className="wi-r">Headroom</th><th>Why</th><th /></tr></thead>
      <tbody>
        {c.map((x) => {
          const t = x.Platform === "powermax" ? x.System : `${x.System}/${x.Pool}`;
          return (
            <tr key={t}>
              <td>{x.Rank}</td>
              <td className="wi-sys" title={x.System}>{x.Platform === "powermax" ? <ArrayLink name={x.System} /> : t}</td>
              <td title={x.FitNote}><span className={`tag ${x.Fit === "both" ? "ok" : x.Fit === "n/a" ? "info" : "warn"}`}>{fitText[x.Fit]}</span></td>
              <td className="wi-r">{pct(x.CapAfter)}</td>
              <td className="wi-r">{pct(x.DirAfter)}</td>
              <td className="wi-r">{pct(x.PortAfter)}</td>
              <td className={`wi-r wi-${stateCls[x.State]}`}><b>{x.State === "nodata" ? "—" : `${x.Headroom.toFixed(0)}%`}</b></td>
              <td className="muted">{x.Why}{x.FitNote?.includes("borrowed") ? " (busy per IOPS borrowed)" : ""}</td>
              <td>{x.Platform === "powermax" && <button type="button" className="btn sm" onClick={() => onPick(x.System)}>Detail</button>}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
    {c.length < all.length && <button type="button" className="linkish" onClick={() => setMore(true)}>Show all {all.length}</button>}
  </>);
}

/** What if: pick objects and an action; SANset projects the load from 4 weeks of history. */
/** At most 3 lines of a list; the rest is one "and N more" line (12 failing sources were 12 lines). */
function capList(l: string[] | null | undefined): string[] {
  const a = l ?? [];
  return a.length > 4 ? [...a.slice(0, 3), `and ${a.length - 3} more`] : a;
}

export function WhatIfPage() {
  const [u, set] = useUrlState({ action: "move", objects: "", factor: 0, target: "", iops: 0, mbs: 0, size: 0, cluster: "", go: "" });
  const objects = u.objects ? u.objects.split(",") : [];
  const action = (actions.some(([a]) => a === u.action) ? u.action : "move") as Action;
  const req: WhatIfReq = action === "new"
    ? { Action: "new", IOPS: u.iops, MBs: u.mbs, SizeGB: u.size, Cluster: u.cluster, Target: u.target }
    : { Action: action, Objects: objects, Factor: u.factor || undefined, Target: action === "scale" ? "" : u.target };
  const [sub, setSub] = useState<WhatIfReq | null>(u.go ? req : null);
  const res = useQuery({
    queryKey: ["whatif", sub], enabled: !!sub, staleTime: 60_000, retry: false,
    queryFn: ({ signal }) => postJSON<WhatIfResp>("/api/whatif", sub, signal),
  });
  const ex = useQuery({ queryKey: ["whatif-examples"], staleTime: Infinity, queryFn: ({ signal }) => api<WhatIfExample[]>("/api/whatif/examples", signal) });
  const tq = useOptions(action === "new" ? u.cluster : u.target);
  const run = (r: WhatIfReq) => { setSub(r); set({ go: "1" }); };
  const load = (r: WhatIfReq) => {
    set({ action: r.Action, objects: (r.Objects ?? []).join(","), factor: r.Factor ?? 0, target: r.Target ?? "", iops: r.IOPS ?? 0, mbs: r.MBs ?? 0, size: r.SizeGB ?? 0, cluster: r.Cluster ?? "", go: "1" });
    setSub(r);
  };
  const ready = action === "new" ? (u.iops > 0 || u.size > 0) : objects.length > 0 && (action === "scale" || !!u.target);
  const r = res.data;
  const arrays = (tq.data ?? []).filter((o) => o.Kind === "array");
  const clusters = (tq.data ?? []).filter((o) => o.Kind === "cluster");
  return (
    <>
      <div className="st-head"><div><h1>What if</h1><Purpose /></div></div>
      <section className="pn">
        <div className="pb wi-form">
          <form onSubmit={(e) => { e.preventDefault(); if (ready) run(req); }}>
            <div className="seg sm" role="group" aria-label="Action">
              {actions.map(([a, l]) => <button key={a} type="button" aria-pressed={action === a} onClick={() => set({ action: a, go: "" })}>{l}</button>)}
            </div>
            {action !== "new" && <Picker value={objects} onChange={(v) => set({ objects: v.join(","), go: "" })} />}
            <div className="wi-fields">
              {action === "scale" && (
                <label>Load ×<select className="sel sm" value={u.factor || 1.5} onChange={(e) => set({ factor: Number(e.target.value) })}>
                  {[0.5, 0.75, 1.25, 1.5, 2, 2.5, 3].map((f) => <option key={f} value={f}>{f}</option>)}
                </select></label>
              )}
              {action === "clone" && (
                <label>Copy runs ×<select className="sel sm" value={u.factor || 1} onChange={(e) => set({ factor: Number(e.target.value) })}>
                  {[0.25, 0.5, 1, 1.5, 2].map((f) => <option key={f} value={f}>{f}</option>)}
                </select> the load</label>
              )}
              {action === "new" && <>
                <label>IOPS<input className="inp sm wi-n" type="number" min={0} value={u.iops || ""} onChange={(e) => set({ iops: Number(e.target.value) })} /></label>
                <label>MB/s<input className="inp sm wi-n" type="number" min={0} value={u.mbs || ""} onChange={(e) => set({ mbs: Number(e.target.value) })} /></label>
                <label>Size GB<input className="inp sm wi-n" type="number" min={0} value={u.size || ""} onChange={(e) => set({ size: Number(e.target.value) })} /></label>
                <label>Host cluster<input className="inp sm" list="wi-clusters" value={u.cluster} onChange={(e) => set({ cluster: e.target.value })} placeholder="for path fit" /></label>
                <datalist id="wi-clusters">{clusters.map((c) => <option key={c.System + "/" + c.Name} value={c.System ? `${c.System}/${c.Name}` : c.Name}>{c.Extra}</option>)}</datalist>
              </>}
              {action !== "scale" && <>
                <label>{action === "new" ? "Array (empty: rank all)" : "To array or pool"}
                  <input className="inp sm mono" list="wi-arrays" value={u.target} onChange={(e) => set({ target: e.target.value })} placeholder="serial, last digits, system/pool" /></label>
                <datalist id="wi-arrays">{arrays.map((a) => <option key={a.Name} value={a.Name}>{a.Extra}</option>)}</datalist>
              </>}
              <button type="submit" className="btn sm primary" disabled={!ready || res.isFetching}>{res.isFetching ? "Working…" : "Simulate"}</button>
            </div>
          </form>
          {(ex.data?.length ?? 0) > 0 && (
            <p className="wi-ex"><span className="muted">Examples:</span>{ex.data!.map((x) => <button key={x.Title} type="button" className="linkish" onClick={() => load(x.Req)}>{x.Title}</button>)}</p>
          )}
          {res.isError && <ErrLine onRetry={() => void res.refetch()}>Could not simulate: {res.error.message}</ErrLine>}
        </div>
      </section>
      {!sub && (
        <section className="pn fz-what" aria-label="What SANset projects">
          <div><b>Pool</b><span>Used % and days until full, at its growth</span></div>
          <div><b>Front end</b><span>PowerMax director and port busy at the busiest hour of the week</span></div>
          <div><b>Write pending</b><span>Share of cache, grows with the array's I/O</span></div>
          <div><b>ISLs</b><span>Both fabrics, for the hosts' paths to the array</span></div>
          <div><b>SRDF</b><span>Write MB/s the RDF links carry</span></div>
          <p className="fz-what-key"><span>From 4 weeks of history, hour by hour. No array or switch is asked.</span></p>
        </section>
      )}
      {res.isFetching && !r && <span className="skel skel-pn" style={{ height: 220, marginTop: 16 }} aria-hidden="true" />}
      {r && <Result r={r} onPick={(t) => { set({ target: t }); run({ ...req, Target: t }); }} />}
    </>
  );
}

function Result({ r, onPick }: { r: WhatIfResp; onPick: (target: string) => void }) {
  return (
    <div className="wi-out" aria-live="polite">
      <div className={`verdict ${verdictCls[r.Verdict]}`}><b>{verdictWord[r.Verdict]}</b><span>{r.VerdictText.replace(/^(Does not fit|Fits, but tight|Fits): /, "")}</span></div>
      {(r.Objects?.length ?? 0) > 0 && (
        <p className="wi-objs">
          {r.Objects!.map((o) => (
            <span key={o.Kind + o.System + o.Name} className="chip"><b>{o.Name}</b> {arrayLabel(o.System)} · {bytes(o.Alloc)}{o.PeakIOPS != null ? ` · ${num(Math.round(o.PeakIOPS))} IOPS` : ""}{o.PeakMBs != null ? ` · ${num(Math.round(o.PeakMBs))} MB/s` : ""}{o.Hosts ? ` · ${o.Hosts} hosts` : ""}</span>
          ))}
          {r.Resolved?.map((x) => <span key={x} className="note"> {x}</span>)}
        </p>
      )}
      {((r.NotCounted?.length ?? 0) > 0 || (r.Errors?.length ?? 0) > 0) && (
        <section className="pn wi-caveats" aria-label="Not counted"><div className="pb">
          <ul className="wi-list">{capList(r.Errors).map((x) => <li key={x} className="crit">{x}</li>)}{capList(r.NotCounted).map((x) => <li key={x}>{x}</li>)}</ul>
        </div></section>
      )}
      {(r.Arrays?.length ?? 0) > 0 && <div className="wi-cards">{r.Arrays!.map((a) => <ArrayCard key={a.System + a.Pool} a={a} lim={r.Limits} />)}</div>}
      {(r.Placement?.length ?? 0) > 0 && (
        <section className="pn"><div className="ph"><h2>Where it fits best</h2><span className="note">{(r.Ms / 1000).toFixed(1)} s</span></div>
          <div className="pb scroll"><WhatIfScope s={r.Scope} /><Placement c={r.Placement!} onPick={onPick} /></div></section>
      )}
      {(r.DSClusters?.length ?? 0) > 0 && (
        <section className="pn"><div className="ph"><h2>Datastore clusters in this vCenter</h2></div>
          <div className="pb scroll"><WhatIfDSClusters c={r.DSClusters!} /></div></section>
      )}
      {r.Rows.length > 0 && (
        <section className="pn"><div className="ph"><h2>Before and after</h2><span className="note">busiest hour of the week · {(r.Ms / 1000).toFixed(1)} s</span></div>
          <div className="pb scroll"><Rows rows={r.Rows} /></div></section>
      )}
      <details className="pn wi-model"><summary>How SANset worked this out</summary><ul className="wi-list">{r.Model.map((x) => <li key={x}>{x}</li>)}</ul></details>
    </div>
  );
}
