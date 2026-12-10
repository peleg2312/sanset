// Formatter tests: node --test (Node 22 strips the types). Run with TZ=Asia/Jerusalem (npm test sets it) so the
// DST checks below see Israel's clock changes; the site's browsers are there and the server pods are in UTC.
import { test } from "node:test";
import assert from "node:assert/strict";
import { bps, iops, mbPerSec, splitText, bytes, fmtDate, fmtDateTime, fmtDayHeading, fmtDayMonth, fmtTime, fmtWhen, iopsShort, kilo, localDate, ms, num, offNormal, rateBytes, ratio } from "../src/format.ts";

const TiB = 2 ** 40;

test("bytes: binary units, PB scale, odd values", () => {
  const cases: [number, string][] = [
    [0, ""],
    [512, "512 B"],
    [1536, "1.5 KB"],
    [5 * 2 ** 30, "5.0 GB"],
    [181 * TiB, "181 TB"],
    [1023.97 * 2 ** 30, "1.0 TB"], // not "1024 GB"
    [3.4 * 1024 * TiB, "3.4 PB"],
    [40 * 1024 * TiB, "40 PB"], // beyond 2^53 bytes: still exact enough
    [-2 * TiB, "−2.0 TB"],
    [NaN, "–"],
    [Infinity, "–"],
  ];
  for (const [n, want] of cases) assert.equal(bytes(n), want, `bytes(${n})`);
});

test("ms: sub-millisecond, big and broken values", () => {
  const cases: [number | null | undefined, string][] = [
    [null, "–"], [undefined, "–"], [NaN, "–"], [Infinity, "–"],
    [0, "0.0 ms"], [0.03, "<0.1 ms"], [0.2, "0.2 ms"], [4.25, "4.3 ms"], [12345.6, "12,346 ms"],
  ];
  for (const [v, want] of cases) assert.equal(ms(v), want, `ms(${v})`);
});

test("kilo and iopsShort: millions, never 1000k", () => {
  const k: [number, string][] = [[0, "0"], [999, "999"], [999.6, "1k"], [12_400, "12k"], [999_600, "1.0M"], [2_345_678, "2.3M"], [-5_000, "−5k"], [NaN, "–"]];
  for (const [v, want] of k) assert.equal(kilo(v), want, `kilo(${v})`);
  const i: [number, string][] = [[950, "950"], [4_520, "4.5k"], [9_960, "10k"], [12_000, "12k"], [1_500_000, "1.5M"]];
  for (const [v, want] of i) assert.equal(iopsShort(v), want, `iopsShort(${v})`);
});

test("num and ratio: en-US digits, not finite", () => {
  assert.equal(num(36180), "36,180");
  assert.equal(num(NaN), "–");
  assert.equal(ratio(2.44), "×2.4");
  assert.equal(ratio(14.2), "×14");
  assert.equal(ratio(Infinity), "–");
});

const inIsrael = Intl.DateTimeFormat().resolvedOptions().timeZone === "Asia/Jerusalem";

test("times are 24 h local English, in any browser language", { skip: !inIsrael && "needs TZ=Asia/Jerusalem" }, () => {
  const t = "2026-12-08T22:05:00Z"; // 00:05 on Dec 9 in Israel
  assert.equal(fmtTime(t), "00:05");
  assert.equal(fmtDateTime(t), "Dec 9 00:05");
  assert.equal(fmtDayMonth(t), "Dec 9");
  assert.equal(fmtDate(t), "Dec 9, 2026");
  assert.equal(fmtDayHeading(t), "Wednesday, December 9");
  assert.equal(localDate(new Date(t)), "2026-12-09"); // toISOString would say 2026-12-08
  assert.equal(fmtTime("garbage"), "–");
  assert.equal(localDate("garbage"), "");
});

test("DST days in Israel: clock changes show local wall time", { skip: !inIsrael && "needs TZ=Asia/Jerusalem" }, () => {
  // Oct 25 2026: 02:00 IDT goes back to 01:00 IST. 22:30Z and 23:30Z are both "01:30" local.
  assert.equal(fmtTime("2026-10-24T22:30:00Z"), "01:30");
  assert.equal(fmtTime("2026-10-24T23:30:00Z"), "01:30");
  assert.equal(fmtTime("2026-10-25T10:00:00Z"), "12:00");
  // Mar 27 2026: 02:00 IST jumps to 03:00 IDT.
  assert.equal(fmtTime("2026-03-26T23:59:00Z"), "01:59");
  assert.equal(fmtTime("2026-03-27T00:00:00Z"), "03:00");
});

test("a source's numbers age: none when it never answered", async () => {
  const { ageText, numbersAge } = await import("../src/stalelate.ts");
  assert.equal(numbersAge(null), "");
  assert.equal(numbersAge(undefined), "");
  assert.equal(numbersAge(0), " Its numbers are 0 min old.");
  assert.equal(numbersAge(21 * 60), " Its numbers are 21 min old.");
  assert.equal(ageText(3 * 3600), "3 h");
});

test("offNormal: a ratio shows only from 1.5 times normal (no \"×1.0\" next to a red value)", () => {
  const cases: [number | null, number | null | undefined, boolean][] = [
    [12, 11.8, false], // slow all day against a 24 h median
    [12, 8, true], [12, 8.1, false], [6, 2, true], [6, 0, false], [6, null, false], [null, 2, false], [6, undefined, false],
  ];
  for (const [v, n, want] of cases) assert.equal(offNormal(v, n), want, `${v} vs ${n}`);
});

test("fmtWhen: time today, date and time on another local day (Israel)", () => {
  const now = new Date("2026-12-08T10:00:00Z"); // 12:00 in Israel
  assert.equal(fmtWhen("2026-12-08T07:12:00Z", now), "09:12");
  assert.equal(fmtWhen("2026-12-07T21:40:00Z", now), "Dec 7 23:40"); // yesterday evening: not "23:40"
  assert.equal(fmtWhen("2026-12-07T22:30:00Z", now), "00:30"); // after local midnight: today, though UTC says Dec 7
  assert.equal(fmtWhen("nope", now), "–");
});

test("fmtDays: capped at 10 years, never trillions of days", async () => {
  const { fmtDays } = await import("../src/format.ts");
  const cases: [number | null | undefined, string][] = [
    [null, "not growing"], [undefined, "not growing"], [Infinity, "not growing"], [0.4, "<1 day"], [1, "1 day"],
    [93.4, "93 days"], [1234, "1,234 days"], [3650, "3,650 days"], [3651, "over 10 years"], [27376527063433, "over 10 years"],
  ];
  for (const [d, want] of cases) assert.equal(fmtDays(d), want, String(d));
});

test("rateBytes: decimal units for throughput (1 GB/s = 1e9 B/s)", () => {
  const cases: [number, string][] = [
    [0, ""], [NaN, ""], [512, "512 B/s"], [1500, "1.5 KB/s"], [2.5e6, "2.5 MB/s"], [14.47e9, "14 GB/s"], [1.2e9, "1.2 GB/s"], [999_600, "1.0 MB/s"], [3e12, "3.0 TB/s"],
  ];
  for (const [n, want] of cases) assert.equal(rateBytes(n), want, `rateBytes(${n})`);
});

test("load formatters: unknown is a dash, real zero is zero, decimal units", () => {
  assert.equal(bps(null), "–");
  assert.equal(bps(undefined), "–");
  assert.equal(bps(NaN), "–");
  assert.equal(bps(0), "0 B/s");
  assert.equal(bps(12_500_000), "13 MB/s");
  assert.equal(mbPerSec(null), "–");
  assert.equal(mbPerSec(0), "0");
  assert.equal(mbPerSec(20_000), "<0.1");
  assert.equal(mbPerSec(1_500_000), "1.5");
  assert.equal(mbPerSec(250_000_000), "250");
  assert.equal(mbPerSec(1_250_000_000), "1,250");
  assert.equal(iops(null), "–");
  assert.equal(iops(0), "0");
  assert.equal(iops(950), "950");
  assert.equal(iops(12_400), "12k");
  assert.equal(splitText(null, null, iops), "");
  assert.equal(splitText(1200, 340, iops), "read 1k / write 340");
  assert.equal(splitText(1200, null, iops), "read 1k / write –");
});

test("average and max: the max says what it is, never a peak for an average", async () => {
  const { avgMaxText, iopsText, maxShort, maxWhat } = await import("../src/format.ts");
  assert.equal(avgMaxText(1240, 3900, iopsText, "peak", "IOPS"), "1,240 IOPS · max 3,900");
  assert.equal(avgMaxText(1240, 1500, iopsText, "avg5"), "1,240 · max 5-min avg 1,500");
  assert.equal(avgMaxText(1240, null, iopsText, "peak"), "1,240");
  assert.equal(avgMaxText(null, 5, iopsText, "array"), "–");
  assert.equal(maxShort("array5"), "max 5-min");
  assert.ok(!maxWhat("avg5").startsWith("worst") && maxWhat("peak").includes("20 s"));
  assert.ok(maxWhat("array5").includes("every 5 min"));
});
