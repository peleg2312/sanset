// The site picker in the top bar (docs/sites.md): one data center or all, picked in a small popover
// (components/HeaderPop.tsx) that shows what each site holds. Hidden when no sites are set. The choice narrows every page that supports
// it (the API calls carry site=).
import { useEffect } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { useSite } from "../site";
import { withSiteSearch } from "../siteUrl";
import { emptySiteNote } from "../sitetext";
import { num, type SiteInfo } from "../api";
import { Check, HeaderPop } from "./HeaderPop";

export function SitePicker() {
  const { site, setSite, sites } = useSite();
  // The URL names the chosen site on every page, so a reload or a copied link
  // after a click keeps it (links in the app do not carry ?site=).
  const loc = useLocation();
  const nav = useNavigate();
  useEffect(() => {
    const search = withSiteSearch(loc.search, site);
    if (search !== null) nav({ pathname: loc.pathname, search, hash: loc.hash }, { replace: true, state: loc.state });
  }, [loc.pathname, loc.search, loc.hash, loc.state, site, nav]);
  if (sites.length === 0) return null;
  const sum = (s: SiteInfo) => [
    s.VMs ? `${num(s.VMs)} VMs` : "",
    s.Arrays ? `${num(s.Arrays)} array${s.Arrays > 1 ? "s" : ""}` : "",
    s.Switches ? `${num(s.Switches)} switch${s.Switches > 1 ? "es" : ""}` : "",
  ].filter(Boolean).join(" · ");
  const allVMs = sites.reduce((n, s) => n + (s.VMs || 0), 0);
  const rows: { name: string; label: string; sub: string }[] = [
    { name: "", label: "All sites", sub: allVMs ? `${num(sites.filter((s) => s.Name).length)} sites · ${num(allVMs)} VMs` : "Every data center" },
    ...sites.filter((s) => s.Name).map((s) => ({ name: s.Name, label: s.Name, sub: sum(s) })),
  ];
  return (
    <HeaderPop id="site" className="site-pick" role="listbox" label={`Site: ${site || "all sites"}`} title="Show one data center, or all"
      button={<>
        <svg className="ic" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 21s-6.5-6.2-6.5-11a6.5 6.5 0 0 1 13 0c0 4.8-6.5 11-6.5 11z M12 7.6a2.4 2.4 0 1 0 0 4.8 2.4 2.4 0 0 0 0-4.8z" /></svg>
        <span className="hb-t">{site || "All sites"}</span>
        <svg className="chev" viewBox="0 0 16 16" aria-hidden="true"><path d="M4 6l4 4 4-4" /></svg>
      </>}>
      {(close) => <>
        <div className="hpop-h" aria-hidden="true">Site</div>
        {rows.map((r) => (
          <button key={r.name || "*"} type="button" role="option" data-item={r.label} aria-selected={site === r.name} className="hpop-row"
            onClick={() => { setSite(r.name); close(); }}>
            <Check on={site === r.name} />
            <span className="hpop-l"><b>{r.label}</b>{r.sub && <small>{r.sub}</small>}</span>
          </button>
        ))}
      </>}
    </HeaderPop>
  );
}

/** The picked site holds nothing: say so once above every page (sitetext.ts). */
export function SiteEmptyNote() {
  const { site, sites } = useSite();
  const text = site ? emptySiteNote(sites.find((s) => s.Name === site)) : "";
  if (!text) return null;
  return <div className="stale-note" role="status"><span>{text} <Link to="/settings?tab=sites">Open Settings</Link></span></div>;
}
