// loginsUnread: the collector's FLOGI state wins; the guess is for old inventories only.
import { test } from "node:test";
import assert from "node:assert/strict";
import { loginsUnread, loginsUnreadWhy } from "../src/loginsUnread.ts";

test("loginsUnread: FlogiState when present, else the guess", () => {
  const base = { ZonesRead: true, Logins: 5, PortsUp: 8 };
  const cases: [string, { ZonesRead: boolean; Logins: number; PortsUp: number; FlogiState?: string }, boolean][] = [
    ["npv wins over logins present", { ...base, FlogiState: "npv" }, true],
    ["refused", { ...base, FlogiState: "refused" }, true],
    ["read with zero logins is empty", { ZonesRead: false, Logins: 0, PortsUp: 4, FlogiState: "read" }, false],
    ["old inventory: no zones, no logins, ports up", { ZonesRead: false, Logins: 0, PortsUp: 4 }, true],
    ["old inventory with logins", base, false],
  ];
  for (const [n, s, want] of cases) assert.equal(loginsUnread(s), want, n);
  assert.equal(loginsUnreadWhy({ FlogiState: "npv", FlogiWhy: "core has them" }), "logins not read: npv (core has them)");
  assert.match(loginsUnreadWhy({}), /NPV/);
});
