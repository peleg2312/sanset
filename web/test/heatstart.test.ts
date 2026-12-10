import { test } from "node:test";
import assert from "node:assert/strict";
import { historyStart } from "../src/heatstart.ts";

const cells = [100, 200, 300, 400, 500, 600];
const rows = (...l: (number | null)[][]) => l.map((Latency) => ({ Latency, IOPS: Latency.map(() => null) }));

test("history starts where the first number is", () => {
  assert.equal(historyStart(cells, rows([null, null, null, 1, 2, 3], [null, null, null, null, 4, 5])), 400);
});
test("a full window, a nearly full one and an empty one say nothing", () => {
  assert.equal(historyStart(cells, rows([1, 2, 3, 4, 5, 6])), null);
  assert.equal(historyStart(cells, rows([null, 2, 3, 4, 5, 6])), null);
  assert.equal(historyStart(cells, rows([null, null, null, null, null, null])), null);
  assert.equal(historyStart(cells, []), null);
});
test("IOPS alone counts as data", () => {
  assert.equal(historyStart(cells, [{ Latency: [null, null, null, null, null, null], IOPS: [null, null, null, null, 7, 8] }]), 500);
});
