// The host Paths tab: a LUN's Total is DAVG + KAVG, never below DAVG (UX audit F29, src/lunlat.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { lunTotal } from "../src/lunlat.ts";

test("lunTotal is DAVG + KAVG and never below DAVG", () => {
  const rows = [
    { DeviceMs: 2.8, KernelMs: 0.1, TotalMs: 1.7 }, // Aria's total from another sample read lower than DAVG
    { DeviceMs: 2.7, KernelMs: 0, TotalMs: 0.9 },
    { DeviceMs: 0.8, KernelMs: 0.2, TotalMs: 2.9 },
  ];
  for (const r of rows) {
    const t = lunTotal(r)!;
    assert.ok(t >= r.DeviceMs, `total ${t} below DAVG ${r.DeviceMs}`);
    assert.equal(Math.round(t * 10) / 10, Math.round((r.DeviceMs + r.KernelMs) * 10) / 10);
  }
  assert.equal(lunTotal({ DeviceMs: null, KernelMs: 0.1, TotalMs: 3 }), 3);
  assert.equal(lunTotal({ DeviceMs: null, KernelMs: null, TotalMs: null }), null);
});
