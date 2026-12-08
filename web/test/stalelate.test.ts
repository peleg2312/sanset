// One vCenter of a fresh Aria without new numbers (its adapter stopped): a stale line for that vCenter only.
import { test } from "node:test";
import assert from "node:assert/strict";
import { lateVCLines } from "../src/stalelate.ts";

const src = (Name: string, Stale: boolean, LateVCs?: Record<string, number>) =>
  ({ Type: "aria", Name, Label: "Aria", LastSuccess: 1, AgeSeconds: 300, LimitSeconds: 900, Stale, Covers: null, Note: "", LateVCs });
const f = { Now: 0, StaleCount: 0, Arrays: {}, PowerFlex: {}, Error: "", Sources: [src("aria-1", false, { vc07: 3000, vc02: 1200 }), src("aria-2", true, { vc09: 4000 })] };

test("late vCenters of a fresh Aria get a line each", () => {
  const l = lateVCLines(f, ["aria"]);
  assert.deepEqual(l.map((x) => x.key), ["aria/aria-1/vc02", "aria/aria-1/vc07"]); // aria-2 is stale as a whole: its own line
  assert.equal(l[1].text, "VM latency and IOPS in vc07, numbers 50 min old (aria-1 gets none from this vCenter)");
});

test("only the page's vCenters, only pages that show Aria numbers", () => {
  assert.deepEqual(lateVCLines(f, ["aria"], ["vc07", "vc01"]).map((x) => x.key), ["aria/aria-1/vc07"]);
  assert.equal(lateVCLines(f, ["aria"], ["vc01"]).length, 0);
  assert.equal(lateVCLines(f, ["mds"]).length, 0);
});
