// Slow VM table sort in the URL (web/src/slowsort.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { parseSlowSort, slowSortParam } from "../src/slowsort.ts";

test("slow sort round-trips through the URL; junk falls back to slowest first", () => {
  const cases: [string | null, string, boolean][] = [
    [null, "now", true], ["", "now", true], ["-now", "now", true], ["now", "now", false],
    ["ratio", "ratio", false], ["-ratio", "ratio", true], ["name", "name", false], ["-normal", "normal", true],
    ["lat", "now", true], ["--now", "now", true],
  ];
  for (const [v, key, desc] of cases) assert.deepEqual(parseSlowSort(v), { key, desc }, String(v));
  for (const k of ["now", "normal", "ratio", "name"] as const) {
    for (const d of [true, false]) assert.deepEqual(parseSlowSort(slowSortParam(k, d)), { key: k, desc: d });
  }
  assert.equal(slowSortParam("now", true), "");
});

test("slow VM count line: a filter counts every match, not only those among the slowest 200", async () => {
  const { slowShown } = await import("../src/slowsort.ts");
  assert.equal(slowShown(500, 200, 200), " · slowest 200 shown");
  assert.equal(slowShown(120, 120, 120), "");
  assert.equal(slowShown(500, 200, 80, 80), " · 80 match"); // a cause of 80 slow VMs: all 80, not 6
  assert.equal(slowShown(6300, 200, 200, 1368), " · 1,368 match, slowest 200 shown");
  assert.equal(slowShown(500, 200, 0, 0), " · 0 match");
  assert.equal(slowShown(500, 200, 6), " · slowest 200 shown · 6 match"); // an older API without Matched
});
