// Chart y-axes fit their labels; big rates use k/M units (web/src/axis.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { axisMBs, fitAxis } from "../src/axis.ts";

test("MB/s axis ticks in k/M units", () => {
  const cases: [number, string][] = [[0, "0 MB/s"], [2.5, "2.5 MB/s"], [850, "850 MB/s"], [1000, "1 GB/s"], [1500, "1.5 GB/s"], [120000, "120 GB/s"], [2.4e6, "2.4 TB/s"]];
  for (const [v, want] of cases) assert.equal(axisMBs(v), want);
});

test("axis size grows with its widest label", () => {
  const size = fitAxis(40);
  const plot = { axes: [{}, { ticks: { show: false }, gap: 5 }] };
  const small = size(plot, ["0", "50"], 1, 0);
  const big = size(plot, ["0 MB/s", "100,000 MB/s", "200,000 MB/s"], 1, 0);
  assert.equal(small, 40);
  assert.ok(big >= "200,000 MB/s".length * 6.5, `size ${big} fits a 12-character label`);
});

test("a max equal to the average is left out (F38)", async () => {
  const { avgMaxText, maxAdds, kilo } = await import("../src/format.ts");
  assert.equal(maxAdds(140, 140), false);
  assert.equal(maxAdds(1021, 1024, kilo), false);
  assert.equal(maxAdds(140, 300), true);
  assert.equal(maxAdds(null, 300), false);
  assert.equal(avgMaxText(498, 498, (n) => String(n ?? "–"), "array5"), "498");
  assert.match(avgMaxText(498, 900, (n) => String(n ?? "–"), "array5"), /^498 · .* 900$/);
});
