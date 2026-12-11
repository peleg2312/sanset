// Pure helpers for team views and the API reference (no React, so web/test can run them).

/** The page's query as a view keeps it: paging dropped, so a view opens on its first page. */
export function viewQuery(search: string): string {
  const sp = new URLSearchParams(search);
  sp.delete("offset");
  sp.delete("page");
  return sp.toString();
}

/** Whether every word of the search is somewhere in the route's text, case ignored. */
export function routeMatch(q: string, text: string): boolean {
  const t = text.toLowerCase();
  return q.toLowerCase().split(/\s+/).filter(Boolean).every((w) => t.includes(w));
}
