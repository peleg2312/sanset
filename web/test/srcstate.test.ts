import { test } from "node:test";
import assert from "node:assert/strict";
import { pausedNote, srcState } from "../src/srcstate.ts";

// The Sources page, Settings and Home say the state in plain words; an older
// API (no State) still reads right.
test("source state words", () => {
  assert.equal(srcState({ Status: "healthy", State: "working" }), "working");
  assert.equal(srcState({ Status: "late", State: "half working" }), "half working");
  assert.equal(srcState({ Status: "healthy" }), "working");
  assert.equal(srcState({ Status: "unknown" }), "not polled yet");
  assert.equal(srcState({ Status: "failing" }), "failing");
  assert.equal(srcState({ Status: "paused", State: "paused" }), "paused");
});

test("paused sources are counted apart", () => {
  assert.equal(pausedNote([{ Paused: true }, {}, { Paused: true }]), ", 2 paused");
  assert.equal(pausedNote([{}]), "");
});

import { feedsMayBeOld, groupByReason } from "../src/srcstate.ts";

test("old-or-missing only where the numbers can be old", () => {
  assert.equal(feedsMayBeOld({ Name: "a", Type: "aria", Status: "failing" }), true);
  assert.equal(feedsMayBeOld({ Name: "a", Type: "kuparashit", Status: "late", State: "late", Why: "partly working: note: x" }), false);
  assert.equal(feedsMayBeOld({ Name: "a", Type: "unisphere", Status: "late", State: "half working", ErrorKind: "partial" }), false);
  assert.equal(feedsMayBeOld({ Name: "n", Type: "harvest", Status: "late" }), false);
  assert.equal(feedsMayBeOld({ Name: "a", Type: "aria", Status: "late", Why: "last cycle failed: timeout" }), true);
});

test("same reason, one group", () => {
  const n = (i: number) => ({ Name: `ntap-${i}`, Type: "harvest", Status: "late", State: "late", Why: `cluster ntap-${i} sends no performance` });
  const g = groupByReason([n(2), n(3), { Name: "m", Type: "mds", Status: "late", Why: "x" }, n(4)]);
  assert.deepEqual(g.map((x) => x.items.length), [3, 1]);
});
