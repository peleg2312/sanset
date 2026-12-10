import { test } from "node:test";
import assert from "node:assert/strict";
import { agoText, intervalText, statusByName } from "../src/sourcetext.ts";

test("writes intervals the same on both pages", () => {
  assert.equal(intervalText("5m"), "5 min");
  assert.equal(intervalText("1h"), "1 h");
  assert.equal(intervalText("16m30s"), "16 min 30 s");
  assert.equal(intervalText("1h0m0s"), "1 h");
  assert.equal(intervalText("on change"), "on change");
  assert.equal(intervalText(undefined), "");
});
test("says never for no success", () => {
  assert.equal(agoText(null), "never");
});
test("gives a clock and an age", () => {
  const now = Date.now();
  const t = Math.floor(now / 1000) - 600;
  assert.equal(agoText(t, now), "10 min ago");
});
test("finds a status by name", () => {
  const m = statusByName({ Sources: [{ Name: "aria-1" }] } as never);
  assert.ok(m.get("aria-1"));
  assert.equal(statusByName(undefined).size, 0);
});

