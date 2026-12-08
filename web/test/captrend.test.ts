// Capacity overview tile: pools with no trend are not "not filling" (web/src/captrend.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { trendNote } from "../src/captrend.ts";

test("trend note", () => {
  const cases: [number, number | undefined, string][] = [
    [116, 116, "no trend yet: needs 7 days of history"],
    [116, 3, "at the current trend; 3 with no trend yet"],
    [116, 0, "at the current trend"],
    [116, undefined, "at the current trend"],
    [0, 0, "at the current trend"],
  ];
  for (const [pools, noTrend, want] of cases) assert.equal(trendNote({ Pools: pools, NoTrend: noTrend }), want);
});
