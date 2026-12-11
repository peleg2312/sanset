// Array life cycle words: the decommission I/O column and a migration's done share (data/arraylife.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { ioWords, migDone } from "../src/data/arraylife.ts";

test("ioWords", () => {
  const cases: [Parameters<typeof ioWords>[0], string][] = [
    [{ IO: "busy", PeakIOPS: 812.4 }, "I/O in the last day (812 IOPS)"],
    [{ IO: "busy" }, "I/O in the last day"],
    [{ IO: "quiet", DaysIdle: 1 }, "no I/O for 1 day"],
    [{ IO: "quiet", DaysIdle: 4 }, "no I/O for 4 days"],
    [{ IO: "idle", DaysIdle: 30 }, "no I/O for 30+ days"],
    [{ IO: "short", DaysIdle: 2 }, "quiet, numbers for 2 days only"],
    [{ IO: "nodata" }, "no I/O numbers"],
  ];
  for (const [d, want] of cases) assert.equal(ioWords(d, 30), want);
});

test("migDone", () => {
  assert.equal(migDone({ VMs: 0, Moved: 0 }), 0);
  assert.equal(migDone({ VMs: 4, Moved: 1 }), 0.25);
});
