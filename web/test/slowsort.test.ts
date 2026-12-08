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
