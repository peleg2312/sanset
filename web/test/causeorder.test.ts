// Slow VMs by cause (web/src/causeorder.ts): causes with slow VMs lead, server order kept inside each part.
import { test } from "node:test";
import assert from "node:assert/strict";
import { byImpact, withVMsFirst } from "../src/causeorder.ts";

test("causes holding no slow VM go after the ones that do", () => {
  const cases: { in: [string, number][]; want: string[] }[] = [
    { in: [["drain", 0], ["pmax20", 50], ["pool", 0], ["pmax21", 29], ["host", 1]], want: ["pmax20", "pmax21", "host", "drain", "pool"] },
    { in: [["a", 3], ["b", 2]], want: ["a", "b"] },
    { in: [["a", 0], ["b", 0]], want: ["a", "b"] },
    { in: [], want: [] },
  ];
  for (const c of cases) {
    assert.deepEqual(withVMsFirst(c.in.map(([Key, Count]) => ({ Key, Count }))).map((x) => x.Key), c.want);
  }
});

test("by impact: critical first, then by slow VMs; causes with none last", () => {
  const c = [["ucs19", 15, false], ["ucs16", 15, false], ["pmax560", 204, true], ["drain", 0, true], ["pmax412", 227, true], ["ucs18", 15, false]] as const;
  const got = byImpact(c.map(([Key, Count, Crit]) => ({ Key, Count, Crit })), (x) => x.Crit).map((x) => x.Key);
  assert.deepEqual(got, ["pmax412", "pmax560", "ucs19", "ucs16", "ucs18", "drain"]);
});
