// List filter helpers: client-side search and sort used by the list pages.
import { test } from "node:test";
import assert from "node:assert/strict";
import { cmpSort, facetOpts, matchText } from "../src/components/listFilter.ts";

test("matchText: every word somewhere, case ignored", () => {
  assert.equal(matchText("", "x"), true);
  assert.equal(matchText("  ", "x"), true);
  assert.equal(matchText("mds A01", "mds-a01", "fc1/2"), true);
  assert.equal(matchText("mds fc1/2", "mds-a01", "fc1/2"), true);
  assert.equal(matchText("mds fc9", "mds-a01", "fc1/2"), false);
  assert.equal(matchText("12", undefined, null, 412), true);
});

test("cmpSort: numbers, natural text, empty last both ways", () => {
  const sorted = (xs: (string | number | undefined)[], dir: number) => [...xs].sort((a, b) => cmpSort(a, b, dir));
  assert.deepEqual(sorted([3, undefined, 1, 2], 1), [1, 2, 3, undefined]);
  assert.deepEqual(sorted([3, undefined, 1, 2], -1), [3, 2, 1, undefined]);
  assert.deepEqual(sorted([NaN, 2, 1], -1), [2, 1, NaN]);
  assert.deepEqual(sorted(["esx10", "esx9", "", "ESX1"], 1), ["ESX1", "esx9", "esx10", ""]);
});

test("facetOpts: each filter's options counted under the other filters", () => {
  type P = { Fabric: string; Switch: string; Kind: string };
  const rows: P[] = [
    { Fabric: "A", Switch: "mds-a1", Kind: "host" },
    { Fabric: "A", Switch: "mds-a1", Kind: "array" },
    { Fabric: "A", Switch: "mds-a2", Kind: "host" },
    { Fabric: "B", Switch: "mds-b1", Kind: "host" },
    { Fabric: "B", Switch: "mds-b1", Kind: "isl" },
  ];
  const f = { fabric: "B", sw: "", kind: "" };
  const filters = {
    fabric: f.fabric && ((r: P) => r.Fabric === f.fabric),
    sw: f.sw && ((r: P) => r.Switch === f.sw),
    kind: f.kind && ((r: P) => r.Kind === f.kind),
  };
  // Fabric B: only B's switch, with "All" counting B's rows.
  assert.deepEqual(facetOpts(rows, filters, "sw", (r) => r.Switch, { all: "All" }), [
    { value: "", label: "All", count: 2 }, { value: "mds-b1", label: "mds-b1", count: 2 }]);
  // The fabric filter ignores itself: both fabrics stay pickable.
  assert.deepEqual(facetOpts(rows, filters, "fabric", (r) => r.Fabric).map((o) => [o.value, o.count]), [["A", 3], ["B", 2]]);
  // Kind under fabric B; a selected kind with no rows stays, at 0.
  assert.deepEqual(facetOpts(rows, filters, "kind", (r) => r.Kind, { selected: "array" }).map((o) => [o.value, o.count]), [["host", 1], ["isl", 1], ["array", 0]]);
  // Labels and name order.
  assert.deepEqual(facetOpts(rows, {}, "fabric", (r) => r.Fabric, { label: (k) => `Fabric ${k}`, byName: true }).map((o) => o.label), ["Fabric A", "Fabric B"]);
});
