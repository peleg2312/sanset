import type { MaxKind, VMStat } from "./data/perf";
// Shared number, size and time formatters. No value imports, so web/test/format.test.ts runs them under plain Node.
//
// Every text the UI writes is English with one 24-hour clock, whatever language the browser is set to:
// a Hebrew or Arabic browser must not turn "Dec 8" into "8 בדצמ׳" or the digits into ٠٨ in the middle of an English page.
// Times are the browser's local time (the site's time zone); the server runs in UTC.

const numFmt = new Intl.NumberFormat("en-US");
/** 12,345 (en-US grouping in every browser). Not finite: "–". */
export function num(n: number): string {
  return Number.isFinite(n) ? numFmt.format(n) : "–";
}

/**
 * Size in binary units, labelled as storage people write them (1 TB = 2^40 bytes, as Unisphere and ONTAP show it).
 * 0 is "" (the column stays quiet); negative keeps its sign; not finite is "–".
 */
export function bytes(n: number): string {
  if (n === 0) return "";
  if (!Number.isFinite(n)) return "–";
  const u = ["B", "KB", "MB", "GB", "TB", "PB", "EB"];
  let i = 0;
  let v = Math.abs(n);
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  // 1023.96 GB would read "1024 GB": move up a unit instead.
  if (i > 0 && v >= 10 && Math.round(v) >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  const t = v >= 10 || i === 0 ? v.toFixed(0) : v.toFixed(1);
  return `${n < 0 ? "−" : ""}${t} ${u[i]}`;
}

/**
 * A rate in bytes per second in decimal units (1 GB/s = 1e9 B/s), the way arrays, switches and Grafana label throughput.
 * Capacity stays binary (bytes). Not finite or 0: "".
 */
export function rateBytes(n: number): string {
  if (!Number.isFinite(n) || n === 0) return "";
  const u = ["B/s", "KB/s", "MB/s", "GB/s", "TB/s"];
  let i = 0;
  let v = Math.abs(n);
  while (v >= 1000 && i < u.length - 1) { v /= 1000; i++; }
  if (i > 0 && v >= 10 && Math.round(v) >= 1000 && i < u.length - 1) { v /= 1000; i++; }
  return `${n < 0 ? "−" : ""}${v >= 10 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${u[i]}`;
}

/** Latency in ms: "4.2 ms"; under 0.05 (NVMe, cache hits) "<0.1 ms" rather than a misleading "0.0 ms". */
export function ms(v: number | null | undefined): string {
  if (v == null || !Number.isFinite(v)) return "–";
  if (v > 0 && v < 0.05) return "<0.1 ms";
  if (v >= 1000) return `${numFmt.format(Math.round(v))} ms`;
  return `${v.toFixed(1)} ms`;
}

/** Short count: 950, 12k, 1.5M. Never "1000k". */
export function kilo(n: number): string {
  if (!Number.isFinite(n)) return "–";
  const a = Math.abs(n);
  const s = n < 0 ? "−" : "";
  if (a >= 999_500) return `${s}${(a / 1e6).toFixed(1)}M`;
  if (a >= 999.5) return `${s}${Math.round(a / 1e3)}k`;
  return `${s}${Math.round(a)}`;
}

/** Short IOPS with one decimal under 10k: 950, 4.5k, 12k, 1.5M. */
export function iopsShort(v: number): string {
  if (!Number.isFinite(v)) return "–";
  if (v >= 9_950 || v < 999.5) return kilo(v);
  return `${(v / 1000).toFixed(1)}k`;
}

/**
 * Whether "×N normal" says anything next to a value: 1.5 times its normal or more (the SAN path's rule). A red
 * value with "×1.0" beside it read as "normal" when the normal is the last 24 hours' median and the thing has been
 * slow all day; there the number stands alone and the normal is in its tooltip.
 */
export function offNormal(v: number | null | undefined, normal: number | null | undefined): boolean {
  return v != null && normal != null && normal > 0 && v / normal >= 1.5;
}

/** ratio: "×2.4" under 10, "×14" from 10. */
export function ratio(x: number): string {
  if (!Number.isFinite(x)) return "–";
  return `×${x < 9.95 ? x.toFixed(1) : numFmt.format(Math.round(x))}`;
}

const toDate = (d: Date | string | number) => (d instanceof Date ? d : new Date(d));
const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const days = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const pad = (n: number) => String(n).padStart(2, "0");
const hhmm = (t: Date) => `${pad(t.getHours())}:${pad(t.getMinutes())}`;
const bad = (t: Date) => Number.isNaN(t.getTime());

/** 24-hour local time, "21:23". */
export function fmtTime(d: Date | string | number): string {
  const t = toDate(d);
  return bad(t) ? "–" : hhmm(t);
}

/** Short local date and time, "Dec 7 21:23". */
export function fmtDateTime(d: Date | string | number): string {
  const t = toDate(d);
  return bad(t) ? "–" : `${months[t.getMonth()]} ${t.getDate()} ${hhmm(t)}`;
}

/** Local time when it is today, else date and time: "21:23" or "Dec 7 21:23" (an incident open since yesterday). */
export function fmtWhen(d: Date | string | number, now: Date = new Date()): string {
  const t = toDate(d);
  return bad(t) ? "–" : localDate(t) === localDate(now) ? hhmm(t) : fmtDateTime(t);
}

/** Local day and month, "Dec 7". */
export function fmtDayMonth(d: Date | string | number): string {
  const t = toDate(d);
  return bad(t) ? "–" : `${months[t.getMonth()]} ${t.getDate()}`;
}

/** Local date with year, "Dec 7, 2026". */
export function fmtDate(d: Date | string | number): string {
  const t = toDate(d);
  return bad(t) ? "–" : `${months[t.getMonth()]} ${t.getDate()}, ${t.getFullYear()}`;
}

/** Day heading, "Tuesday, December 8" (long month names). */
const longMonths = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];
export function fmtDayHeading(d: Date | string | number): string {
  const t = toDate(d);
  return bad(t) ? "–" : `${days[t.getDay()]}, ${longMonths[t.getMonth()]} ${t.getDate()}`;
}

/** The local calendar day, "2026-12-08" (not the UTC day toISOString gives: that is yesterday after midnight in Israel). */
export function localDate(d: Date | string | number = new Date()): string {
  const t = toDate(d);
  return bad(t) ? "" : `${t.getFullYear()}-${pad(t.getMonth() + 1)}-${pad(t.getDate())}`;
}

/** Tomorrow's calendar date in the browser's zone, YYYY-MM-DD (a date input's min). Not
 *  Date.now() + 24 h through toISOString: that is the UTC date, today between 00:00 and 02:00 in Israel. */
export function tomorrowDate(now: Date = new Date()): string {
  return localDate(new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 12));
}

/** The browser's IANA time zone ("Asia/Jerusalem"), "" when the browser does not say. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "";
  } catch {
    return "";
  }
}

/** Copy text; works over plain HTTP too, where navigator.clipboard does not exist. Resolves false when it could not. */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard && (globalThis as { isSecureContext?: boolean }).isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // fall through to the old way
  }
  if (typeof document === "undefined") return false;
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.setAttribute("readonly", "");
  ta.style.position = "fixed";
  ta.style.top = "-1000px";
  ta.style.opacity = "0";
  document.body.appendChild(ta);
  const sel = document.getSelection();
  const prev = sel && sel.rangeCount > 0 ? sel.getRangeAt(0) : null;
  ta.select();
  let ok = false;
  try {
    ok = document.execCommand("copy");
  } catch {
    ok = false;
  }
  ta.remove();
  if (prev && sel) {
    sel.removeAllRanges();
    sel.addRange(prev);
  }
  return ok;
}

/** Days until full, the same words everywhere: "93 days", "<1 day", "over 10 years" past 3650 days (a nearly flat
 * trend would say "27 trillion days"), "not growing" for no date. Sentences: "full in " + fmtDays(d). */
export function fmtDays(d: number | null | undefined): string {
  if (d == null || !Number.isFinite(d)) return "not growing";
  if (d > 3650) return "over 10 years";
  if (d < 1) return "<1 day";
  const n = Math.round(d);
  return `${num(n)} day${n === 1 ? "" : "s"}`;
}

/** "1 LUN", "2 LUNs": a list's plural label for a count (labels are plain English plurals ending in "s"). */
export function countLabel(n: number, plural: string): string {
  return n === 1 ? plural.replace(/s$/, "") : plural;
}

/** A byte rate where "not known" (null, undefined, NaN) is "–" and a real 0 is "0 B/s": never 0 for unknown. */
export function bps(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n)) return "–";
  return n === 0 ? "0 B/s" : rateBytes(n);
}

/** A byte rate in MB/s alone (decimal) for a column headed "MB/s": 0.4, 12, 1,250. "<0.1" under 50 kB/s; "–" when unknown. */
export function mbPerSec(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n) || n < 0) return "–";
  const v = n / 1e6;
  if (v === 0) return "0";
  if (v < 0.05) return "<0.1";
  return v >= 10 ? numFmt.format(Math.round(v)) : v.toFixed(1);
}

/** IOPS: whole numbers, "k"/"M" above 999 (kilo); "–" when unknown. */
export function iops(n: number | null | undefined): string {
  return n == null || !Number.isFinite(n) ? "–" : kilo(n);
}

/** "read 1.2k / write 340": the read and write halves of IOPS or MB/s for a tooltip; "" when neither is known. */
export function splitText(read: number | null | undefined, write: number | null | undefined, fmt: (n: number | null | undefined) => string): string {
  if (read == null && write == null) return "";
  return `read ${fmt(read)} / write ${fmt(write)}`;
}

// Load numbers (IOPS and throughput) for the LUN list, LUN page and host page. "–" is not known, never 0;
// a real 0 shows as "0". Throughput is bytes per second from the API, shown decimal (rateBytes).

const known = (n: number | null | undefined): n is number => n != null && Number.isFinite(n);

/** IOPS as shown in a cell: "1,240", "–" when not known. */
export function iopsText(n: number | null | undefined): string {
  return known(n) ? (n >= 9_950 ? iopsShort(n) : Math.round(n).toLocaleString("en-US")) : "–";
}

/** Bytes per second: "12 MB/s", "0 B/s" for a real zero, "–" when not known. */
export function bpsText(n: number | null | undefined): string {
  if (!known(n)) return "–";
  return n === 0 ? "0 B/s" : rateBytes(n) || "0 B/s";
}

/** "read 1.2k, write 800" (or one of them), "" when the split is not known. */
export function splitKnown(read: number | null | undefined, write: number | null | undefined, fmt: (n: number | null | undefined) => string): string {
  const parts = [known(read) ? `read ${fmt(read)}` : "", known(write) ? `write ${fmt(write)}` : ""].filter(Boolean);
  return parts.join(", ");
}

/** Tooltip of an IOPS cell: the read/write split, or why there is none. */
export function iopsTitle(s: VMStat | null | undefined): string {
  if (!s || !known(s.IOPS)) return "";
  const sp = splitKnown(s.ReadIOPS, s.WriteIOPS, iopsText);
  const grp = s.Scope === "group" ? "Whole storage group. " : "";
  return `${grp}${sp ? `${sp} IOPS` : "Read and write are not reported separately by this source"}`;
}

/** Tooltip of a MB/s cell. */
export function bpsTitle(s: VMStat | null | undefined): string {
  if (!s || !known(s.Bps)) return "";
  const sp = splitKnown(s.ReadBps, s.WriteBps, bpsText);
  const grp = s.Scope === "group" ? "Whole storage group. " : "";
  return `${grp}${sp || "Read and write are not reported separately by this source"}`;
}

/** The sum of the VMs' numbers (Aria) next to the array's total for the LUN: "1,200 IOPS, 45 MB/s". */
export function totalText(iops: number | null | undefined, bps: number | null | undefined): string {
  return [known(iops) ? `${iopsText(iops)} IOPS` : "", known(bps) ? bpsText(bps) : ""].filter(Boolean).join(", ") || "–";
}

/** The two halves added where either is known, else undefined: IOPS read + write of a VM. */
export function sumKnown(a: number | null | undefined, b: number | null | undefined): number | undefined {
  return known(a) || known(b) ? (known(a) ? a : 0) + (known(b) ? b : 0) : undefined;
}

// Average and max (docs/sources.md, "Peaks"): every IOPS and MB/s number shows the window's average and its
// highest point, and says which highest point it is. An average is never called a peak.

/** What a max is, for a tooltip or legend. */
export function maxWhat(kind: MaxKind | undefined): string {
  switch (kind) {
    case "peak": return "worst 20 s within a 5-min cycle (Aria peak)";
    case "avg5": return "highest 5-min average (this Aria keeps no peaks, so not the worst moment)";
    case "array": return "highest array sample (Harvest, finer than 5 min)";
    case "array5": return "highest 5-min array sample (the array samples every 5 min)";
    default: return "highest";
  }
}

/** The short name of a max for a cell or legend: "max" for a real peak or finer samples, "max 5-min avg" otherwise. */
export function maxShort(kind: MaxKind | undefined): string {
  return kind === "avg5" ? "max 5-min avg" : kind === "array5" ? "max 5-min" : "max";
}

/** "1,240 IOPS · max 3,900": average and max; the max part left out when not known. */
export function avgMaxText(avg: number | null | undefined, max: number | null | undefined, fmt: (n: number | null | undefined) => string, kind?: MaxKind, unit = ""): string {
  const a = `${fmt(avg)}${unit && known(avg) ? ` ${unit}` : ""}`;
  return maxAdds(avg, max, fmt) ? `${a} · ${maxShort(kind)} ${fmt(max)}` : a;
}

/** A max is worth showing only when it says more than the average beside it (UX audit F38): at a 5-min step
 * over a 15-min window the max is often the average itself ("140 max 5m 140"), which looks like data but tells nothing. */
export function maxAdds(avg: number | null | undefined, max: number | null | undefined, fmt?: (n: number) => string): boolean {
  if (!known(avg) || !known(max)) return false;
  if (max <= avg * 1.02) return false;
  return !fmt || fmt(max) !== fmt(avg);
}

// Windows (UX audit F106): the same headroom read "111%" on Health, "120% of 85%" on Capacity and "115%" on the
// node page because each page reads a different window. Every headroom (or busy) value says its window.

/** The window a number was read over. */
export type ValueWindow = "now" | "15m" | "range" | "p95-7d" | "daily";

const windowWords: Record<ValueWindow, string> = {
  now: "now",
  "15m": "15-min avg",
  range: "average over the range",
  "p95-7d": "busiest daily p95, 7 days",
  daily: "daily average",
};

const windowShort: Record<ValueWindow, string> = { now: "now", "15m": "15 min", range: "range avg", "p95-7d": "p95 7 d", daily: "daily" };

/** "15-min avg", "busiest daily p95, 7 days": the label that goes beside a value read over w (short: for a narrow cell). */
export function windowLabel(w: ValueWindow, short = false): string {
  return short ? windowShort[w] : windowWords[w];
}

/** A headroom (% of the optimal point, or % busy) with its window: "124% (15-min avg)". */
export function headroomText(v: number | null | undefined, w: ValueWindow): string {
  if (v == null || !Number.isFinite(v)) return "–";
  return `${v < 10 ? v.toFixed(1) : Math.round(v)}% (${windowWords[w]})`;
}
