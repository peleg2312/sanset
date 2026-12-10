// Heatmap headline: never "all within normal" while groups with no normal yet are slow.
import { test } from "node:test";
import assert from "node:assert/strict";
import { heatHeadline } from "../src/heatline.ts";

test("heatmap headline", () => {
  assert.equal(heatHeadline(0, 0, 0), "no data");
  assert.equal(heatHeadline(15, 0, 0), "all within normal");
  assert.equal(heatHeadline(15, 0, 1240), "1,240 at 5 ms or more, no normal yet"); // fresh install: was "all within normal"
  assert.equal(heatHeadline(15, 40, 0), "40 far off normal"); // all rows, not the 15 shown
  assert.equal(heatHeadline(15, 40, 3), "40 far off normal, 3 at 5 ms+ with no normal yet");
  assert.match(heatHeadline(15, 0, 0, 4), /4 with no numbers lately \(not known\)/); // a stopped source is not "within normal"
  assert.match(heatHeadline(15, 0, 0, 0, 1), /did not answer/);
});
