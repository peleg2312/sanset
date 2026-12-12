// The Guide (pages/GuidePage.tsx, text in guide/content.ts): every link in the text opens a real page or section,
// every menu page has a section that explains it (the header's ? button), and section ids are unique.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { GUIDE, guideFor } from "../src/guide/content.ts";
import { hubs, sections } from "../src/components/pages.ts";

const main = readFileSync(join(import.meta.dirname, "..", "src", "main.tsx"), "utf8");
const routes = new Set([...main.matchAll(/path="([^"]+)"/g)].map((m) => m[1].split("/")[0]));
const all = GUIDE.flatMap((g) => g.sections);

test("guide section ids are unique", () => {
  const ids = all.map((s) => s.id);
  assert.equal(new Set(ids).size, ids.length);
});

test("guide links open real pages and sections", () => {
  const ids = new Set(all.map((s) => s.id));
  const bad: string[] = [];
  for (const s of all) {
    for (const [, h] of s.body.matchAll(/href="([^"]+)"/g)) {
      if (h.startsWith("#")) { if (!ids.has(h.slice(1))) bad.push(`${s.id}: ${h}`); continue; }
      const seg = h.replace(/[?#].*/, "").split("/")[1];
      if (seg && !routes.has(seg)) bad.push(`${s.id}: ${h}`);
    }
  }
  assert.deepEqual(bad, []);
});

test("every menu page has a guide section", () => {
  const missing = sections.flatMap((s) => s.pages).map((p) => p.path).filter((p) => p !== "/guide" && !guideFor(p));
  assert.deepEqual(missing, []);
});

test("the guide's menu table uses the menu's own names", () => {
  const menu = all.find((s) => s.id === "menu")!.body;
  const names = [...sections.map((s) => s.title), ...Object.values(hubs).map((h) => h.label)];
  assert.deepEqual(names.filter((n) => !menu.includes(n)), []);
});
