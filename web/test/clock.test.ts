// Day-roll checks at the hours the site's browsers see (npm test sets TZ=Asia/Jerusalem).
import { test } from "node:test";
import assert from "node:assert/strict";
import { tomorrowDate } from "../src/format.ts";

test("tomorrowDate: the local calendar day after, also just after midnight, at month and year end, on DST days", () => {
  const cases: [string, string][] = [
    ["2026-12-09T00:30:00+02:00", "2026-12-10"], // UTC is still Dec 8: toISOString said Dec 9 (today)
    ["2026-12-08T23:55:00+02:00", "2026-12-09"],
    ["2026-12-31T23:59:00+02:00", "2027-01-01"],
    ["2027-02-28T01:00:00+02:00", "2027-03-01"],
    ["2027-03-26T01:30:00+02:00", "2027-03-27"], // summer time starts at 02:00
    ["2027-10-31T01:30:00+02:00", "2027-11-01"], // the second 01:30, after winter time starts
  ];
  for (const [now, want] of cases) assert.equal(tomorrowDate(new Date(now)), want, now);
});
