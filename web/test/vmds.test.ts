// A VM on several datastores (VM page): disk labels, the header link and the Storage tile.
import { test } from "node:test";
import assert from "node:assert/strict";
import { boxDevices, devNoun, dsLabel, dsName, dsSummary, homeDisk, noSANDevice } from "../src/vmds.ts";

const ds = (Name: string, NAAs: string[] | null, Home = false, NotSAN?: string) => ({ Name, Cluster: "", Home, SizeBytes: 0, NAAs, NotSAN });

test("disk label names the datastore on that device", () => {
  const d = { Datastores: [ds("ds01", ["naa.1"], true), ds("ds02", ["naa.2", "naa.3"])] };
  assert.equal(dsLabel(d, "naa.1"), "Datastore ds01");
  assert.equal(dsLabel(d, "naa.3"), "Datastore ds02"); // an extent
  assert.equal(dsLabel(d, "naa.9"), "Datastore");
  assert.equal(dsLabel({}, "naa.1"), "Datastore"); // older API
});

test("header links the home datastore's device, not the first datastore disk", () => {
  const disks = [{ naa: "naa.0a", via: "datastore" }, { naa: "naa.1", via: "datastore" }, { naa: "naa.r", via: "rdm" }];
  assert.equal(homeDisk({ Datastore: "ds01", DatastoreNAA: "naa.1" }, disks)?.naa, "naa.1");
  assert.equal(homeDisk({ Datastore: "nfs01", DatastoreNAA: "" }, disks), undefined); // home on NFS: no link
});

test("storage tile line", () => {
  assert.equal(dsSummary({ Datastore: "a", DatastoreNAA: "naa.1", Datastores: [ds("a", ["naa.1"], true), ds("b", ["naa.2"]), ds("c", null, false, "10.0.0.1:/v")] }), "3 datastores");
  assert.equal(dsSummary({ Datastore: "nfs", DatastoreNAA: "", Datastores: [ds("nfs", null, true, "10.0.0.1:/v")] }), "NFS or vSAN");
  assert.equal(dsSummary({ Datastore: "a", DatastoreNAA: "naa.1" }), "datastore");
  assert.equal(dsSummary({ Datastore: "", DatastoreNAA: "" }), "no datastore");
});

test("a VM on NFS only expects no SAN path", () => {
  assert.equal(noSANDevice({ Datastores: [ds("nfs", null, true)], RDMs: null }), true);
  assert.equal(noSANDevice({ Datastores: [ds("nfs", null, true)], RDMs: ["naa.1"] }), false);
  assert.equal(noSANDevice({ Datastores: [ds("nfs", null, true), ds("a", ["naa.1"])], RDMs: null }), false);
  assert.equal(noSANDevice({ Datastores: null, RDMs: null }), false); // unknown: keep "no path in inventory"
});

test("SAN path box counts every datastore device, not one", () => {
  const dsd = { via: "datastore" }, rdm = { via: "rdm" };
  assert.equal(boxDevices([dsd, rdm, rdm]), "2 RDM + DS");
  assert.equal(boxDevices([dsd, dsd, dsd]), "3 DS LUNs"); // home + a spanned VMFS in one group: was "2 RDM + DS"
  assert.equal(boxDevices([dsd, dsd, rdm]), "1 RDM + 2 DS");
  assert.equal(boxDevices([rdm, rdm]), "2 RDMs");
});

test("SAN path device card names the datastore on that device, not the home one", () => {
  const d = { Datastores: [ds("ds01", ["naa.1"], true), ds("span", ["naa.2", "naa.3"])] };
  assert.equal(dsName(d, "naa.3", "ds01"), "span");
  assert.equal(dsName(d, "naa.1", "ds01"), "ds01");
  assert.equal(dsName({}, "naa.3", "ds01"), "ds01"); // older API
});

test("an NVMe device is a namespace, not a LUN (na-sql-01 on NVF_01)", () => {
  assert.equal(devNoun({ naa: "uuid.e447382bf350fdbe79540f476f42b668", platform: "netapp" }), "namespace");
  assert.equal(devNoun({ naa: "eui.e3473698f450ff5178540db47042b7fb", platform: "netapp" }), "namespace");
  assert.equal(devNoun({ naa: "naa.600a0980383", platform: "netapp", na: { NVMe: true } }), "namespace");
  assert.equal(devNoun({ naa: "eui.0123", platform: "powermax", nvme: "tcp" }), "namespace");
  assert.equal(devNoun({ naa: "naa.60000970000197901152533032343732", platform: "powermax" }), "LUN");
  // PowerFlex over the SDC: eui.* is its volume ID, not NVMe.
  assert.equal(devNoun({ naa: "eui.17b2a6a2d2e1", platform: "powerflex" }), "LUN");
});
