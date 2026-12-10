// Arrays SANset could not read are named as not read, with a short reason (web/src/data/arrays.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { notReadName, notReadShort, notReadWord, type ArrayUnread } from "../src/data/arrays.ts";

const u = (o: Partial<ArrayUnread>): ArrayUnread => ({ Platform: "powermax", Array: "000120000001", Source: "u1", State: "failed", Reason: "r", ...o });

test("short reasons by state", () => {
  assert.match(notReadShort(u({ State: "not_registered" })), /no role/);
  assert.match(notReadShort(u({ State: "failed" })), /could not be read/);
  assert.match(notReadShort(u({ State: "pending" })), /not read yet/);
  assert.match(notReadShort(u({ Platform: "ontap", State: "no_inventory" })), /Harvest/);
});

test("names: platform with the full serial, array or cluster", () => {
  assert.equal(notReadName(u({})), "PowerMax 000120000001");
  assert.equal(notReadName(u({ Platform: "ontap", Array: "na2" })), "NetApp na2");
  assert.equal(notReadWord(u({ Platform: "ontap" })), "cluster");
  assert.equal(notReadWord(u({})), "array");
});
