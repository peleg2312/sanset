// CSV export tests: node --test, TZ=Asia/Jerusalem (npm test sets it).
import { test } from "node:test";
import assert from "node:assert/strict";
import { csvCell, csvName, csvTime, toCSV } from "../src/csv.ts";

test("csv: BOM for Excel, CRLF, quoting, Hebrew, newlines", () => {
  const out = toCSV(["name", "detail"], [["שרת-דואר", 'a "quoted", comma\nnew line'], ["x", 3]]);
  assert.ok(out.startsWith("﻿"), "UTF-8 BOM so Excel reads Hebrew");
  assert.equal(out, '﻿"name","detail"\r\n"שרת-דואר","a ""quoted"", comma\nnew line"\r\n"x","3"\r\n');
});

test("csv: formulas become text, numbers stay numbers", () => {
  assert.equal(csvCell("=HYPERLINK(\"x\")"), `"'=HYPERLINK(""x"")"`);
  assert.equal(csvCell("+1+2"), `"'+1+2"`);
  assert.equal(csvCell("@SUM(A1)"), `"'@SUM(A1)"`);
  assert.equal(csvCell("-db"), `"'-db"`);
  assert.equal(csvCell(-2), `"-2"`);
  assert.equal(csvCell("-2.5"), `"-2.5"`);
  assert.equal(csvCell(undefined), `""`);
  assert.equal(csvCell(null), `""`);
});

test("csv: times in the browser's zone, as Excel reads them", () => {
  assert.equal(csvTime("2026-12-08T16:15:31Z"), "2026-12-08 18:15:31"); // Israel, winter
  assert.equal(csvTime("2026-07-01T21:30:00Z"), "2026-07-02 00:30:00"); // summer, next local day
  assert.equal(csvTime(""), "");
  assert.equal(csvTime("not a time"), "not a time");
  assert.equal(csvName("sanset-changes", new Date("2026-12-08T23:30:00Z")), "sanset-changes-2026-12-09.csv");
});

test("csv: digit-only ids stay text in Excel", () => {
  assert.equal(csvCell("000197900412"), `"=""000197900412"""`);
  assert.equal(csvCell("12345678901234567"), `"=""12345678901234567"""`);
  assert.equal(csvCell("4096"), `"4096"`);
  assert.equal(csvCell(197900412), `"197900412"`); // a real number stays a number
});
