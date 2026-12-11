// O7: panels on one page state their own window; those that can follow the range picker do.
import { test } from "node:test";
import assert from "node:assert/strict";
import { HOURS_WINDOWS, NOW_WINDOW, panelWindow, windowText } from "../src/panelwin.ts";

test("a panel follows the picker inside its windows", () => {
  for (const r of ["1h", "3h", "6h", "12h"]) assert.deepEqual(panelWindow(r, HOURS_WINDOWS), { win: r, capped: false });
  assert.equal(windowText("3h", HOURS_WINDOWS), "last 3 hours");
});

test("past its longest window it caps and says so", () => {
  assert.deepEqual(panelWindow("24h", HOURS_WINDOWS), { win: "12h", capped: true });
  assert.deepEqual(panelWindow("30d", HOURS_WINDOWS), { win: "12h", capped: true });
  assert.equal(windowText("7d", HOURS_WINDOWS), "last 12 hours (its longest; the chart shows 7 days)");
  // A range below every window: the shortest.
  assert.deepEqual(panelWindow("15m", HOURS_WINDOWS), { win: "1h", capped: true });
});

test("the diagnosis is a reading of now", () => {
  assert.equal(NOW_WINDOW, "now (last 15 min)");
});
