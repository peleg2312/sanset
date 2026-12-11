// A LUN with no VMware or OpenShift user is "Unused" only when it does no I/O (web/src/lunuse.ts, review F28).
import { test } from "node:test";
import assert from "node:assert/strict";
import { unusedLabel, unusedState } from "../src/lunuse.ts";

test("never Unused with I/O", () => {
  assert.equal(unusedState("unused", 1065), "io");
  assert.equal(unusedLabel(unusedState("unused", 1065)), "No VMware or OpenShift user");
  assert.equal(unusedState("unused", 992, "group"), "group-io");
  assert.equal(unusedState("unused", 0), "unused");
  assert.equal(unusedState("unused", null), "unused");
  assert.equal(unusedLabel(unusedState("unused", 0.2)), "Unused");
  assert.equal(unusedState("datastore", 500), "");
});
