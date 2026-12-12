// Game days page words: case previews, grouped causes and fixes, the clock, the 409 answer.
import { test } from "node:test";
import assert from "node:assert/strict";
import { busyAnswer, caseNo, causeGroup, clock, filterGroups, fixPlatform, groupCauses, groupFixes, parLeft, storyPreview, waitsForInventory } from "../src/gdtext.ts";

test("storyPreview: no placeholder dots, neutral words, quotes off", () => {
  const cases: [string, string][] = [
    ['"Backups on {{vm}} crawl, and other VMs on {{host}} complain when they run."', "Backups on the VM crawl, and other VMs on its host complain when they run."],
    ['"VMs on {{host}} and the hosts next to it feel sluggish."', "VMs on its host and the hosts next to it feel sluggish."],
    ['"{{vm}} is slow on {{datastore}} behind {{na_node}}."', "The VM is slow on its datastore behind its storage."],
    ['"Something about {{weird}}."', "Something about it."],
  ];
  for (const [in_, want] of cases) {
    const got = storyPreview(in_);
    assert.equal(got, want);
    assert.ok(!got.includes("…") && !got.includes("{{"), got);
  }
});

test("causeGroup: by layer and platform, the server's group or layer first", () => {
  const cases: [{ value: string; label: string; layer?: string; group?: string }, string][] = [
    [{ value: "na-throttle", label: "" }, "NetApp"],
    [{ value: "pmax-io-limit", label: "" }, "PowerMax"],
    [{ value: "pf-rebuild", label: "" }, "PowerFlex"],
    [{ value: "pf-sds-network", label: "" }, "IP network"],
    [{ value: "host-cpu", label: "" }, "The VM and its ESXi host"],
    [{ value: "vm-iops-limit", label: "" }, "The VM and its ESXi host"],
    [{ value: "fi-uplink-down", label: "" }, "UCS fabric interconnect"],
    [{ value: "fab-crc", label: "" }, "SAN fabric, zoning and paths"],
    [{ value: "path-dead-events", label: "" }, "SAN fabric, zoning and paths"],
    [{ value: "clean", label: "" }, "Nothing wrong"],
    [{ value: "new-thing", label: "", layer: "switch" }, "SAN fabric, zoning and paths"],
    [{ value: "na-x", label: "", group: "Custom" }, "Custom"],
  ];
  for (const [c, want] of cases) assert.equal(causeGroup(c), want, c.value);
});

test("groupCauses: path order, every cause once; filter keeps groups with hits", () => {
  const cs = ["clean", "na-throttle", "host-cpu", "pmax-io-limit", "fab-crc", "na-aggr", "pf-rebuild", "fi-uplink-down"].map((v) => ({ value: v, label: v.replace("-", " ") }));
  const gs = groupCauses(cs);
  assert.deepEqual(gs.map((g) => g.group), ["The VM and its ESXi host", "UCS fabric interconnect", "SAN fabric, zoning and paths", "NetApp", "PowerMax", "PowerFlex", "Nothing wrong"]);
  assert.deepEqual(gs.find((g) => g.group === "NetApp")!.items.map((c) => c.value), ["na-throttle", "na-aggr"]);
  assert.equal(gs.flatMap((g) => g.items).length, cs.length);
  assert.deepEqual(filterGroups(gs, "throttle").map((g) => g.group), ["NetApp"]);
  assert.equal(filterGroups(gs, "powermax")[0].items.length, 1); // the group's name matches: all its items
  assert.equal(filterGroups(gs, "").length, gs.length);
  assert.equal(filterGroups(gs, "zzz").length, 0);
});

test("fixPlatform: the catalogue's fixes land on their platform", () => {
  const cases: [string, string][] = [
    ["Take the QoS policy off the LUN (or raise its max throughput).", "NetApp"],
    ["Bring the LIFs on the LUN's own node back up (or move them home), so I/O takes the optimized paths again.", "NetApp"],
    ["Raise or remove the host I/O limit on the storage group.", "PowerMax"],
    ["Let the rebalance finish, or lower the pool's rebalance I/O priority until a quiet hour.", "PowerFlex"],
    ["Let the rebuild finish (or lower its I/O priority), and replace the failed disk or SDS.", "PowerFlex"],
    ["Put the HBA back in its zone and activate the zoneset.", "Fabric, cabling and UCS"],
    ["Clean or replace the fibre and the SFP on that port; check the light levels (Optics page) on both ends.", "Fabric, cabling and UCS"],
    ["Take the IOPS limit off the VM's disk (VM > Edit Settings > the disk > Limit - IOPs: Unlimited).", "VM, ESXi host and vCenter"],
    ["Set the device's path policy back to Round Robin (vSphere Client: Edit Multipathing > Round Robin), and fix the default policy for the array type.", "VM, ESXi host and vCenter"],
    ["Something else entirely.", "Other"],
  ];
  for (const [label, want] of cases) assert.equal(fixPlatform({ value: label, label }), want, label);
  assert.equal(fixPlatform({ value: "x", label: "Something", platform: "pmax" }), "PowerMax");
  assert.equal(groupFixes([{ value: "a", label: "Raise the host I/O limit on the storage group." }, { value: "b", label: "Take the QoS policy off the LUN." }])[0].group, "NetApp");
});

test("clock, parLeft and caseNo", () => {
  assert.equal(clock(95), "1:35");
  assert.equal(clock(0), "0:00");
  assert.equal(clock(3725), "1:02:05");
  assert.equal(parLeft(5 * 60, 20), "15 min left of par (20 min)");
  assert.equal(parLeft(23 * 60 + 10, 20), "3 min over par (20 min)");
  assert.equal(caseNo("Case 07"), "07");
  assert.equal(caseNo("Case"), "");
});

test("busyAnswer: whose game and since when, in any spelling; the API's words when it names none", () => {
  const fmt = (d: Date) => d.toISOString().slice(11, 16);
  const a = busyAnswer({ Error: "busy", run: "r1", start: "2026-12-11T19:25:00Z", player: "dana" }, fmt);
  assert.equal(a.run, "r1");
  assert.equal(a.text, "dana's game, started 19:25, is still running: one simulated game at a time.");
  const b = busyAnswer({ Error: "busy", blocking: { id: "r2", started: "2026-12-11T19:30:00Z" } }, fmt);
  assert.equal(b.run, "r2");
  assert.match(b.text, /^Another game, started 19:30,/);
  assert.equal(busyAnswer({ Error: "a simulated game is already running for anonymous: stop it first" }, fmt).text, "a simulated game is already running for anonymous: stop it first");
  assert.equal(busyAnswer(null, fmt).run, undefined);
});

test("waitsForInventory: zoning, path policy and UCS cases wait for the next inventory read", () => {
  assert.ok(waitsForInventory("SANset reads path policies from the kuparashit export: it shows after the next export and topology build (up to an hour)."));
  assert.ok(waitsForInventory("UCS Central inventory: when the next UCS read lands (up to the UCS interval), then the next topology build."));
  assert.ok(!waitsForInventory("Aria every 5 minutes: within 5-10 minutes."));
  assert.ok(!waitsForInventory(undefined));
});
