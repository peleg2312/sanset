// The host page's FPIN cell: notices about one HBA, red from 10 congestion notices (docs/powermax-105.md).
import { test } from "node:test";
import assert from "node:assert/strict";
import { fpinCell, type FPINRow } from "../src/fpincell.ts";

const row = (Type: string, Count: number, WWN = "10:00:00:90:fa:00:00:01"): FPINRow => ({ Array: "000120000001", Instance: "unis01", Type, WWN, Count, Last: "2026-12-10T10:35:00Z", Port: "OR-1C:0" });

test("no notices about this HBA: no cell", () => {
  assert.equal(fpinCell([row("congestion", 3, "10:00:00:90:fa:00:00:02")], "10:00:00:90:FA:00:00:01"), null);
  assert.equal(fpinCell(undefined, "x"), null);
});

test("counts every type, red from 10 congestion notices", () => {
  const c = fpinCell([row("congestion", 9), row("link-integrity", 4)], "10:00:00:90:FA:00:00:01");
  assert.equal(c?.text, "FPIN ×13");
  assert.equal(c?.crit, false);
  assert.match(c?.title ?? "", /9 congestion notices, last 10:35 UTC, array 000120000001 port OR-1C:0/);
  assert.equal(fpinCell([row("congestion", 9), row("peer-congestion", 1)], "10:00:00:90:fa:00:00:01")?.crit, true);
});
