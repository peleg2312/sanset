// Stale note: many stale sources of one type fold into one line.
import { test } from "node:test";
import assert from "node:assert/strict";
import { foldStale } from "../src/stalefold.ts";

const age = (s: number) => `${Math.round(s / 60)} min`;
const l = (type: string, n: number, sec: number) => ({ key: `${type}/${n}`, type, text: `t${n}`, detail: `d${n}`, age: sec });

test("more than two stale sources of one type fold into one line", () => {
  const pf = Array.from({ length: 20 }, (_, i) => l("powerflex", i, 1140));
  const out = foldStale([...pf, l("aria", 99, 600)], age);
  assert.equal(out.length, 2);
  assert.equal(out[0].text, "20 PowerFlex sources, numbers 19 min old");
  assert.equal(out[0].detail.split("\n").length, 20);
  assert.equal(out[1].text, "t99");
});

test("ages that differ say the oldest; two or fewer stay apart", () => {
  const out = foldStale([l("unisphere", 1, 600), l("unisphere", 2, 1200), l("unisphere", 3, 900)], age);
  assert.equal(out[0].text, "3 Unisphere sources, numbers up to 20 min old");
  assert.equal(foldStale([l("mds", 1, 60), l("mds", 2, 60)], age).length, 2);
  assert.equal(foldStale([l("aria", 1, 60), l("aria", 2, 60), l("aria", 3, 60)], age).length, 3); // late vCenters name vCenters

});

test("sources that never answered are not folded in as 0 min old", () => {
  const nv = (n: number) => ({ ...l("unisphere", n, 0), never: true });
  const all = foldStale([nv(1), nv(2), nv(3)], age);
  assert.equal(all[0].text, "3 Unisphere sources, none has answered yet");
  assert.equal(all[0].never, true);
  const some = foldStale([nv(1), l("unisphere", 2, 1200), l("unisphere", 3, 600)], age);
  assert.equal(some[0].text, "3 Unisphere sources, numbers up to 20 min old, 1 never answered");
  assert.ok(!some[0].never);
});
