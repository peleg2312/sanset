// withSiteSearch: the search string with ?site= set to site ("" removes it),
// or null when it already says so (no navigation needed).
export function withSiteSearch(search: string, site: string): string | null {
  const u = new URLSearchParams(search);
  if ((u.get("site") ?? "") === site) return null;
  if (site) u.set("site", site);
  else u.delete("site");
  const s = u.toString();
  return s ? "?" + s : "";
}
