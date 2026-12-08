// The URL keeps the chosen site on every page (web/src/siteUrl.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { withSiteSearch } from "../src/siteUrl.ts";

test("site is added, kept, changed and removed in the search string", () => {
  const cases: { search: string; site: string; want: string | null }[] = [
    { search: "", site: "fn", want: "?site=fn" }, // a click to /vms dropped it
    { search: "?sort=-lat", site: "fn", want: "?sort=-lat&site=fn" },
    { search: "?sort=-lat&site=fn", site: "fn", want: null }, // already right: no navigation
    { search: "?site=fn&q=a", site: "maof", want: "?site=maof&q=a" }, // picker changed
    { search: "?site=fn", site: "", want: "" }, // all sites
    { search: "?q=a", site: "", want: null },
    { search: "", site: "tel aviv", want: "?site=tel+aviv" },
  ];
  for (const c of cases) assert.equal(withSiteSearch(c.search, c.site), c.want, `${c.search} ${c.site}`);
});
