// Game day: only a detective game blinds the pages that name a cause from the numbers themselves (LUN page).
import { test } from "node:test";
import assert from "node:assert/strict";
import { detective, practice } from "../src/practice.ts";

test("detective() follows the practice entry's blind flag", () => {
  const store = new Map<string, string>();
  (globalThis as { sessionStorage?: unknown }).sessionStorage = {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  };
  assert.equal(detective(), false, "no game");
  store.set("sanset-practice", JSON.stringify({ id: "g1", title: "t", vm: "vm", vc: "vc" }));
  assert.ok(practice());
  assert.equal(detective(), false, "simulated game, verdict shown");
  store.set("sanset-practice", JSON.stringify({ id: "g1", title: "t", vm: "vm", vc: "vc", blind: true }));
  assert.equal(detective(), true, "detective game");
  delete (globalThis as { sessionStorage?: unknown }).sessionStorage;
  assert.equal(detective(), false, "storage off");
});
