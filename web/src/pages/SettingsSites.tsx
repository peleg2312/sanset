// Settings > Sites (docs/sites.md): add, rename and delete sites, their name
// patterns, and each source's site, with a preview of where every vCenter,
// array, switch, OpenShift cluster and UCS domain lands. Mirrors
// internal/api/settings_sites.go.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, num } from "../api";
import { useUnsaved } from "./useUnsaved";

export type SiteSetting = { name: string; match?: string[] };
type SrcLite = { name: string; type: string; site?: string };
export type SiteObject = { Kind: string; Name: string; Source: string; Site: string; How: string };
export type SitesValue = { sites: SiteSetting[]; renamed?: Record<string, string>; sources?: Record<string, string> };

const KINDS: [string, string][] = [["vcenter", "vCenters"], ["array", "PowerMax"], ["ontap", "ONTAP"], ["pflex", "PowerFlex"], ["switch", "Switches"], ["ocp", "OpenShift"], ["ucs", "UCS"]];

const TYPE: Record<string, string> = { aria: "Aria", unisphere: "Unisphere", mds: "Cisco MDS", powerflex: "PowerFlex", openshift: "OpenShift", ucs: "UCS", kuparashit: "kuparashit", vcenter: "vCenter", vast: "VAST" };

type Row = { name: string; was: string; match: string };
type Draft = { rows: Row[]; src: Record<string, string> };

/** A shell glob as Go's path.Match reads it, any case. */
function globRe(p: string): RegExp | null {
  let re = "";
  for (let i = 0; i < p.length; i++) {
    const c = p[i];
    if (c === "*") re += "[^/]*";
    else if (c === "?") re += "[^/]";
    else if (c === "[") {
      const j = p.indexOf("]", i + 1);
      if (j < 0) return null;
      re += "[" + p.slice(i + 1, j).replace(/^\^/, "^").replace(/\\/g, "\\\\") + "]";
      i = j;
    } else re += c.replace(/[.+^${}()|\\]/g, "\\$&");
  }
  try { return new RegExp("^" + re + "$", "i"); } catch { return null; }
}

const pats = (m: string) => m.split(/[\s,]+/).map((x) => x.trim()).filter(Boolean);

function fromServer(sites: SiteSetting[], sources: SrcLite[]): Draft {
  return {
    rows: sites.map((s) => ({ name: s.name, was: s.name, match: (s.match ?? []).join(", ") })),
    src: Object.fromEntries(sources.map((s) => [s.name, s.site ?? ""])),
  };
}

export function SitesTab({ sites, sources, ro, save, reset, Bar }: {
  sites: SiteSetting[]; sources: SrcLite[]; ro: boolean; save: (v: SitesValue) => Promise<boolean>; reset: ReactNode;
  Bar: (p: { dirty: boolean; busy: boolean; onSave: () => void; onDiscard: () => void; what: string }) => ReactNode;
}) {
  const server = useMemo(() => fromServer(sites, sources), [sites, sources]);
  const [d, setD] = useState<Draft>(server);
  const [busy, setBusy] = useState(false);
  useEffect(() => setD(server), [server]);
  const dirty = JSON.stringify(d) !== JSON.stringify(server);
  useUnsaved("sites", dirty);
  const [showSrc, setShowSrc] = useState(false);
  const fixed = sources.filter((s) => d.src[s.name]).length;
  const objs = useQuery({ queryKey: ["site-objects"], queryFn: ({ signal }) => api<SiteObject[]>("/api/sites/objects", signal), staleTime: 60_000 });

  const setName = (i: number, name: string) => {
    const old = d.rows[i].name;
    setD({
      rows: d.rows.map((r, j) => (j === i ? { ...r, name } : r)),
      src: Object.fromEntries(Object.entries(d.src).map(([k, v]) => [k, v && v === old ? name : v])),
    });
  };
  const remove = (i: number) => {
    const old = d.rows[i].name;
    setD({ rows: d.rows.filter((_, j) => j !== i), src: Object.fromEntries(Object.entries(d.src).map(([k, v]) => [k, v === old ? "" : v])) });
  };
  const names = d.rows.map((r) => r.name.trim()).filter(Boolean);
  const dup = (n: string) => names.filter((x) => x.toLowerCase() === n.trim().toLowerCase()).length > 1;
  const badName = (n: string) => !n.trim() || /[\s/]/.test(n.trim()) || dup(n);
  const badPat = (m: string) => pats(m).some((p) => !globRe(p));
  const invalid = d.rows.some((r) => badName(r.name) || badPat(r.match));

  // Where each object lands with the draft: a pattern, else its source's
  // site, else (worked out from use now) its current site, renamed.
  const preview = useMemo(() => {
    const res = d.rows.map((r) => ({ name: r.name.trim(), res: pats(r.match).map(globRe).filter((x): x is RegExp => !!x) }));
    const wasTo = new Map(d.rows.map((r) => [r.was, r.name.trim()]));
    const per = new Map<string, Record<string, number>>();
    const none: SiteObject[] = [];
    let moved = 0, guessed = 0;
    for (const o of objs.data ?? []) {
      let site = res.find((r) => r.res.some((re) => re.test(o.Name)))?.name ?? "";
      if (!site && o.Source && d.src[o.Source]) site = d.src[o.Source];
      if (!site && o.How === "used" && o.Site) { site = wasTo.get(o.Site) ?? ""; if (site) guessed++; }
      const was = wasTo.get(o.Site) ?? o.Site;
      if (o.Site && site !== was) moved++;
      if (!site) { none.push(o); continue; }
      const c = per.get(site) ?? {};
      c[o.Kind] = (c[o.Kind] ?? 0) + 1;
      per.set(site, c);
    }
    return { per, none, moved, guessed };
  }, [d, objs.data]);

  const value = (): SitesValue => ({
    sites: d.rows.map((r) => ({ name: r.name.trim(), match: pats(r.match) })),
    renamed: Object.fromEntries(d.rows.filter((r) => r.was && r.was !== r.name.trim()).map((r) => [r.name.trim(), r.was])),
    sources: d.src,
  });
  const run = async () => { setBusy(true); await save(value()); setBusy(false); };

  return (
    <>
      <section className="pn">
        <div className="ph">
          <h2>Sites <span className="count">{d.rows.length}</span></h2>
          <div className="tools">
            {reset}
            {!ro && <button className="btn xs" onClick={() => setD({ ...d, rows: [...d.rows, { name: "", was: "", match: "" }] })}>+ Add site</button>}
          </div>
        </div>
        <p className="note pad">Each site is one data center with its own vCenters, arrays and fabrics A and B. Renaming a site keeps everything on it.</p>
        {d.rows.length === 0 ? <p className="empty">No sites: SANset shows one estate.</p> : (
          <table className="set-own set-cards">
            <thead><tr><th style={{ width: 180 }}>Name</th><th>Name patterns (vCenter, array, switch, OpenShift, UCS)</th><th style={{ width: 50 }} /></tr></thead>
            <tbody>
              {d.rows.map((r, i) => (
                <tr key={i} className="fadein">
                  <td>
                    <input className={`inp sm${badName(r.name) ? " bad" : ""}`} value={r.name} disabled={ro} placeholder="site name" aria-label={`Site ${i + 1} name`} onChange={(e) => setName(i, e.target.value)} />
                    {r.was && r.was !== r.name.trim() && <div className="note">was {r.was}</div>}
                  </td>
                  <td><input className={`inp sm mono${badPat(r.match) ? " bad" : ""}`} value={r.match} disabled={ro} placeholder="vcsa-maof-*, 0001979005*, mds-maof-*" aria-label={`Site ${i + 1} patterns`} onChange={(e) => setD({ ...d, rows: d.rows.map((x, j) => (j === i ? { ...x, match: e.target.value } : x)) })} /></td>
                  <td className="n">{!ro && <button className="btn xs danger" aria-label={`Delete site ${r.name}`} onClick={() => remove(i)}>✕</button>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section className="pn">
        <div className="ph"><h2>Preview</h2>{dirty && preview.moved > 0 && <span className="count warn">{num(preview.moved)} would move</span>}</div>
        {objs.isPending ? <span className="skel" style={{ height: 80 }} /> : !(objs.data ?? []).length ? <p className="empty">No topology yet: the preview fills after the first build.</p> : (
          <>
            <table className="set-own">
              <thead><tr><th>Site</th>{KINDS.map(([, l]) => <th key={l} className="n">{l}</th>)}</tr></thead>
              <tbody>
                {names.map((n) => {
                  const c = preview.per.get(n) ?? {};
                  return <tr key={n}><td><b>{n}</b></td>{KINDS.map(([k]) => <td key={k} className="n">{c[k] ? num(c[k]) : <span className="muted">0</span>}</td>)}</tr>;
                })}
              </tbody>
            </table>
            {preview.none.length > 0 && names.length > 0 && (
              <p className="note pad">No site: {preview.none.slice(0, 12).map((o) => o.Name).join(", ")}{preview.none.length > 12 ? ` and ${num(preview.none.length - 12)} more` : ""}. Add a pattern, or they take the site of what uses them at the next build.</p>
            )}
            {preview.guessed > 0 && <p className="note pad">{num(preview.guessed)} placed by what uses them now; the next build works these out again.</p>}
          </>
        )}
      </section>
      {sources.length > 0 && names.length > 0 && (
        <section className="pn">
          <div className="ph">
            <h2>Site per source <span className="count">{num(fixed)} of {num(sources.length)} fixed</span></h2>
            <div className="tools"><button type="button" className="more" aria-expanded={showSrc} onClick={() => setShowSrc(!showSrc)}>{showSrc ? "Hide" : fixed ? "Show all" : "Set per source"}</button></div>
          </div>
          <p className="note pad">Everything a source reads is at its site, unless a pattern above says otherwise. A source with no fixed site goes by the patterns, else by what uses each object.</p>
          {(showSrc || fixed > 0) && <table className="set-own set-cards">
            <thead><tr><th>Source</th><th style={{ width: 120 }}>Type</th><th style={{ width: 200 }}>Site</th></tr></thead>
            <tbody>
              {sources.filter((s) => showSrc || d.src[s.name]).map((s) => (
                <tr key={s.name}>
                  <td className="mono">{s.name}</td>
                  <td className="muted">{TYPE[s.type] ?? s.type}</td>
                  <td>
                    <select className="sel sm" value={d.src[s.name] ?? ""} disabled={ro} aria-label={`Site of ${s.name}`} onChange={(e) => setD({ ...d, src: { ...d.src, [s.name]: e.target.value } })}>
                      <option value="">No fixed site</option>
                      {names.map((n) => <option key={n} value={n}>{n}</option>)}
                    </select>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>}
        </section>
      )}

      {Bar({ dirty, busy, what: invalid ? "Fix the names or patterns in red" : "Sites changed", onDiscard: () => setD(server), onSave: () => { if (!invalid) void run(); } })}
    </>
  );
}
