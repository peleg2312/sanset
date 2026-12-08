// Unset Go times are not shown (web/src/zerotime.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { setTime } from "../src/zerotime.ts";

test("Go's zero time is not a time to show", () => {
  assert.equal(setTime("0001-01-01T00:00:00Z"), false); // an investigation still queued: no window yet
  assert.equal(setTime(""), false);
  assert.equal(setTime(undefined), false);
  assert.equal(setTime("2026-12-08T21:35:00Z"), true);
});
