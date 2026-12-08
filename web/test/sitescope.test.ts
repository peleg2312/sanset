// Pages that do not follow the site picker say so (web/src/sitescope.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { everySiteNote } from "../src/sitescope.ts";

test("every-site note", () => {
  assert.equal(everySiteNote(""), "");
  assert.equal(everySiteNote("maof"), "Every site: this page is not narrowed to maof.");
});
