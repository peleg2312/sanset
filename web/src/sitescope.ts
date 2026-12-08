// A page that does not follow the site picker says so while a site is picked,
// so its totals are not read as that site's (docs/sites.md).
export function everySiteNote(site: string): string {
  return site ? `Every site: this page is not narrowed to ${site}.` : "";
}
