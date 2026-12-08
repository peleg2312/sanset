// The array page opens the tab named in ?tab= (ArrayPage TABS); an unknown name lands on the first tab.
// ImpactPage linked an array port's array with tab="ports" (no such tab: it opened storage groups).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

function files(dir: string): string[] {
  return readdirSync(dir).flatMap((n) => {
    const p = join(dir, n);
    return statSync(p).isDirectory() ? files(p) : /\.tsx?$/.test(n) ? [p] : [];
  });
}

test("links to an array page name one of its tabs", () => {
  const src = join(import.meta.dirname, "..", "src");
  const page = readFileSync(join(src, "pages", "ArrayPage.tsx"), "utf8");
  const tabs = [...(page.match(/const TABS = \[([^\]]*)\]/)?.[1] ?? "").matchAll(/"([a-z]+)"/g)].map((m) => m[1]);
  assert.ok(tabs.length > 3, "ArrayPage TABS not found");
  const bad: string[] = [];
  for (const f of files(src)) {
    const t = readFileSync(f, "utf8");
    for (const m of t.matchAll(/<ArrayLink\b[^>]*\btab="([a-z]+)"|arrayHref\([^,()]+,\s*"([a-z]+)"\)/g)) {
      const tab = m[1] ?? m[2];
      if (!tabs.includes(tab)) bad.push(`${f}: ${tab}`);
    }
  }
  assert.deepEqual(bad, []);
});
