// Array and switch pages keep their array, SVM and site context (web/src/pages/infraLinks.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { fabricPeers, unitLunsHref } from "../src/pages/infraLinks.ts";

test("unit links name the exact group or volume", () => {
  assert.equal(unitLunsHref("powermax", "000120000001", "SG_APP"), "/luns?group=000120000001%2FSG_APP");
  assert.equal(unitLunsHref("powerflex", "pflex-05", "app-01"), "/luns?pfvolume=pflex-05%2Fapp-01");
  assert.equal(unitLunsHref("ontap", "ntap-07", "svm_san2/vol1"), "/luns?array=ntap-07&q=svm_san2%2Fvol1%2F");
});

test("fabric peers stay at the switch's site", () => {
  const all = [
    { Name: "mds-a01", Fabric: "A", Site: "maof" }, { Name: "mds-a02", Fabric: "A", Site: "fn" },
    { Name: "mds-a03", Fabric: "A", Site: "maof" }, { Name: "mds-b01", Fabric: "B", Site: "maof" },
  ];
  assert.deepEqual(fabricPeers(all, all[0]).map((s) => s.Name), ["mds-a03"]);
  assert.deepEqual(fabricPeers(all, all[1]).map((s) => s.Name), []);
  // No sites set: every other switch of the letter.
  const none = [{ Name: "x1", Fabric: "A" }, { Name: "x2", Fabric: "A" }, { Name: "x3", Fabric: "B" }];
  assert.deepEqual(fabricPeers(none, none[0]).map((s) => s.Name), ["x2"]);
});
