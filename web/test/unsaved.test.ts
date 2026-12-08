// Settings: unsaved edits are not dropped silently (web/src/pages/unsaved.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { anyDirty, leavesInApp, markDirty, okToLeave } from "../src/pages/unsaved.ts";

test("dirty tabs ask before leaving; clean ones do not", () => {
  let asked = 0;
  const no = () => { asked++; return false; };
  const yes = () => { asked++; return true; };
  assert.equal(okToLeave(no), true);
  assert.equal(asked, 0);
  markDirty("sources", true);
  markDirty("thresholds", true);
  markDirty("thresholds", false);
  assert.equal(anyDirty(), true);
  assert.equal(okToLeave(no), false, "the person said stay");
  assert.equal(anyDirty(), true, "the edits are still there");
  assert.equal(okToLeave(yes), true);
  assert.equal(anyDirty(), false, "leaving drops the marks");
  assert.equal(asked, 2);
});

test("which link clicks leave the Settings page", () => {
  const click = { button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false };
  const o = "https://sanset.corp.local", here = o + "/settings?tab=sources";
  assert.equal(leavesInApp("/vms", null, o, here, click), true);
  assert.equal(leavesInApp("/sources?open=mds", null, o, here, click), true);
  assert.equal(leavesInApp("/settings?tab=owners", null, o, here, click), false, "same page: the tab switch asks itself");
  assert.equal(leavesInApp("/vms", "_blank", o, here, click), false, "new tab keeps this one");
  assert.equal(leavesInApp("/vms", null, o, here, { ...click, ctrlKey: true }), false);
  assert.equal(leavesInApp("https://grafana.corp.local/d/x", null, o, here, click), false, "another site: the browser asks (beforeunload)");
  assert.equal(leavesInApp(null, null, o, here, click), false);
});

test("Back with unsaved edits asks; no guard or nothing unsaved goes straight back", async () => {
  const { backStep, markDirty, onDirtyChange, okToLeave } = await import("../src/pages/unsaved.ts");
  const yes = () => true, no = () => false;
  let calls = 0;
  const off = onDirtyChange(() => calls++);
  assert.equal(backStep(true, yes), "none"); // nothing unsaved
  markDirty("sources", true);
  assert.equal(calls, 1); // turned on: the page puts up its guard entry
  markDirty("thresholds", true);
  assert.equal(calls, 1); // still on: no second guard entry
  assert.equal(backStep(false, no), "none"); // no guard entry up: the router already left
  assert.equal(backStep(true, no), "stay");
  assert.equal(backStep(true, yes), "leave");
  assert.equal(calls, 2); // leaving cleared the edits
  assert.equal(okToLeave(no), true);
  off();
  markDirty("sources", true);
  assert.equal(calls, 2);
  markDirty("sources", false);
});
