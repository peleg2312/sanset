import { test } from "node:test";
import assert from "node:assert/strict";
import { stressRank, worstRank } from "../src/nbsort.ts";

const st = (Unit: string, Now: number, Normal: number) => ({ Stress: { Label: "", Unit, Now, Normal, Warn: true, Bad: false }, VictimsTotal: 0 });

test("percent stress ranks by load, latency by times normal", () => {
  assert.equal(stressRank(st("%", 96, 0)), 0.96);
  assert.equal(stressRank(st("ms", 10, 2)), 5);
  assert.ok(Number.isNaN(stressRank({ Stress: null })));
});
test("default order: slowed first, then stress", () => {
  const a = { ...st("%", 85, 0), VictimsTotal: 0 };
  const b = { ...st("%", 96, 0), VictimsTotal: 0 };
  const c = { ...st("%", 50, 0), VictimsTotal: 2 };
  assert.ok(worstRank(b) > worstRank(a));
  assert.ok(worstRank(c) > worstRank(b));
});
