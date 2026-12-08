// Filter changes and Back (web/src/history.ts): a new filter adds a history entry, typing shares one.
import { test } from "node:test";
import assert from "node:assert/strict";
import { changedKeys, replaceFor, TYPING_MS } from "../src/history.ts";

const q = (s: string) => new URLSearchParams(s);

test("changedKeys names only the parameters that differ", () => {
  assert.deepEqual(changedKeys(q("a=1&b=2"), q("a=1&b=3")), ["b"]);
  assert.deepEqual(changedKeys(q("a=1"), q("b=1")), ["a", "b"]);
  assert.deepEqual(changedKeys(q("a=1&b=2"), q("b=2&a=1")), []);
});

test("a new filter adds an entry; typing in one box replaces it", () => {
  const steps: { path: string; from: string; to: string; dt: number; replace: boolean }[] = [
    { path: "/vms", from: "", to: "vc=vc01", dt: 0, replace: false }, // pick a vCenter: Back undoes it
    { path: "/vms", from: "vc=vc01", to: "vc=vc01&q=d", dt: 5000, replace: false }, // first key typed
    { path: "/vms", from: "vc=vc01&q=d", to: "vc=vc01&q=db", dt: 200, replace: true }, // next keys: same entry
    { path: "/vms", from: "vc=vc01&q=db", to: "vc=vc01&q=db0", dt: 300, replace: true },
    { path: "/vms", from: "vc=vc01&q=db0", to: "vc=vc01&q=db0&rdm=1", dt: 100, replace: false }, // another filter
    { path: "/vms", from: "vc=vc01&q=db0&rdm=1", to: "vc=vc01&q=db0", dt: 2000, replace: false }, // turned off again later
    { path: "/vms", from: "vc=vc01&q=db0", to: "vc=vc01&q=db01", dt: TYPING_MS + 1, replace: false }, // typing resumed later
    { path: "/luns", from: "", to: "q=db01", dt: 100, replace: false }, // other page
    { path: "/luns", from: "q=db01", to: "q=db01", dt: 100, replace: true }, // nothing changed: never a new entry
  ];
  let now = 1_000_000;
  for (const [i, s] of steps.entries()) {
    now += s.dt;
    assert.equal(replaceFor(s.path, q(s.from), q(s.to), now), s.replace, `step ${i}: ${s.from} -> ${s.to}`);
  }
});
