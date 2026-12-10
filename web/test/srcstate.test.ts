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
