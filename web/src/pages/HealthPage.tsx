import "./storage.css";
import { ErrText } from "../components/ErrText";
import "./report.css";
import "./fabric.css";
import { Fragment } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { keepPreviousData, useQueries, useQuery } from "@tanstack/react-query";
import { api, errorText, arrayHref, arrayLabel, healthCats, healthPath, num, qs, type HealthKind, type HealthResp, type HealthScore } from "../api";
import { ErrLine, Failed, Loading } from "../components/Status";
import { TriageBadges } from "../components/Triage";
import { FilterInput } from "../components/FilterInput";
import { Purpose } from "../components/Purpose";
import { hasPlatform, usePresent } from "../components/present";
import { setFilters } from "../components/urlState";
import { NetAppPressure } from "../components/NetAppPressure";

const PAGE = 50;

const kindLabel: Record<string, string> = { powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp", switch: "Switch", host: "ESXi host" };
const sevLabel: Record<string, string> = { crit: "Critical", warn: "Warning", info: "Info" };

// Short tile titles: the long API labels ("PowerFlex systems") wrap at laptop width.
const tileLabel: Record<string, string> = { powermax: "PowerMax", powerflex: "PowerFlex", netapp: "NetApp", switch: "Switches", host: "ESXi hosts" };
const kinds = ["powermax", "powerflex", "netapp", "switch", "host"] as const;

// Arrays have their own page (/arrays/<name>).
const isArrayKind = (k: string) => k === "powermax" || k === "powerflex" || k === "netapp";

// Display name: PowerMax serials as everywhere else (PowerMax 000120000597), the vCenter prefix off host names (shown beside).
function shortName(o: Pick<HealthScore, "Kind" | "Name" | "Label">): string {
  const kl = kindLabel[o.Kind];
  // "PowerMax 000197900597" under Kind "PowerMax": drop the repeated kind.
  const lbl = kl && o.Label.startsWith(kl + " ") ? o.Label.slice(kl.length + 1) : o.Label;
  return arrayLabel(lbl);
}

// Sortable columns: server sort key and the direction its first click means (worst score, most issues first).
const sortCols: Record<string, { label: string; desc: boolean; num?: boolean }> = {
  score: { label: "Score", desc: false },
  name: { label: "Name", desc: false },
  kind: { label: "Kind", desc: false },
  issues: { label: "Issues", desc: true, num: true },
};

function Tile({ k, low, on, click }: { k: HealthKind; low?: HealthScore; on: boolean; click: () => void }) {
  const color = !k.Total ? "" : k.Poor ? "poor" : k.Fair ? "fair" : "good";
  // Name the lowest object so the tile answers "which one" without a click.
  // The tile already says PowerMax: the serial alone fits a laptop-width tile (full name in the hover title).
  const lowName = low && low.Score === k.Lowest ? shortName(low).replace(/^PowerMax /, "") : "";
  return (
    <button type="button" className={`pn rp-tile hs-tile${on ? " on" : ""}`} aria-pressed={on} onClick={click} disabled={!k.Total} title={lowName ? `${k.Label}: lowest ${shortName(low!)} (${k.Lowest})` : k.Label}>
      <span className="rp-t">{tileLabel[k.Kind] ?? k.Label}</span>
      <span className="hs-low"><b className={`hs-${color}`}>{k.Lowest ?? "–"}</b><small>{lowName || (k.Total ? "lowest" : "")}</small></span>
      {k.Total ? (
        <>
          <small><span className={k.Poor ? "hs-n poor" : "hs-n"}>{num(k.Poor)} poor</span> · <span className={k.Fair ? "hs-n fair" : "hs-n"}>{num(k.Fair)} fair</span></small>
          <small>{num(k.Total)} scored{k.Uncertain ? ` · ${num(k.Uncertain)} uncertain` : ""}</small>
        </>
      ) : <small>none known</small>}
    </button>
  );
}

function Drill({ o }: { o: HealthScore }) {
  const q = useQuery({ queryKey: ["healthscore", o.Kind, o.Name], queryFn: ({ signal }) => api<HealthScore>(healthPath(o.Kind, o.Name), signal) });
  if (q.isPending) return <div className="hs-drill" aria-busy="true"><span className="skel" style={{ width: 420, maxWidth: "100%" }} /><span className="skel" style={{ width: 280, maxWidth: "100%" }} /></div>;
  if (q.isError) return <ErrLine onRetry={() => void q.refetch()}>Could not load: {errorText(q.error)}.</ErrLine>;
  const d = q.data;
  return (
    <div className="hs-drill">
      <div className="hs-cats">
        {d.Categories.map((c) => (
          <span key={c.Name} className={`hs-cat ${c.Issues ? (c.Score >= 95 ? "good" : c.Score >= 71 ? "fair" : "poor") : ""}`}>
            {healthCats[c.Name]} {c.NotRead ? <b title="Nothing of this kind is read for it: no score, not a finding">not read</b> : <b>{c.Score}</b>}
          </span>
        ))}
      </div>
      {d.Uncertain && <p className="note warn">Uncertain: {d.Note}</p>}
      <p className="note">Findings snoozed or on an object in a maintenance window do not count (Setup checks).</p>
      {!d.Deductions?.length ? <p className="note">No open issue.</p> : (
        <table className="fixed hs-ded">
          <thead><tr><th>Points</th><th>Severity</th><th>Category</th><th>Issue</th><th /></tr></thead>
          <tbody>
            {d.Deductions.map((x, i) => (
              <tr key={i}>
                <td className="r">−{x.Points}</td>
                <td><span className={`tag ${x.Severity}`}>{sevLabel[x.Severity]}</span></td>
                <td>{healthCats[x.Category]}</td>
                <td><b>{x.Title}</b> <TriageBadges st={x.Triage} /><div className="note">{x.Detail}</div></td>
                <td className="r">{x.Link ? <Link className="btn xs" to={x.Link}>Show</Link> : null}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}

// Health: a 0-100 score per array, switch and host from SANset's own findings, worst first.
export function HealthPage() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const color = sp.get("color") ?? "";
  const text = sp.get("q") ?? "";
  const open = sp.get("open") ?? "";
  const offset = Number(sp.get("offset") ?? 0) || 0;
  const sort = sp.get("sort") ?? "";
  const set = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    if (!("offset" in kv)) n.delete("offset");
    setFilters(setSp, sp, n);
  };
  const present = usePresent();
  const url = `/api/health/scores${qs({ kind, color, q: text, sort, offset, limit: PAGE })}`;
  // The lowest object of each kind for the tiles: one tiny cached call per kind.
  const lows = useQueries({
    queries: kinds.map((k) => {
      const u = `/api/health/scores${qs({ kind: k, sort: "score", limit: 1 })}`;
      return { queryKey: ["health", u], queryFn: ({ signal }: { signal: AbortSignal }) => api<HealthResp>(u, signal), staleTime: 60_000, refetchInterval: 60_000 };
    }),
  });
  const q = useQuery({ queryKey: ["health", url], queryFn: ({ signal }) => api<HealthResp>(url, signal), refetchInterval: 60_000, placeholderData: keepPreviousData });
  // The title stays put while the scores load or fail, as on every other page.
  const head = (sub: string, how?: HealthResp["Points"]) => (
    <div className="st-head">
      <div><h1>Health scores{sub && <small>{sub}</small>}</h1><Purpose /></div>
      {how && (
        <details className="fz-how hs-how">
          <summary>How it's scored</summary>
          <p>
            Each array, switch and host starts at 100 per category. An open issue takes {how.crit} (critical), {how.warn} (warning) or {how.info} (info).
            The score is the worst category: good 95 and up, fair 71 to 94, poor 70 or less. Stale data marks a score with "?". It never lowers it.
          </p>
        </details>
      )}
    </div>
  );
  if (q.isPending) return <>{head("")}<Loading what="health scores" /></>;
  if (q.isError) return <>{head("")}<Failed error={q.error} onRetry={() => q.refetch()} /></>;
  const d = q.data;
  const poor = d.Kinds.reduce((n, k) => n + k.Poor, 0);
  // Colour counts follow the kind tile: "Poor 21" when ESXi hosts is picked.
  const ks = kind ? d.Kinds.filter((k) => k.Kind === kind) : d.Kinds;
  const byColor: Record<string, number> = {
    "": ks.reduce((n, k) => n + k.Total, 0),
    poor: ks.reduce((n, k) => n + k.Poor, 0),
    fair: ks.reduce((n, k) => n + k.Fair, 0),
    good: ks.reduce((n, k) => n + k.Good, 0),
  };
  // Default order is worst score first ("score" ascending); "-key" reverses a column's first-click direction.
  const sk = sort.replace(/^-/, "") || "score";
  const th = (k: string) => {
    const c = sortCols[k];
    const on = sk === k;
    const desc = on ? c.desc !== sort.startsWith("-") : c.desc;
    return (
      <th className={c.num ? "r" : undefined} aria-sort={on ? (desc ? "descending" : "ascending") : undefined}>
        <button type="button" className={on ? "on" : undefined} title={`Sort by ${c.label.toLowerCase()}`}
          onClick={() => set({ sort: on && !sort.startsWith("-") ? `-${k}` : k === "score" ? "" : k })}>
          {c.label}<span className="sortmark" aria-hidden="true">{on ? (desc ? "↓" : "↑") : "↕"}</span>
        </button>
      </th>
    );
  };
  return (
    <>
      {head(poor ? `${num(poor)} scored poor (70 or less)` : "nothing scored poor", d.Points)}
      {d.Errors.length ? <p className="note warn">Some inputs were not read: <ErrText list={d.Errors} /></p> : null}
      <div className="hs-tiles">
        {d.Kinds.filter((k) => hasPlatform(present, k.Kind)).map((k) => <Tile key={k.Kind} k={k} low={lows[kinds.indexOf(k.Kind as (typeof kinds)[number])]?.data?.Scores[0]} on={kind === k.Kind} click={() => set({ kind: kind === k.Kind ? "" : k.Kind })} />)}
      </div>
      <div className="rp-tools">
        <div className="seg sm" role="group" aria-label="Colour">
          {["", "poor", "fair", "good"].map((c) => (
            <button key={c} type="button" aria-pressed={color === c} onClick={() => set({ color: c })}>{c ? c[0].toUpperCase() + c.slice(1) : "All"}<small>{num(byColor[c])}</small></button>
          ))}
        </div>
        <FilterInput className="inp search" aria-label="Filter" value={text} placeholder="Name or issue" onCommit={(v) => set({ q: v })} />
        {kind || color || text ? <button type="button" className="btn xs" onClick={() => set({ kind: "", color: "", q: "" })}>Clear</button> : null}
        <span className="note">Click a row to see its issues.</span>
      </div>
      {!d.Scores.length ? (
        <section className="pn rp-empty hs-empty">
          <p>Nothing matches.</p>
          {(kind || color || text) && <button type="button" className="btn xs" onClick={() => set({ kind: "", color: "", q: "" })}>Clear filters</button>}
        </section>
      ) : (
        <section className="pn fadein" aria-label="Scores">
          <table className="fixed hs-tbl" style={{ opacity: q.isPlaceholderData ? 0.5 : 1 }}>
            <thead><tr>{th("score")}{th("name")}{th("kind")}<th title="The category with the lowest score: performance, configuration, components, data protection…">Worst area</th><th>Top issue</th>{th("issues")}</tr></thead>
            <tbody>
              {d.Scores.map((o) => {
                const id = `${o.Kind}/${o.Name}`;
                const isOpen = open === o.Name;
                const toggle = () => set({ open: isOpen ? "" : o.Name, offset: offset ? String(offset) : "" });
                const kl = kindLabel[o.Kind];
                const lbl = shortName(o);
                return (
                  <Fragment key={id}>
                    <tr
                      className={`hs-row${isOpen ? " on" : ""}`}
                      tabIndex={0}
                      aria-expanded={isOpen}
                      onClick={toggle}
                      onKeyDown={(e) => { if (e.target === e.currentTarget && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); toggle(); } }}
                    >
                      <td><span className={`hs-score ${o.Color}`} title={o.Uncertain ? `Uncertain: ${o.Note}` : undefined}>{o.Score}{o.Uncertain ? <small>?</small> : null}</span></td>
                      <td title={o.Name}><span className="hs-chev" aria-hidden="true">›</span>{o.Link || isArrayKind(o.Kind) ? <Link to={o.Link || arrayHref(o.Name)} onClick={(e) => e.stopPropagation()}>{lbl}</Link> : <span className="hs-nm">{lbl}</span>}{o.Kind === "host" ? <small className="note"> {o.Name.split("/")[0]}</small> : null}</td>
                      <td>{kl}</td>
                      <td>{o.Worst ? healthCats[o.Worst] : "–"}</td>
                      <td title={o.Top || undefined}>{o.Top || "–"}</td>
                      <td className="r">{o.Issues ? num(o.Issues) : "–"}</td>
                    </tr>
                    {isOpen && <tr className="hs-open"><td colSpan={6}><Drill o={o} /></td></tr>}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
        </section>
      )}
      {d.Total > PAGE && (
        <div className="st-foot">
          <span>{num(offset + 1)} to {num(offset + d.Scores.length)} of {num(d.Total)}</span>
          <span style={{ display: "flex", gap: 6 }}>
            <button type="button" className="btn xs" disabled={offset === 0} onClick={() => set({ offset: String(Math.max(0, offset - PAGE)) })}>Previous</button>
            <button type="button" className="btn xs" disabled={offset + PAGE >= d.Total} onClick={() => set({ offset: String(offset + PAGE) })}>Next</button>
          </span>
        </div>
      )}
      {hasPlatform(present, "netapp") && (!kind || kind === "netapp") && <NetAppPressure />}
    </>
  );
}
