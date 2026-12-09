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

test("a stale source line: one PowerMax named once; never answered is not 0 min old", async () => {
  const { staleSourceLine } = await import("../src/stalelate.ts");
  const label = (a: string) => (/^\d{9,}$/.test(a) ? `PowerMax ${a}` : a);
  const hhmm = () => "21:50";
  const pm = staleSourceLine({ Type: "unisphere", Name: "unisphere-1", Label: "Unisphere", LastSuccess: 100, AgeSeconds: 1200 }, ["000120000001"], label, (n) => n, hhmm);
  assert.equal(pm.text, "PowerMax 000120000001, numbers 20 min old (unisphere-1)");
  assert.equal(pm.never, false);
  const nv = staleSourceLine({ Type: "unisphere", Name: "unisphere-2", Label: "Unisphere", LastSuccess: null, AgeSeconds: null }, [], label, (n) => n, hhmm);
  assert.equal(nv.text, "PowerMax (Unisphere unisphere-2 has never answered)");
  assert.ok(!/0 min/.test(nv.text));
  assert.equal(nv.never, true);
  const aria = staleSourceLine({ Type: "aria", Name: "aria-2", Label: "Aria", LastSuccess: null, AgeSeconds: null }, [], label, (n) => n, hhmm);
  assert.equal(aria.text, "VM latency and IOPS (Aria aria-2 has never answered)");
});
