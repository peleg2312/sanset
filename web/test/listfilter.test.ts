// List filter helpers: client-side search and sort used by the list pages.
import { test } from "node:test";
import assert from "node:assert/strict";
import { cmpSort, matchText } from "../src/components/listFilter.ts";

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
