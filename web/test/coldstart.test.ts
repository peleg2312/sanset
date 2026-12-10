// Cold start: a step or layer with no numbers yet is "not measured yet", never fast or green.
import { test } from "node:test";
import assert from "node:assert/strict";
import { arraysNotInText, layerTone, stepFolds, storageStopTone } from "../src/coldstart.ts";

type S = "cause" | "suspect" | "confirms" | "ok" | "nodata";
const h = (Key: string, Status: S) => ({ Key, Layer: Key, Status });

test("steps with no numbers are their own line, not part of 'All N steps fast'", () => {
  // Before the first Unisphere pull: the VM and switch steps read, the array steps not.
  const hops = [h("vm", "ok"), h("host-port", "ok"), h("array-port", "ok"), h("fe", "nodata"), h("group", "nodata"), h("pool", "nodata")];
  const f = stepFolds(hops, true);
  assert.equal(f.fine.length, 3);
  assert.equal(f.fineLabel, "3 steps fine");
  assert.equal(f.unread.length, 3);
  assert.equal(f.unreadLabel, "3 steps not measured yet");
  assert.ok(!/All/.test(f.fineLabel));
});

test("every step read and fine: 'All N steps'", () => {
  const hops = [h("vm", "ok"), h("group", "ok")];
  assert.equal(stepFolds(hops, true).fineLabel, "All 2 steps fast");
  assert.equal(stepFolds(hops, false).fineLabel, "All 2 steps fine");
  assert.equal(stepFolds(hops, false).unreadLabel, "");
});

test("a notable step: the rest are 'other' steps", () => {
  const f = stepFolds([h("vm", "ok"), h("group", "cause"), h("pool", "nodata")], false);
  assert.equal(f.fineLabel, "1 other step fine");
  assert.equal(f.unreadLabel, "1 step not measured yet");
  assert.equal(stepFolds([h("group", "nodata")], false).fineLabel, "");
});

test("Home layer card: zero problems is green only when measured", () => {
  const zero: [string, string, "none"][] = [["0", "slow spots", "none"]];
  assert.equal(layerTone(zero, false, false), "ok");
  assert.equal(layerTone(zero, false, true), "none");
  assert.equal(layerTone([["2", "slow", "warn"]], false, true), "warn");
  assert.equal(layerTone(zero, true, false), "none");
});

test("VM page storage stop: grey while its array is not measured", () => {
  assert.deepEqual(storageStopTone("none", true, false), { tone: "none", unread: true });
  assert.deepEqual(storageStopTone("none", false, false), { tone: "none", unread: false }); // no array step at all: not green either
  assert.deepEqual(storageStopTone("warn", true, false), { tone: "warn", unread: false });
  assert.deepEqual(storageStopTone("pending", true, true), { tone: "pending", unread: false });
});

test("Home names the array platforms not in yet", () => {
  assert.equal(arraysNotInText({ ArraysUnread: true, ArraysNotIn: ["PowerMax", "NetApp"] }), "array");
  assert.equal(arraysNotInText({ ArraysNotIn: ["PowerMax", "PowerFlex"] }), "PowerMax and PowerFlex");
  assert.equal(arraysNotInText({ ArraysNotIn: ["PowerMax", "PowerFlex", "NetApp"] }), "PowerMax, PowerFlex and NetApp");
  assert.equal(arraysNotInText({}), "");
  assert.equal(arraysNotInText(undefined), "");
});

test("pool space not read (metrics down) is unknown, not 0 pools full", async () => {
  const { capacityUnread } = await import("../src/coldstart.ts");
  assert.equal(capacityUnread(undefined, true), true);
  assert.equal(capacityUnread({ Pools: [], Errors: ["powermax: metrics database is not answering"] }, false), true);
  assert.equal(capacityUnread({ Pools: [], Errors: null }, false), false); // no arrays: really none
  assert.equal(capacityUnread({ Pools: [], Errors: null, NoData: ["powermax", "ontap"] }, false), true); // first hour: not in yet
  assert.equal(capacityUnread({ Pools: [{}], Errors: ["ontap: not answering"] }, false), false); // some pools read
  // A layer with only unknown figures stays grey.
  assert.equal(layerTone([["?", "pool space unknown", "none"]], false, true), "none");
});

test("top ports: no port with traffic anywhere is 'not collected', a filter or an error ranking is not", async () => {
  const { topPortsUnread } = await import("../src/coldstart.ts");
  assert.equal(topPortsUnread("load", "", "", { all: 0, host: 0 }, 0), true);
  assert.equal(topPortsUnread("load", "", "", { all: 40 }, 40), false);
  assert.equal(topPortsUnread("load", "esx01", "", { all: 0 }, 0), false); // a search that matches nothing
  assert.equal(topPortsUnread("errors", "", "", { all: 0 }, 0), false); // no CRC errors is good news
});

test("flows: analytics on but no flow numbers stored is 'no flows collected'", async () => {
  const { flowsIn } = await import("../src/coldstart.ts");
  assert.deepEqual(flowsIn([{ Available: true, Flows: 0 }, { Available: true, Flows: 0 }, { Available: false, Flows: 0 }]), { reporting: 0, analytics: 2, none: true });
  assert.deepEqual(flowsIn([{ Available: true, Flows: 40 }, { Available: true, Flows: 0 }]), { reporting: 1, analytics: 2, none: false });
  assert.equal(flowsIn([{ Available: false, Flows: 0 }]).none, false); // no analytics at all: said elsewhere
});
