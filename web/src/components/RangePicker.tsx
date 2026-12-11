import { useSearchParams } from "react-router-dom";

/**
 * One time range for every chart on a page, kept in the URL (?range=), so all
 * charts on the page show the same window and a link or Back keeps it. The
 * API reads any of these (rangeParam: Go durations or whole days).
 */
export const CHART_RANGES: [string, string, string][] = [
  ["1h", "1h", "1 hour"], ["3h", "3h", "3 hours"], ["6h", "6h", "6 hours"], ["12h", "12h", "12 hours"],
  ["24h", "24h", "24 hours"], ["7d", "7d", "7 days"], ["30d", "30d", "30 days"],
];
const OLD: Record<string, string> = { "168h": "7d", "720h": "30d" }; // links written before the shared picker

export const DEFAULT_RANGE = "6h";

/** Seconds in a range ("6h", "7d"). */
export function rangeSecs(r: string): number {
  const m = /^(\d+)([hd])$/.exec(r);
  return m ? Number(m[1]) * (m[2] === "d" ? 86400 : 3600) : 6 * 3600;
}

/** "6 hours" for "6h". */
export const rangeWords = (r: string) => CHART_RANGES.find((x) => x[0] === r)?.[2] ?? r;

/** The page's chart range from the URL, and a setter that keeps the rest of the URL. */
export function useChartRange(def = DEFAULT_RANGE): [string, (r: string) => void] {
  const [sp, setSp] = useSearchParams();
  const raw = sp.get("range") ?? "";
  const r = OLD[raw] ?? raw;
  const cur = CHART_RANGES.some((x) => x[0] === r) ? r : def;
  const set = (v: string) =>
    setSp((prev) => {
      const n = new URLSearchParams(prev);
      if (v === def) n.delete("range");
      else n.set("range", v);
      return n;
    }, { replace: true });
  return [cur, set];
}

/** The range buttons: 1h 3h 6h 12h 24h 7d 30d. */
export function RangePicker({ value, onChange, className }: { value: string; onChange: (r: string) => void; className?: string }) {
  return (
    <div className={`seg sm rng-pick${className ? ` ${className}` : ""}`} role="group" aria-label="Time range for every chart on this page">
      {CHART_RANGES.map(([k, short, long]) => (
        <button key={k} type="button" aria-pressed={value === k} title={long} onClick={() => onChange(k)}>{short}</button>
      ))}
    </div>
  );
}

/** The window every chart on the page draws: [now - range, now] in seconds. */
export function chartWindow(r: string, now = Math.floor(Date.now() / 60000) * 60): [number, number] {
  return [now - rangeSecs(r), now];
}
