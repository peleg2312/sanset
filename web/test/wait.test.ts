// Ask's waiting time (web/src/wait.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { waitText } from "../src/wait.ts";

test("waiting time reads in seconds, then minutes", () => {
  for (const [s, want] of [[3, "3 s"], [59, "59 s"], [60, "1 min 00 s"], [65, "1 min 05 s"], [180, "3 min 00 s"]] as const) assert.equal(waitText(s), want);
});
