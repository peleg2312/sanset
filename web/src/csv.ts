// CSV files for the list exports (What changed, Reclaim, No I/O). Written for Excel on the site's Windows
// desktops: a UTF-8 BOM (without it Excel reads Hebrew and "·" as cp1255/cp1252 garbage), CRLF line ends,
// every cell quoted, and a cell that starts like a formula ("=", "+", "-", "@") made text so Excel does
// not run it. Times are written in the browser's time zone as "YYYY-MM-DD HH:MM:SS", which Excel reads as
// a date, not as a UTC ISO string. Tested under Node: web/test/csv.test.ts.

type Cell = string | number | boolean | null | undefined;

/** One CSV cell, quoted. */
export function csvCell(v: Cell): string {
  let s = v === null || v === undefined ? "" : String(v);
  if (/^[=+\-@\t\r]/.test(s) && !/^[-+]?\d+(\.\d+)?(e[-+]?\d+)?$/i.test(s)) s = `'${s}`;
  // A digit-only text id ("000197900412", a 15+ digit id) would open in Excel as a number without its zeros.
  if (typeof v === "string" && /^\d+$/.test(s) && ((s.length > 1 && s[0] === "0") || s.length >= 11)) return `"${`="${s}"`.replace(/"/g, '""')}"`;
  return `"${s.replace(/"/g, '""')}"`;
}

/** The whole file: BOM, header, rows, CRLF. */
export function toCSV(header: string[], rows: Cell[][]): string {
  return "﻿" + [header.map(csvCell).join(","), ...rows.map((r) => r.map(csvCell).join(","))].join("\r\n") + "\r\n";
}

/** An API time (RFC 3339) as local "YYYY-MM-DD HH:MM:SS"; "" stays "", a bad value is kept as is. */
export function csvTime(iso: string | undefined | null): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

/** "sanset-changes" -> "sanset-changes-2026-12-08.csv" (local date), so two exports do not overwrite. */
export function csvName(base: string, now = new Date()): string {
  return `${base}-${csvTime(now.toISOString()).slice(0, 10)}.csv`;
}

/** Saves text as a file. The link is in the page while it is clicked and the URL is freed later: Firefox
 * drops a download whose blob URL is revoked at once. */
export function download(name: string, text: string, type = "text/csv;charset=utf-8") {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(new Blob([text], { type }));
  a.download = name;
  a.style.display = "none";
  document.body.appendChild(a);
  a.click();
  setTimeout(() => {
    URL.revokeObjectURL(a.href);
    a.remove();
  }, 10_000);
}
