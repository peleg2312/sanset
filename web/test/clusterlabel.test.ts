// Cluster names repeat across vCenters ("Cluster01" in each): a list that spans vCenters (Impact's By cluster) names
// the vCenter only where a name repeats, and keys rows by vCenter and name.
import { test } from "node:test";
import assert from "node:assert/strict";
import { clusterKey, clusterLabel } from "../src/links.ts";

test("cluster label names the vCenter only when the name repeats", () => {
  const all = [{ VC: "vc1", Cluster: "Cluster01" }, { VC: "vc2", Cluster: "Cluster01" }, { VC: "vc1", Cluster: "SQL" }, { VC: "vc1", Cluster: "" }];
  const cases: [{ VC?: string; Cluster: string }, string][] = [
    [all[0], "Cluster01 (vc1)"],
    [all[1], "Cluster01 (vc2)"],
    [all[2], "SQL"],
    [all[3], "no cluster"],
    [{ Cluster: "Cluster01" }, "Cluster01"], // an older answer without VC
  ];
  for (const [c, want] of cases) assert.equal(clusterLabel(c, all), want);
  assert.notEqual(clusterKey(all[0]), clusterKey(all[1]));
  assert.equal(new Set(all.map(clusterKey)).size, all.length);
});
