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

test("no latency source: no All normal", async () => {
  const { noLatency } = await import("../src/sitetext.ts");
  assert.equal(noLatency(undefined), false); // not known yet: show everything
  assert.equal(noLatency({ VMware: true, UCS: true }), true); // kuparashit and UCS only
  assert.equal(noLatency({ VMware: true, Aria: true }), false);
  assert.equal(noLatency({ PowerMax: true }), false);
  assert.equal(noLatency({ VMware: true, MDS: true }), false);
});

test("replication says all healthy only when something was checked", async () => {
  const { replicationQuiet } = await import("../src/sitetext.ts");
  assert.deepEqual(replicationQuiet(true, false, 0), { head: "nothing read", body: "No SRDF pair or snapshot read yet." });
  assert.deepEqual(replicationQuiet(true, true, 0), { head: "nothing read", body: "No SRDF pair, SnapMirror relationship or snapshot read yet." });
  assert.deepEqual(replicationQuiet(true, false, 9), { head: "all healthy", body: "All in sync. Every SRDF pair is healthy and on time." });
  assert.deepEqual(replicationQuiet(true, true, 9), { head: "all healthy", body: "All in sync. Every SRDF pair and SnapMirror is healthy and on time." });
});

test("advisory coverage rows only for kinds the site has", async () => {
  const { coverageShown } = await import("../src/sitetext.ts");
  const pmaxOnly = { PowerMax: true };
  assert.deepEqual(["powermax", "ontap", "mds", "powerflex", "ucs", "esxi", "hba", "other"].filter((p) => coverageShown(p, pmaxOnly)), ["powermax", "other"]);
  assert.equal(coverageShown("ontap", undefined), true);
});

test("a picked site that holds nothing says so; a site with anything says nothing", async () => {
  const { emptySiteNote } = await import("../src/sitetext.ts");
  const z = { Name: "haifa", VCenters: 0, Hosts: 0, VMs: 0, LUNs: 0, Arrays: 0, ONTAP: 0, PowerFlex: 0, Switches: 0, OCP: 0, UCS: 0 };
  assert.match(emptySiteNote(z), /Nothing is collected for site haifa/);
  assert.equal(emptySiteNote({ ...z, Switches: 2 }), "");
  assert.equal(emptySiteNote({ ...z, Name: "" }), ""); // the no-site row
  assert.equal(emptySiteNote(undefined), "");
});
