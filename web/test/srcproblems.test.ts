// Source data problems read as words on the Sources page.
import { test } from "node:test";
import assert from "node:assert/strict";
import { problemLines } from "../src/srcproblems.ts";

test("problems: words, counts, most frequent first, unknown kinds still read", () => {
  assert.deepEqual(problemLines(undefined), []);
  assert.deepEqual(problemLines({ json_repaired: 12, session_expired: 1, some_new_kind: 3, zero: 0 }), [
    "answer had unescaped text, repaired and read (12)",
    "some new kind (3)",
    "session expired mid-read, signed in again",
  ]);
});
