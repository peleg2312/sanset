// Capacity graphs: pools added up per point, systems from pools, change per day (data/caphist.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { changes, enoughHistory, entities, histSpan, sumSeries, type CapHist } from "../src/data/caphist.ts";

test("sumSeries fills gaps, skips absent measures, weights reduction by used", () => {
  const s = sumSeries([
    { Series: { used: [10, null, 12], total: [100, 100, 100], drr: [2, 2, 2] } },
    { Series: { used: [null, 30, 30], total: [null, 50, 50], drr: [4, 4, 4] } },
  ], 3);
  assert.deepEqual(s.used, [10, 40, 42]); // the first pool's gap is its last number; the second adds nothing before it starts
  assert.deepEqual(s.total, [100, 150, 150]);
  assert.equal(s.subscribed, undefined);
  assert.equal(s.drr![0], 2);
  assert.equal(s.drr![2], (2 * 12 + 4 * 30) / 42);
});

test("entities by system add pools up", () => {
  const h: CapHist = { Range: "7d", Step: 86400, T: [0, 86400], Measures: ["used", "total"], Pools: [
    { Platform: "ontap", Array: "c1", Name: "a1", Series: { used: [1, 2], total: [10, 10] }, First: 1, Last: 2, Grew: 1, PerDay: 1, Points: 2 },
    { Platform: "ontap", Array: "c1", Name: "a2", Series: { used: [5, 8], total: [10, 10] }, First: 5, Last: 8, Grew: 3, PerDay: 3, Points: 2 },
    { Platform: "powermax", Array: "000120000412", Name: "SRP_1", Series: { used: [7, 7], total: [9, 9] }, First: 7, Last: 7, Grew: 0, PerDay: 0, Points: 2 },
  ] };
  const e = entities(h, true);
  assert.equal(e.length, 2);
  assert.equal(e[0].Used, 10);
  assert.equal(e[0].Total, 20);
  assert.equal(e[0].Grew, 4);
  assert.equal(e[0].pools, 2);
  assert.equal(entities(h, false).length, 3);
});

test("changes per day and per hour", () => {
  assert.deepEqual(changes([0, 86400, 172800], [5, 7, 6], 86400), [[86400, 2], [172800, -1]]);
  // 1-day range, 15-minute points: per hour, each hour from the one before's last number.
  const t = [0, 900, 1800, 2700, 3600, 4500];
  assert.deepEqual(changes(t, [1, 2, 3, 4, 6, 7], 900), [[3600, 3]]);
  // 1 year, daily points: per week, Monday to Monday (5 Jan 1970 was a Monday).
  const mon = 4 * 86400, days = Array.from({ length: 200 }, (_, i) => mon + i * 86400);
  const w = changes(days, days.map((_, i) => i), 86400);
  assert.equal(w[0][0], mon + 7 * 86400);
  assert.equal(w[0][1], 7);
  assert.equal(new Date(w[1][0] * 1000).getUTCDay(), 1);
});

test("histSpan and enoughHistory: a fresh install has no growth to tell", () => {
  const t = [0, 3600, 7200, 10800];
  assert.equal(histSpan(t, [null, null, null, 5]), 0);
  assert.equal(histSpan(t, [null, 4, null, 5]), 7200);
  assert.equal(histSpan(t, undefined), 0);
  assert.equal(enoughHistory(7200, 30 * 86400), false); // 2 h of a 30-day range
  assert.equal(enoughHistory(86400, 30 * 86400), true);
  assert.equal(enoughHistory(12 * 3600, 86400), true); // half of a 1-day range
  assert.equal(enoughHistory(0, 86400), false);
});
