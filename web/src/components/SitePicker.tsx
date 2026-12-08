// The site picker in the top bar (docs/sites.md): one data center or all.
// Hidden when no sites are set. The choice narrows every page that supports
// it (the API calls carry site=).
import { useEffect } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { useSite } from "../site";
import { withSiteSearch } from "../siteUrl";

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
  return (
    <label className="site-pick" title="Show one data center, or all">
      <span className="sr-only">Site</span>
      <select className="sel" value={site} onChange={(e) => setSite(e.target.value)} aria-label="Site">
        <option value="">All sites</option>
        {sites.map((s) => (
          <option key={s.Name} value={s.Name}>{s.Name}</option>
        ))}
      </select>
    </label>
  );
}
