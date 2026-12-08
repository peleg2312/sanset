// Page text names only what the site has (web/src/sitetext.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { neighboursQuiet, noCopyText, replicationPurpose } from "../src/sitetext.ts";

test("replication text without NetApp says no SnapMirror", () => {
  assert.equal(replicationPurpose(true, true), "Is SRDF and SnapMirror in sync, are snapshots piling up, and what has no copy at all?");
  assert.equal(replicationPurpose(true, false), "Is SRDF in sync, are snapshots piling up, and what has no copy at all?");
  assert.equal(replicationPurpose(false, true), "Is SnapMirror in sync, are snapshots piling up, and what has no copy at all?");
  assert.equal(replicationPurpose(false, false), "Are snapshots piling up, and what has no copy at all?");
  assert.equal(noCopyText(true, true), "No SRDF, SnapVX, SnapMirror, snapshots or snapshot policy.");
  assert.equal(noCopyText(true, false), "No SRDF, SnapVX, snapshots or snapshot policy.");
  assert.equal(noCopyText(false, false), "No snapshots or snapshot policy.");
});

test("noisy neighbours quiet text names only present kinds", () => {
  assert.equal(neighboursQuiet({ powermax: true, powerflex: true, netapp: true, mds: true }), "Nothing to do. No shared port, director, pool, aggregate or ISL is busy and slowing others.");
  assert.equal(neighboursQuiet({ powermax: true, powerflex: false, netapp: false, mds: true }), "Nothing to do. No shared port, director or ISL is busy and slowing others.");
  assert.equal(neighboursQuiet({ powermax: false, powerflex: true, netapp: false, mds: false }), "Nothing to do. No shared pool is busy and slowing others.");
});
