// The estate's used space per day: pools summed, a missing day carries the pool's last value (data/estatetrend.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { estateDaily } from "../src/data/estatetrend.ts";
import type { Pool } from "../src/data/capacity.ts";

const pool = (Platform: string, History: [number, number][]): Pool =>
  ({ Platform, Array: "a", Name: "p", Used: 0, Total: 100, Subscribed: 0, GrowthPerDay: 0, DaysLeft: null, DaysLow: null, DaysHigh: null, History }) as Pool;

test("estateDaily", () => {
  const d = estateDaily([pool("powermax", [[1, 10], [2, 11], [3, 12]]), pool("ontap", [[2, 5]]), pool("ontap", [[1, 1], [3, 3]])]);
  assert.deepEqual(d.days, [1, 2, 3]);
  assert.deepEqual(d.total, [11, 17, 20]); // day 2: 11 + 5 + 1 (carried); day 3: 12 + 5 (carried) + 3
  assert.deepEqual(d.by.ontap, [1, 6, 8]);
  assert.deepEqual(d.by.powermax, [10, 11, 12]);
});
