import { test } from "node:test";
import assert from "node:assert/strict";
import { tpl24 } from "../src/uplot24.ts";

test("uPlot date templates become 24 h", () => {
  assert.equal(tpl24("{h}{aa}"), "{HH}:00");
  assert.equal(tpl24("{h}:{mm}{aa}"), "{HH}:{mm}");
  assert.equal(tpl24("{M}/{D}"), "{D} {MMM}");
  assert.equal(tpl24("\n{M}/{D}/{YY}"), "\n{D} {MMM} {YY}");
  assert.equal(tpl24("{WWW} {MMM} {D} {YYYY} {h}:{mm}:{ss}{aa}"), "{WWW} {MMM} {D} {YYYY} {HH}:{mm}:{ss}");
});
