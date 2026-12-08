// LUN page "Why" sentence: a missing normal reads as words, not "(normal –)".
import { test } from "node:test";
import assert from "node:assert/strict";
import { normalPhrase } from "../src/normalphrase.ts";

test("normal phrase in a sentence", () => {
  const cases: [string, string][] = [
    ["1.2 ms", "normal 1.2 ms"],
    ["–", "no 4-week normal yet"], // ms(null): a NetApp LUN or VMs with no normal yet (seen live)
    ["not known yet", "no 4-week normal yet"], // storage group with under 3 days of history
    ["", "no 4-week normal yet"],
  ];
  for (const [n, want] of cases) assert.equal(normalPhrase(n), want, n);
});
