import { test } from "node:test";
import assert from "node:assert/strict";
import { foldNotes, normalHint, NORMAL_UNREADABLE, shortNote } from "../src/notefold.ts";

test("a list of failures is at most two clipped messages and a count; the tooltip has all", () => {
  const list = Array.from({ length: 12 }, (_, i) => `mds-a${i}: ${"connection refused ".repeat(10)}`);
  const f = foldNotes(list);
  assert.match(f.text, /… *; mds-a1: .*… and 10 more$/);
  assert.ok(f.text.length < 220, String(f.text.length));
  assert.equal(f.title.split("\n").length, 12);
});

test("short lists and duplicates stay whole; empty is empty", () => {
  assert.equal(foldNotes(["a", "a", "b"]).text, "a; b");
  assert.equal(foldNotes(["a", "b"], 2, 90, ", ").text, "a, b");
  assert.deepEqual(foldNotes(null), { text: "", title: "" });
});

test("shortNote clips one long note and keeps it whole in the tooltip", () => {
  const long = "The order lacks 24 numbers (the metrics query failed); those LUNs are listed last. It retries within a minute.".repeat(2);
  const n = shortNote(long, 100);
  assert.ok(n.text.length <= 100 && n.text.endsWith("…"));
  assert.equal(n.title, long);
  assert.equal(shortNote("short").text, "short");
});

test("an unreadable normal gives one hint only where there is no normal", () => {
  assert.equal(normalHint(true, null), NORMAL_UNREADABLE);
  assert.equal(normalHint(true, undefined), NORMAL_UNREADABLE);
  assert.equal(normalHint(true, 2.5), null);
  assert.equal(normalHint(false, null), null);
  assert.equal(normalHint(undefined, null), null);
});
