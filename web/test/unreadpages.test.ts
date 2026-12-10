import { test } from "node:test";
import assert from "node:assert/strict";
import { neighboursUnread, ransomUnread, storeState } from "../src/coldstart.ts";

const has = { powermax: true, powerflex: false, netapp: false };
const nb = (o = {}) => ({ Resources: [], Errors: [], Groups: 22, Pools: 0, Aggrs: 0, ...o });

test("store state", () => {
  assert.equal(storeState(undefined, false), "ok");
  assert.equal(storeState(undefined, true), "down");
  assert.equal(storeState({ Error: "x", Sources: [] }, false), "down");
  assert.equal(storeState({ Sources: [{ LastSuccess: null }, { LastSuccess: null }] }, false), "empty");
  assert.equal(storeState({ Sources: [{ LastSuccess: null }, { LastSuccess: 5 }] }, false), "ok");
});
test("neighbours: nothing busy only when something was read", () => {
  assert.equal(neighboursUnread(nb(), has, "ok"), null);
  assert.equal(neighboursUnread(nb(), has, "down")?.head, "not readable");
  assert.equal(neighboursUnread(nb(), has, "empty")?.head, "not in yet");
  assert.equal(neighboursUnread(nb({ Groups: 0 }), has, "ok")?.head, "not in yet");
  assert.equal(neighboursUnread(nb({ Errors: ["storage group latency: refused"] }), has, "ok")?.head, "not readable");
  assert.equal(neighboursUnread(nb({ Resources: [{}] }), has, "down"), null);
  assert.equal(neighboursUnread(nb({ Groups: 0 }), { powermax: false, powerflex: false, netapp: false }, "ok"), null);
});
test("ransomware: the store, not Unisphere, when nothing was read", () => {
  const d = { Groups: [], ONTAP: [], Errors: [] as string[] };
  assert.equal(ransomUnread(d, "ok"), null);
  assert.equal(ransomUnread(d, "empty")?.head, "not in yet");
  assert.equal(ransomUnread(d, "down")?.head, "not readable");
  assert.equal(ransomUnread({ ...d, Errors: ["uNow: refused"] }, "ok")?.head, "not readable");
  assert.equal(ransomUnread({ ...d, Groups: [{}] }, "down"), null);
});
