// LUN list at 1280 px (Windows 150% on a 1920 screen): the table is ~935 px wide. The full column set
// needs more, so it cut the storage group to "SG_db24225_..."; under LUN_WIDE_PX the narrow set is used.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const src = readFileSync(new URL("../src/pages/LunList.tsx", import.meta.url), "utf8");
const sizes = new Map([...src.matchAll(/id: "(\w+)", header: "[^"]*", size: (\d+)/g)].map((m) => [m[1], Number(m[2])]));
const table1280 = 935;

test("LUN list columns fit at 1280 px", () => {
  assert.ok(sizes.size >= 8, `columns found: ${[...sizes.keys()]}`);
  const all = [...sizes.values()].reduce((a, b) => a + b, 0);
  const narrow = [...sizes].filter(([id]) => id !== "rlat" && id !== "spark").reduce((a, [, v]) => a + v, 0);
  assert.ok(narrow <= table1280, `narrow set ${narrow} px > ${table1280}`);
  const wide = Number(/LUN_WIDE_PX = (\d+)/.exec(src)?.[1]);
  // The full set only from a width whose table holds it (sidebar + padding ~ 345 px).
  assert.ok(wide - 345 >= all, `full set ${all} px from ${wide} px wide`);
});
