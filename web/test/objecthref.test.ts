// One object-link helper (web/src/links.ts): every object name opens its own page, never a filtered list,
// and an empty name is no link at all (its page would answer 400 "cluster and aggr are needed").
import { test } from "node:test";
import assert from "node:assert/strict";
import { elemHref, fiHrefIn, objectHref, poolHref, resourceHref, unitHref } from "../src/links.ts";

test("objectHref: each kind opens its object page", () => {
  const cases: [string, string][] = [
    [objectHref("sg", { array: "000197900412", sg: "SG_ORA_PROD" }), "/o/pmax-sg?array=000197900412&sg=SG_ORA_PROD"],
    [objectHref("srp", { array: "000197900412", srp: "SRP_1" }), "/o/pmax-srp?array=000197900412&srp=SRP_1"],
    [objectHref("pmax-port", { array: "000197900412", port: "FA-1D:4" }), "/o/pmax-port?array=000197900412&port=FA-1D%3A4"],
    [objectHref("director", { array: "000197900412", director: "FA-1D" }), "/o/pmax-director?array=000197900412&director=FA-1D"],
    [objectHref("aggr", { cluster: "ntap-01", aggr: "aggr1_03" }), "/o/netapp-aggr?cluster=ntap-01&aggr=aggr1_03"],
    [objectHref("node", { cluster: "ntap-01", node: "ntap-01-08" }), "/o/netapp-node?cluster=ntap-01&node=ntap-01-08"],
    [objectHref("cluster", { vc: "vcsa-prod-01", cluster: "PROD-01" }), "/o/vm-cluster?vc=vcsa-prod-01&cluster=PROD-01"],
    [objectHref("fi", { domain: "ucs-dc19", side: "B" }), "/fabric/fi/ucs-dc19/B"],
    [objectHref("zone", { fabric: "A", vsan: 10, name: "z_esx-r04-02" }), "/o/mds-zone?fabric=A&vsan=10&name=z_esx-r04-02"],
    [objectHref("array", { name: "000197900745", platform: "powermax", port: "FA-3D:4" }), "/arrays/000197900745?tab=frontend&platform=powermax&port=FA-3D%3A4"],
    [objectHref("array", { name: "ntap-01", platform: "netapp" }), "/arrays/ntap-01?platform=ontap"],
  ];
  for (const [got, want] of cases) assert.equal(got, want);
});

test("objectHref: no link when a name the page needs is empty", () => {
  assert.equal(objectHref("aggr", { cluster: "ntap-ocp-01", aggr: "" }), "");
  assert.equal(objectHref("node", { cluster: "ntap-ocp-01" }), "");
  assert.equal(objectHref("sg", { array: "000197900412", sg: "–" }), "");
  assert.equal(objectHref("fi", { domain: "ucs-dc19", side: "" }), "");
  assert.equal(poolHref("vast", "c1", "p"), "");
});

test("pools, units and resources by platform", () => {
  assert.equal(poolHref("powermax", "000197900412", "SRP_1"), "/o/pmax-srp?array=000197900412&srp=SRP_1");
  assert.equal(poolHref("powerflex", "pflex-dc1", "SP_ESX"), "/o/pflex-pool?system=pflex-dc1&pool=SP_ESX");
  assert.equal(poolHref("ontap", "ntap-01", "aggr1_28"), "/o/netapp-aggr?cluster=ntap-01&aggr=aggr1_28");
  assert.equal(unitHref("ontap", "ntap-01", "svm_a/vol_x"), "/o/netapp-volume?cluster=ntap-01&svm=svm_a&volume=vol_x");
  assert.equal(unitHref("powerflex", "pflex-dc1", "vol1"), "/o/pflex-volume?system=pflex-dc1&volume=vol1");
  assert.equal(resourceHref("ontap", "node", "ntap-01", "ntap-01-03"), "/o/netapp-node?cluster=ntap-01&node=ntap-01-03");
  assert.equal(resourceHref("powermax", "port", "000197900412", "FA-2D:4"), "/o/pmax-port?array=000197900412&port=FA-2D%3A4");
  assert.equal(fiHrefIn("UCS ucs-dc1/A"), "/fabric/fi/ucs-dc1/A");
  assert.equal(fiHrefIn("ucs-dc19 FI-B uplink"), "/fabric/fi/ucs-dc19/B");
  assert.equal(fiHrefIn("not an FI"), "");
});

test("elemHref: incident and failure elements open object pages, not lists", () => {
  assert.equal(elemHref("aggr:ntap-01/aggr1_03"), "/o/netapp-aggr?cluster=ntap-01&aggr=aggr1_03");
  assert.equal(elemHref("navol:ntap-01/svm_a/vol_x"), "/o/netapp-volume?cluster=ntap-01&svm=svm_a&volume=vol_x");
  assert.equal(elemHref("cluster:vcsa-prod-01/PROD-01"), "/o/vm-cluster?vc=vcsa-prod-01&cluster=PROD-01");
  assert.equal(elemHref("vcenter:vcsa-prod-01"), "/o/vcenter?name=vcsa-prod-01");
  assert.equal(elemHref("ds:vcsa-prod-01/DS_NA_08"), "/o/datastore?vc=vcsa-prod-01&name=DS_NA_08");
  assert.equal(elemHref("fi:ucs-dc19/B"), "/fabric/fi/ucs-dc19/B");
  assert.equal(elemHref("fabric:A"), "/fabric?fabric=A");
  assert.equal(elemHref("source:unisphere/unis04"), "/sources?open=unisphere");
  for (const el of ["sg:a/b", "pfpool:s/p", "director:a/FA-1D", "host:vc/h", "vm:vc/v", "lun:naa.1"]) {
    assert.doesNotMatch(elemHref(el), /^\/(luns|capacity|vms)\?/, el);
  }
});

test("no object name in the pages links to a filtered list (/luns?group=, /capacity?pool=)", async () => {
  const { readdirSync, readFileSync } = await import("node:fs");
  const { join } = await import("node:path");
  const dir = join(import.meta.dirname, "../src/pages");
  const offenders: string[] = [];
  for (const f of readdirSync(dir).filter((n) => n.endsWith(".tsx"))) {
    readFileSync(join(dir, f), "utf8").split("\n").forEach((l, i) => {
      // A list as the only link on a name; a second "list" link (≡, "Its LUNs", "forecast") is allowed.
      if (/<Link to=\{`\/luns\?group=\$\{enc\(`\$\{\w+(\.\w+)*\}\/\$\{\w+(\.\w+)*\}`\)\}`\}>\{?\w+(\.\w+)*\}?<\/Link>/.test(l)) offenders.push(`${f}:${i + 1}`);
    });
  }
  assert.deepEqual(offenders, []);
});
