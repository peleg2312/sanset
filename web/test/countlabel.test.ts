// The line above a list says "1 LUN matches", not "1 LUNs match" (found by web/test/crawl.mjs).
import { test } from "node:test";
import assert from "node:assert/strict";
import { countLabel } from "../src/format.ts";

test("countLabel", () => {
  for (const [n, plural, want] of [
    [1, "LUNs", "LUN"], [0, "LUNs", "LUNs"], [2, "VMs", "VMs"], [1, "ESXi hosts", "ESXi host"],
    [1, "storage groups", "storage group"], [1, "OpenShift volumes", "OpenShift volume"], [1, "owners", "owner"],
  ] as [number, string, string][]) assert.equal(countLabel(n, plural), want, `${n} ${plural}`);
});
