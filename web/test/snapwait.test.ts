// No topology yet: the page says why (another collector version, collector down), not only "waiting".
import { test } from "node:test";
import assert from "node:assert/strict";
import { snapshotWait } from "../src/errors.ts";

test("no reason: waiting for the first snapshot", () => {
  assert.equal(snapshotWait("no topology snapshot loaded yet"), "no topology snapshot loaded yet. The API is waiting for the collector's first topology snapshot.");
});

test("a reason from the server replaces the waiting text", () => {
  const r = snapshotWait("no topology snapshot loaded yet: the collector runs another SANset version (collector snapshot has schema 21, this API reads 22). Finish the upgrade");
  assert.ok(r.startsWith("No topology yet: the collector runs another SANset version"));
  assert.ok(!r.includes("waiting for the collector's first"));
});
