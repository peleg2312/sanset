// The site picker in the top bar (docs/sites.md): one data center or all.
// Hidden when no sites are set. The choice narrows every page that supports
// it (the API calls carry site=).
import { useSite } from "../site";

export function SitePicker() {
  const { site, setSite, sites } = useSite();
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
