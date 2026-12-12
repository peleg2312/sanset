// Every headroom value says its window (UX audit F106): the same aggregate read 124% on Health (15-minute average),
// 121% on Capacity (busiest daily p95 of 7 days) and 125% on its own page (now), with only one of them labelled.
import { test } from "node:test";
import assert from "node:assert/strict";
import { headroomText, windowLabel } from "../src/format.ts";
import { readFileSync } from "node:fs";

test("headroomText carries its window", () => {
  assert.equal(headroomText(124.4, "15m"), "124% (15-min avg)");
  assert.equal(headroomText(121, "p95-7d"), "121% (busiest daily p95, 7 days)");
  assert.equal(headroomText(null, "now"), "–");
  assert.equal(windowLabel("15m", true), "15 min");
});

test("each headroom view labels its window", () => {
  const src = (f: string) => readFileSync(new URL(`../src/${f}`, import.meta.url), "utf8");
  assert.match(src("components/NetAppPressure.tsx"), /windowLabel\("15m"/, "Health's NetApp headroom table");
  assert.match(src("pages/CapacityHeadroom.tsx"), /windowLabel\("p95-7d"\)/, "Capacity headroom tab");
  assert.match(src("pages/NeighboursPage.tsx"), /headroomText\(s\.Now, "15m"\)/, "Noisy neighbours");
  assert.match(src("pages/ObjectPage.tsx"), /headroom\/i\.test\(m\.Label\)/, "object page tiles");
});
