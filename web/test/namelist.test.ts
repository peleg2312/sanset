// Long name lists fold (web/src/namelist.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { nameList } from "../src/namelist.ts";

test("a long list of names names the first ones and counts the rest", () => {
  const n = (k: number) => Array.from({ length: k }, (_, i) => `s${i + 1}`);
  assert.equal(nameList([]), "");
  assert.equal(nameList(n(2)), "s1, s2");
  assert.equal(nameList(n(7)), "s1, s2, s3, s4, s5, s6, s7"); // "and 1 more" is no shorter
  assert.equal(nameList(n(45)), "s1, s2, s3, s4, s5, s6 and 39 more");
  assert.equal(nameList(n(5), 2), "s1, s2 and 3 more");
});
