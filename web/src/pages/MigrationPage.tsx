import "./storage.css";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ApiError, api, arrayLabel, enc, errorText, fmtTime, migDone, num, postJSON, qs, refLink,
  type ArraysResp, type LatStats, type MigArray, type MigListResp, type MigPoint, type MigStatus, type MigVMRow, type Migration,
} from "../api";
import { withSite } from "../site";
import { csvName, download } from "../csv";
import { useUrlState } from "../components/urlState";
import { ErrLine, Failed, Loading } from "../components/Status";
import { Purpose } from "../components/Purpose";
import { FilterInput } from "../components/FilterInput";
import { SortTh } from "../components/SortTh";
import { EmptyIcon } from "../components/PagedTable";

const stateWord: Record<string, string> = { old: "Still on old", moved: "Moved", split: "Split", gone: "Gone" };
const stateTone: Record<string, string> = { old: "warn", moved: "good", split: "crit", gone: "" };
const pathWord: Record<string, string> = { ok: "OK", warn: "Check", crit: "Bad", unknown: "Unknown" };
const SHOWS = [["all", "All"], ["old", "Still on old"], ["split", "Split"], ["moved", "Moved"], ["slower", "Slower after"], ["paths", "Path problems"], ["gone", "Gone"]] as const;

const arrWords = (l: MigArray[]) => l.map((a) => arrayLabel(a.Name)).join(", ");
const ms = (v: number) => (v >= 10 ? v.toFixed(0) : v.toFixed(1));
const latWords = (l?: LatStats) => (l ? `${ms(l.Median)} / ${ms(l.P95)} ms` : "");

/** Every saved migration with its progress, and a form to name a new one. docs/migration.md. */
export function MigrationList() {
  const q = useQuery({ queryKey: ["migrations"], queryFn: ({ signal }) => api<MigListResp>("/api/migrations", signal), refetchInterval: 300_000 });
  const [adding, setAdding] = useState(false);
  if (q.isPending) return <Loading what="the migrations" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const rows = q.data.Migrations;
  return (
    <div className="ar mg">
      <div className="ar-head">
        <h1>Migrations<small>{num(rows.length)} saved</small></h1>
        <div className="ar-acts"><button type="button" className="btn sm" onClick={() => setAdding((v) => !v)}>{adding ? "Close" : "New migration"}</button></div>
        <Purpose text="Name the old and the new arrays. SANset shows which VMs and OpenShift volumes are still on the old ones, which moved, and if they are slower after the move." />
      </div>
      {adding && <NewMigration onDone={() => setAdding(false)} />}
      {rows.length === 0 ? <div className="empty empty-row"><EmptyIcon /><span>No migration yet. Name the old and new arrays with <button type="button" className="linkish" onClick={() => setAdding(true)}>New migration</button>.</span></div> : (
        <section className="pn">
          <div className="scroll"><table className="st-tbl st-1l">
            <thead><tr><th>Migration</th><th>Old</th><th>New</th><th className="n">VMs</th><th className="n">Moved</th><th className="n">Still on old</th><th className="n">Split</th><th className="n">Slower</th><th>Started</th></tr></thead>
            <tbody>{rows.map((m) => (
              <tr key={m.ID}>
                <td><Link to={`/migrations/${enc(m.ID)}`}>{m.Name}</Link>{m.Error ? <span className="sub crit">{m.Error}</span> : null}</td>
                <td>{arrWords(m.Old)}</td><td>{arrWords(m.New)}</td>
                <td className="n">{num(m.Counts.VMs)}</td>
                <td className="n">{num(m.Counts.Moved)} <span className="muted">{Math.round(migDone(m.Counts) * 100)}%</span></td>
                <td className={`n ${m.Counts.Old ? "warn" : ""}`}>{num(m.Counts.Old)}</td>
                <td className={`n ${m.Counts.Split ? "crit" : ""}`}>{num(m.Counts.Split)}</td>
                <td className={`n ${m.Counts.Slower ? "crit" : ""}`}>{num(m.Counts.Slower)}</td>
                <td>{fmtTime(m.Created)}<span className="sub">{m.By}</span></td>
              </tr>))}</tbody>
          </table></div>
        </section>
      )}
      <p className="note">Saved in SANset's own settings ({q.data.Where}). SANset changes nothing on the arrays.</p>
    </div>
  );
}

function NewMigration({ onDone }: { onDone: () => void }) {
  const qc = useQueryClient();
  const nav = useNavigate();
  const arrays = useQuery({ queryKey: ["arrays", "all"], queryFn: ({ signal }) => api<ArraysResp>(`/api/arrays${qs({ limit: 500 })}`, signal) });
  const [name, setName] = useState("");
  const [old, setOld] = useState<string[]>([]);
  const [nw, setNw] = useState<string[]>([]);
  const save = useMutation({
    mutationFn: () => {
      const pick = (keys: string[]) => keys.map((k) => { const [Platform, ...n] = k.split("/"); return { Platform, Name: n.join("/") }; });
      return postJSON<Migration>("/api/migrations", { Name: name.trim(), Old: pick(old), New: pick(nw) });
    },
    onSuccess: (m) => { void qc.invalidateQueries({ queryKey: ["migrations"] }); onDone(); nav(`/migrations/${enc(m.ID)}`); },
  });
  const list = arrays.data?.Arrays ?? [];
  const opts = list.map((a) => ({ key: `${a.Platform}/${a.Name}`, label: `${a.Label || arrayLabel(a.Name)} (${a.Platform})` }));
  const multi = (v: string[], set: (v: string[]) => void, label: string) => (
    <label className="mg-pick">{label}
      <select multiple size={Math.min(8, Math.max(3, opts.length))} value={v} onChange={(e) => set(Array.from(e.target.selectedOptions, (o) => o.value))}>
        {opts.map((o) => <option key={o.key} value={o.key}>{o.label}</option>)}
      </select>
    </label>
  );
  return (
    <section className="pn mg-new">
      <div className="ph"><h2>New migration</h2></div>
      <form className="pb mg-form" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
        <label className="mg-pick">Name<input className="inp" value={name} maxLength={80} required onChange={(e) => setName(e.target.value)} placeholder="Web farm to the new PowerMax" /></label>
        {arrays.isError ? <ErrLine onRetry={() => void arrays.refetch()}>Could not list the arrays: {errorText(arrays.error)}</ErrLine> : (
          <>{multi(old, setOld, "Old arrays")}{multi(nw, setNw, "New arrays")}</>
        )}
        <div className="mg-go">
          <button type="submit" className="btn" disabled={save.isPending || !name.trim() || !old.length || !nw.length}>Save</button>
          <span className="note">The VMs on the old arrays now are the ones to move. Hold Ctrl to pick more than one.</span>
        </div>
        {save.isError && <ErrLine>{errorText(save.error)}</ErrLine>}
      </form>
    </section>
  );
}

/** One migration: who is still on the old arrays, who moved, paths and latency after the move. */
export function MigrationPage() {
  const { id = "" } = useParams();
  const qc = useQueryClient();
  const nav = useNavigate();
  const [{ show, cluster, f, sort, offset }, set] = useUrlState({ show: "all", cluster: "", f: "", sort: "", offset: "0" });
  const off = Math.max(0, Number(offset) || 0);
  const limit = 50;
  const q = useQuery({
    queryKey: ["migration", id, show, cluster, f, sort, off],
    queryFn: ({ signal }) => api<MigStatus>(`/api/migrations/${enc(id)}${qs({ show: show === "all" ? "" : show, cluster, q: f, sort, offset: off, limit })}`, signal),
    placeholderData: keepPreviousData,
    refetchInterval: 300_000,
  });
  const del = useMutation({
    mutationFn: async () => {
      const r = await fetch(withSite(`/api/migrations/${enc(id)}`), { method: "DELETE" });
      if (!r.ok) throw new ApiError(r.status, (await r.json().catch(() => ({}))).Error ?? `HTTP ${r.status}`);
    },
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["migrations"] }); nav("/migrations"); },
  });
  const csv = useMutation({
    mutationFn: async () => {
      const r = await fetch(withSite(`/api/migrations/${enc(id)}/csv`));
      if (!r.ok) throw new ApiError(r.status, `HTTP ${r.status}`);
      download(csvName(`sanset-migration-${id}`), "\uFEFF" + (await r.text()).replace(/^\uFEFF/, ""));
    },
  });
  if (q.isPending) return <Loading what="the migration" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  const c = d.Counts;
  const m = d.Migration;
  const go = (p: Record<string, string>) => set({ ...p, offset: "0" });
  return (
    <div className="ar mg">
      <Link className="ar-back" to="/migrations">‹ Migrations</Link>
      <div className="ar-head">
        <h1>{m.Name}<small>{arrWords(m.Old)} → {arrWords(m.New)}</small></h1>
        <div className="ar-acts">
          {m.Old.map((a) => <Link key={a.Name} className="btn sm" to={`/arrays/${enc(a.Name)}/decommission${qs({ platform: a.Platform })}`}>Decommission check {arrayLabel(a.Name)}</Link>)}
          <button type="button" className="btn sm" disabled={csv.isPending} onClick={() => csv.mutate()}>Export CSV</button>
          <button type="button" className="btn sm" disabled={del.isPending} onClick={() => { if (confirm(`Delete the migration ${m.Name}? Only SANset's note of it goes.`)) del.mutate(); }}>Delete</button>
        </div>
        <Purpose text={`VMs and OpenShift volumes on the old arrays on ${fmtTime(d.Start)} and where they are now. After a VM moves: are its paths on the new array healthy, and is it slower than before (same hours of the week)?`} />
      </div>
      {csv.isError && <ErrLine>{errorText(csv.error)}</ErrLine>}
      {del.isError && <ErrLine>{errorText(del.error)}</ErrLine>}
      {d.Errors.map((e) => <ErrLine key={e}>{e}</ErrLine>)}
      <div className="st-kpis ar-kpis">
        <Kpi head="Moved" n={c.Moved} sub={`of ${num(c.VMs)} VMs · ${Math.round(migDone(c) * 100)}%`} on={show === "moved"} go={() => go({ show: "moved" })} />
        <Kpi head="Still on old" n={c.Old} tone="warn" sub="all disks on old" on={show === "old"} go={() => go({ show: "old" })} />
        <Kpi head="Split" n={c.Split} tone="crit" sub="disks on both" on={show === "split"} go={() => go({ show: "split" })} />
        <Kpi head="Slower after" n={c.Slower} tone="crit" sub={`of ${num(c.Compared)} compared`} on={show === "slower"} go={() => go({ show: "slower" })} />
        <Kpi head="Path problems" n={c.PathBad} tone="warn" sub="on the new array" on={show === "paths"} go={() => go({ show: "paths" })} />
        <Kpi head="OpenShift PVs" n={c.PVOld} tone="warn" sub={`${num(c.PVNew)} of ${num(c.PVs)} moved`} on={false} go={() => document.getElementById("mg-pvs")?.scrollIntoView()} />
      </div>
      <Progress pts={d.Progress} from={d.HistoryFrom} />
      {d.Groups.length > 0 && (
        <section className="pn">
          <div className="ph"><h2>By cluster and owner<span className="count">{num(d.Groups.length)}</span></h2></div>
          <div className="scroll"><table className="st-tbl st-1l">
            <thead><tr><th>Cluster</th><th>Owner</th><th className="n">Total</th><th className="n">Moved</th><th className="n">Still on old</th><th className="n">Split</th><th className="n">Slower</th><th className="n">Path problems</th><th>Done</th></tr></thead>
            <tbody>{d.Groups.map((g) => (
              <tr key={g.Kind + g.Cluster + g.Owner}>
                <td><button type="button" className="linkish" onClick={() => go({ cluster: g.Cluster })}>{g.Cluster}</button>{g.Kind === "pv" ? <span className="sub">OpenShift</span> : null}</td>
                <td>{g.Owner}</td><td className="n">{num(g.Total)}</td><td className="n">{num(g.Moved)}</td>
                <td className={`n ${g.Old ? "warn" : ""}`}>{num(g.Old)}</td><td className={`n ${g.Split ? "crit" : ""}`}>{num(g.Split)}</td>
                <td className={`n ${g.Slower ? "crit" : ""}`}>{num(g.Slower)}</td><td className={`n ${g.PathBad ? "warn" : ""}`}>{num(g.PathBad)}</td>
                <td><span className="mg-bar" aria-label={`${Math.round(g.Done * 100)}% done`}><i style={{ width: `${Math.round(g.Done * 100)}%` }} /></span> {Math.round(g.Done * 100)}%</td>
              </tr>))}</tbody>
          </table></div>
        </section>
      )}
      <section className="pn">
        <div className="ph tabbed">
          <div className="tabs" role="tablist" aria-label="Which VMs">
            {SHOWS.map(([k, w]) => <button key={k} type="button" role="tab" aria-selected={show === k} onClick={() => go({ show: k })}>{w}</button>)}
          </div>
          <div className="tools">
            {cluster && <button type="button" className="btn sm" onClick={() => go({ cluster: "" })}>Cluster {cluster} ×</button>}
            <FilterInput className="inp sm" type="search" placeholder="VM, host, owner" aria-label="Filter the VMs" value={f} onCommit={(v) => go({ f: v })} />
          </div>
        </div>
        {d.Rows.length === 0 ? <div className="empty">No VM here.</div> : (
          <div className="scroll"><table className="st-tbl st-1l">
            <thead><tr>
              <SortTh id="name" sort={sort} onSort={(s) => go({ sort: s })}>VM</SortTh>
              <SortTh id="cluster" sort={sort} onSort={(s) => go({ sort: s })}>Cluster</SortTh>
              <SortTh id="state" sort={sort} onSort={(s) => go({ sort: s })}>Where</SortTh>
              <SortTh id="moved" sort={sort} onSort={(s) => go({ sort: s })} first="-">Moved</SortTh>
              <th>Paths on new</th>
              <th className="n" title="Write latency, median / p95, same hours of the week before the move">Before</th>
              <SortTh id="after" sort={sort} onSort={(s) => go({ sort: s })} first="-" className="n">After</SortTh>
              <th>Owner</th>
            </tr></thead>
            <tbody>{d.Rows.map((r) => <VMRow key={r.VC + r.Name} r={r} />)}</tbody>
          </table></div>
        )}
        <div className="st-foot">
          <span>{num(d.Total)} VMs{d.Total > limit ? ` · ${num(off + 1)}–${num(Math.min(d.Total, off + limit))}` : ""}</span>
          {d.Total > limit && (
            <span className="mg-pager">
              <button type="button" className="btn sm" disabled={off === 0} onClick={() => set({ offset: String(Math.max(0, off - limit)) })}>Previous</button>
              <button type="button" className="btn sm" disabled={off + limit >= d.Total} onClick={() => set({ offset: String(off + limit) })}>Next</button>
            </span>
          )}
        </div>
      </section>
      <section className="pn" id="mg-pvs">
        <div className="ph"><h2>OpenShift volumes<span className="count">{num(d.PVTotal)}</span></h2></div>
        {d.PVs.length === 0 ? <div className="empty">No OpenShift volume was on the old arrays.</div> : (
          <div className="scroll"><table className="st-tbl st-1l">
            <thead><tr><th>Claim</th><th>Cluster</th><th>PV</th><th>Where</th><th>Array now</th><th>Owner</th></tr></thead>
            <tbody>{d.PVs.map((p) => (
              <tr key={p.Cluster + p.Name}><td>{p.Namespace ? `${p.Namespace}/` : ""}{p.Claim}</td><td>{p.Cluster}</td><td>{p.Name}</td>
                <td className={stateTone[p.State] ?? ""}>{stateWord[p.State] ?? p.State}</td><td>{p.Array ? arrayLabel(p.Array.replace(/^[^/]*\//, "")) : ""}</td><td>{p.Owner}</td></tr>))}</tbody>
          </table></div>
        )}
      </section>
      {d.Notes.map((n) => <p key={n} className="note">{n}</p>)}
      <p className="note">Slower after: median or p95 write latency at least {d.SlowRatio}× before and more than 1 ms (median) or 2 ms (p95) worse. As of {fmtTime(d.At)}.</p>
    </div>
  );
}

function VMRow({ r }: { r: MigVMRow }) {
  return (
    <tr className={r.Slower ? "mg-slow" : undefined}>
      <td><Link to={refLink("vm", `${r.VC}/${r.Name}`)}>{r.Name}</Link><span className="sub">{r.VC}</span></td>
      <td>{r.Cluster}<span className="sub"><Link to={refLink("host", `${r.VC}/${r.Host}`)}>{r.Host}</Link></span></td>
      <td className={stateTone[r.State] ?? ""}>{stateWord[r.State] ?? r.State}{r.State === "split" ? <span className="sub">{num(r.OldDevices)} old, {num(r.NewDevices)} new</span> : null}</td>
      <td>{r.MovedAt ? fmtTime(r.MovedAt) : ""}{r.MovedAfter ? <span className="sub">{r.MovedAfter}</span> : null}</td>
      <td className={r.PathState === "crit" ? "crit" : r.PathState === "warn" ? "warn" : ""} title={r.PathNote}>
        {r.PathState ? pathWord[r.PathState] ?? r.PathState : ""}{r.PathNote ? <span className="sub">{r.PathNote}</span> : null}
      </td>
      <td className="n">{latWords(r.Before)}</td>
      <td className={`n ${r.Slower ? "crit" : ""}`} title={r.LatNote}>
        {latWords(r.After)}{r.Slower ? <span className="sub">slower{r.Layer ? `: ${r.Layer}` : ""}</span> : !r.After && r.LatNote ? <span className="sub">{r.LatNote}</span> : null}
        {r.Slower && r.LayerText ? <span className="sub mg-layer">{r.LayerText}</span> : null}
      </td>
      <td>{r.Owner}</td>
    </tr>
  );
}

function Kpi({ head, n, sub, tone = "", on, go }: { head: string; n: number; sub: string; tone?: string; on: boolean; go: () => void }) {
  return (
    <button type="button" className={`kpi ${n ? tone : ""}`} aria-pressed={on} onClick={go}>
      <small className="ar-kh">{head}</small><b>{num(n)}</b><span>{sub}</span>
    </button>
  );
}

/** Moved, split and still-on-old VMs per day, as stacked bars. */
function Progress({ pts, from }: { pts: MigPoint[]; from?: string }) {
  if (pts.length < 2) return null;
  const W = 640, H = 120, top = Math.max(1, ...pts.map((p) => p.Old + p.Moved + p.Split + p.Gone));
  const bw = W / pts.length;
  const y = (v: number) => (v / top) * (H - 16);
  return (
    <section className="pn">
      <div className="ph"><h2>Progress</h2><div className="tools"><span className="legend"><i className="mg-k mg-moved" />Moved <i className="mg-k mg-split" />Split <i className="mg-k mg-old" />Still on old</span></div></div>
      <div className="pb">
        <svg className="mg-chart" viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`Moved VMs went from ${pts[0].Moved} to ${pts[pts.length - 1].Moved}`}>
          {pts.map((p, i) => {
            const x = i * bw + 2, w = Math.max(1, bw - 4);
            const hm = y(p.Moved), hs = y(p.Split), ho = y(p.Old);
            return (
              <g key={p.At}>
                <title>{`${fmtTime(p.At)}: ${p.Moved} moved, ${p.Split} split, ${p.Old} on old`}</title>
                <rect className="mg-moved" x={x} y={H - 14 - hm} width={w} height={hm} />
                <rect className="mg-split" x={x} y={H - 14 - hm - hs} width={w} height={hs} />
                <rect className="mg-old" x={x} y={H - 14 - hm - hs - ho} width={w} height={ho} />
              </g>
            );
          })}
          <text x={2} y={H - 2} className="mg-ax">{fmtTime(pts[0].At).slice(0, 10)}</text>
          <text x={W - 2} y={H - 2} className="mg-ax" textAnchor="end">{fmtTime(pts[pts.length - 1].At).slice(0, 10)}</text>
        </svg>
        {from && <p className="note">From SANset's own history, kept since {fmtTime(from)}.</p>}
      </div>
    </section>
  );
}
