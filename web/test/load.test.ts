// IOPS and throughput text for the LUN list, LUN page and host page: "–" is not known, a real 0 is "0".
import { test } from "node:test";
import assert from "node:assert/strict";
import { bpsText, bpsTitle, iopsText, iopsTitle, splitKnown, sumKnown, totalText } from "../src/format.ts";

test("iopsText and bpsText: unknown is a dash, never 0", () => {
  assert.equal(iopsText(null), "–");
  assert.equal(iopsText(undefined), "–");
  assert.equal(iopsText(0), "0");
  assert.equal(iopsText(1234.4), "1,234");
  assert.equal(iopsText(25_400), "25k");
  assert.equal(bpsText(null), "–");
  assert.equal(bpsText(0), "0 B/s");
  assert.equal(bpsText(12_500_000), "13 MB/s");
  assert.equal(bpsText(1_500_000), "1.5 MB/s");
});

test("splitKnown: read and write, either or none", () => {
  assert.equal(splitKnown(10, 20, iopsText), "read 10, write 20");
  assert.equal(splitKnown(undefined, 20, iopsText), "write 20");
  assert.equal(splitKnown(undefined, undefined, iopsText), "");
  assert.equal(splitKnown(0, 5, iopsText), "read 0, write 5");
});

test("cell tooltips say the split, or that the source has none", () => {
  assert.equal(iopsTitle({ IOPS: 30, ReadIOPS: 10, WriteIOPS: 20 } as never), "read 10, write 20 IOPS");
  assert.match(iopsTitle({ IOPS: 30 } as never), /not reported separately/);
  assert.match(iopsTitle({ IOPS: 30, Scope: "group" } as never), /^Whole storage group\./);
  assert.equal(iopsTitle({ Write: 1 } as never), "");
  assert.equal(bpsTitle({ Bps: 3_000_000, ReadBps: 1_000_000, WriteBps: 2_000_000 } as never), "read 1.0 MB/s, write 2.0 MB/s");
  assert.equal(bpsTitle(null), "");
});

test("sumKnown and totalText keep unknown apart from zero", () => {
  assert.equal(sumKnown(undefined, undefined), undefined);
  assert.equal(sumKnown(5, undefined), 5);
  assert.equal(sumKnown(5, 7), 12);
  assert.equal(totalText(undefined, undefined), "–");
  assert.equal(totalText(1200, 45_000_000), "1,200 IOPS, 45 MB/s");
  assert.equal(totalText(1200, undefined), "1,200 IOPS");
});
