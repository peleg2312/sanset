// "Already degraded" line helpers (src/degraded.ts): where to look for the down HBAs, LUNs left on one path.
import { test } from "node:test";
import assert from "node:assert/strict";
import { degradedTargets, onePathLUNs, onePathText } from "../src/degraded.ts";

test("degradedTargets", () => {
  assert.deepEqual(degradedTargets(null), []);
  assert.deepEqual(degradedTargets({ State: "one", Line: "x" }), []);
  assert.deepEqual(degradedTargets({ State: "one", Line: "x", Down: [
    { WWPN: "w1", Fabric: "B", Why: "not logged in", UCSDomain: "ucs-dc1", FISide: "B" },
    { WWPN: "w2", Fabric: "B", Why: "in no zone", Switch: "mds-b-01", Port: "fc1/5" },
    { WWPN: "w3", Fabric: "B", Why: "in no zone", Switch: "mds-b-01", Port: "fc1/6" },
  ] }), [{ label: "FI ucs-dc1/B", domain: "ucs-dc1", side: "B" }, { label: "mds-b-01 fc1/5", sw: "mds-b-01", port: "fc1/5" }]);
  // Two HBAs on the same FI: one link.
  assert.equal(degradedTargets({ State: "none", Line: "x", Down: [
    { WWPN: "w1", Fabric: "B", Why: "not logged in", UCSDomain: "d", FISide: "B" }, { WWPN: "w2", Fabric: "B", Why: "not logged in", UCSDomain: "d", FISide: "B" },
  ] }).length, 1);
  // Logged out with no UCS data: nothing to link.
  assert.deepEqual(degradedTargets({ State: "one", Line: "x", Down: [{ WWPN: "w1", Fabric: "", Why: "not logged in" }] }), []);
});

test("onePathLUNs and onePathText", () => {
  const c = (NAA: string, Total: number, Live: number) => ({ NAA, Total, Live });
  assert.deepEqual(onePathLUNs([c("a", 4, 4), c("b", 4, 1), c("x", 2, 0), c("d", 1, 1)]), ["b", "d"]);
  assert.deepEqual(onePathLUNs(undefined), []);
  assert.equal(onePathText([]), "");
  assert.equal(onePathText(["0123"]), "1 of its LUNs has one path left: 0123");
  assert.match(onePathText(["a", "b", "c", "d", "e"]), /^5 of its LUNs have one path left: .* and 2 more$/);
});
