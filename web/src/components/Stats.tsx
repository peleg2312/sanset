import { memo } from "react";
import { NORMAL_UNREADABLE, normalHint } from "../notefold";
import { useQuery } from "@tanstack/react-query";
import { api, iops, kilo, mbPerSec, ms, num, offNormal, ratio, splitText, type MaxKind, type VMStat } from "../api";
import { maxAdds, maxWhat } from "../format";

// Row cells ask for one VM's (or storage group's, or PowerFlex volume's) numbers; the batcher collects every key asked
// for within 25 ms and makes one call, so a page of 100 virtual rows costs one request, not 100.
export type StatKind = "vm" | "group" | "pflex" | "ontap" | "lun" | "vast";
const endpoint: Record<StatKind, [string, string]> = { vm: ["/api/vmstats", "vm"], group: ["/api/groupstats", "g"], pflex: ["/api/pflexstats", "v"], ontap: ["/api/ontapstats", "v"], lun: ["/api/lunstats", "l"], vast: ["/api/vaststats", "v"] };
type Waiter = { kind: StatKind; name: string; resolve: (v: VMStat | null) => void; reject: (e: unknown) => void };
let queue: Waiter[] = [];
let timer: ReturnType<typeof setTimeout> | null = null;

function flush() {
  const all = queue;
  queue = [];
  timer = null;
  for (const kind of Object.keys(endpoint) as StatKind[]) {
    const batch = all.filter((w) => w.kind === kind);
    const names = [...new Set(batch.map((w) => w.name))];
    const [path, param] = endpoint[kind];
    for (let i = 0; i < names.length; i += 150) {
      const part = names.slice(i, i + 150);
      const url = `${path}?${part.map((n) => `${param}=${encodeURIComponent(n)}`).join("&")}`;
      api<Record<string, VMStat>>(url)
        .then((m) => batch.filter((w) => part.includes(w.name)).forEach((w) => w.resolve(m[w.name] ?? null)))
        .catch((e) => batch.filter((w) => part.includes(w.name)).forEach((w) => w.reject(e)));
    }
  }
}

/** One row's numbers in a list: kind and name, as useStat takes them. */
export type StatRef = readonly [StatKind, string];
export const statRefKey = (r: StatRef) => `${r[0]}|${r[1]}`;

/**
 * The numbers of many rows at once (one page of a list): one call per kind and 150 names, answered as
 * one object keyed by statRefKey. The lists ask once per page, not once per cell.
 */
export async function loadStats(refs: (StatRef | null)[], signal?: AbortSignal): Promise<Record<string, VMStat>> {
  const byKind = new Map<StatKind, Set<string>>();
  for (const r of refs) if (r && r[1]) (byKind.get(r[0]) ?? byKind.set(r[0], new Set()).get(r[0])!).add(r[1]);
  const out: Record<string, VMStat> = {};
  const calls: Promise<void>[] = [];
  for (const [kind, set] of byKind) {
    const names = [...set];
    const [path, param] = endpoint[kind];
    for (let i = 0; i < names.length; i += 150) {
      const part = names.slice(i, i + 150);
      calls.push(api<Record<string, VMStat>>(`${path}?slim=1&${part.map((n) => `${param}=${encodeURIComponent(n)}`).join("&")}`, signal).then((m) => {
        for (const n of part) if (m[n]) out[`${kind}|${n}`] = m[n];
      }));
    }
  }
  await Promise.all(calls);
  return out;
}

export function loadStat(kind: StatKind, name: string): Promise<VMStat | null> {
  return new Promise((resolve, reject) => {
    queue.push({ kind, name, resolve, reject });
    if (!timer) timer = setTimeout(flush, 25);
  });
}

export function useStat(name: string, kind: StatKind = "vm") {
  return useQuery({ queryKey: ["stat", kind, name], queryFn: () => loadStat(kind, name), staleTime: 60_000, retry: false, enabled: name !== "" });
}

/** A 24 h line. `fluid` fills the parent's width (up to 96 px in tables); the stroke keeps its weight when stretched. */
export function Spark({ points, state, w = 60, h = 22, fluid }: { points: number[]; state?: string; w?: number; h?: number; fluid?: boolean }) {
  if (points.length < 2) return <span className="muted">–</span>;
  const max = Math.max(...points, 1);
  const min = Math.min(...points, 0);
  const sx = w / (points.length - 1);
  const d = points.map((v, i) => `${i ? "L" : "M"}${(i * sx).toFixed(1)},${(h - 2 - ((v - min) / (max - min || 1)) * (h - 4)).toFixed(1)}`).join(" ");
  const stroke = state === "crit" ? "#cf3f1c" : state === "warn" ? "#8a5a00" : "#463c55";
  return (
    <svg className={fluid ? "spark fluid" : "spark"} width={fluid ? "100%" : w} height={h} viewBox={`0 0 ${w} ${h}`} preserveAspectRatio={fluid ? "none" : undefined} aria-hidden="true">
      <path d={d} fill="none" stroke={stroke} strokeWidth={1.5} strokeLinejoin="round" vectorEffect={fluid ? "non-scaling-stroke" : undefined} />
    </svg>
  );
}

/** A small shimmer while a cell's numbers load; "–" is kept for loaded-but-empty. */
const CellSkel = () => <span className="skel cell-sk" aria-hidden="true" />;

// The 4-week normals the API adds to the stats (WriteNormal, ReadNormal).
type Normals = VMStat & { WriteNormal?: number | null; ReadNormal?: number | null };

/*
 * List cells. PagedTable fetches a page's numbers in one call and hands each row its own: these only draw
 * what the API sent ready (WState, Normal, Line), no hook and no arithmetic per cell.
 * `st` undefined: still loading; null: loaded, nothing known.
 */
type Dressed = Normals & { WState?: string; RState?: string; Normal?: number | null; NormalDays?: number; Line?: string };
export type RowStat = VMStat | null | undefined;

/** The 28-day normal was not readable (metrics history failed): one muted "?" with the reason on hover, where the normal would show. */

function Lat({ v, st, normal, what, days, unread }: { v: number; st?: string; normal: number | null | undefined; what: string; days: number; unread?: boolean }) {
  const hot = st === "crit" || st === "warn";
  const normalText = `Normal ${what}: ${normal != null ? ms(normal) : "–"}, median of the last ${days === 1 ? "24 hours" : "4 weeks"}`;
  const off = offNormal(v, normal);
  // Every row with a normal says what it is on hover, not only the slow ones: "is 2 ms normal here?".
  const noNormal = normalHint(unread, normal) != null;
  const title = noNormal ? NORMAL_UNREADABLE : normal ? (off ? `${normalText}: now ${ratio(v / normal)}` : `${normalText}, about the same`) : undefined;
  return (
    <>
      <b className={hot ? st : undefined} style={{ fontWeight: hot ? 700 : 400 }} title={title}>{ms(v)}</b>
      {noNormal && <small className="muted" title={NORMAL_UNREADABLE}> ?</small>}
      {hot && off && <small className="lat-x" title={normalText}>{ratio(v / normal!)}</small>}
    </>
  );
}

export const StatWrite = memo(function StatWrite({ s }: { s: RowStat }) {
  if (s === undefined) return <CellSkel />;
  const d = s as Dressed | null;
  if (!d || d.Write == null) return <span className="muted">–</span>;
  return <Lat v={d.Write} st={d.WState} normal={d.Normal} days={d.NormalDays ?? 28} what="write" unread={d.NormalUnreadable} />;
});

export const StatRead = memo(function StatRead({ s }: { s: RowStat }) {
  if (s === undefined) return <CellSkel />;
  const d = s as Dressed | null;
  if (d?.Read == null) return <span className="muted">–</span>;
  return <Lat v={d.Read} st={d.RState} normal={d.ReadNormal} days={28} what="read" unread={d.NormalUnreadable} />;
});

export const StatLine = memo(function StatLine({ s }: { s: RowStat }) {
  if (s === undefined) return <CellSkel />;
  const d = s as Dressed | null;
  // A number but no line: the metrics store holds under two half-hour points of it yet (new install or restart).
  if (!d?.Line) return <span className="muted" title={d?.Write != null ? "Fewer than two half-hour points in the last 24 hours yet: the line fills as history builds" : undefined}>–</span>;
  const stroke = d.WState === "crit" ? "#cf3f1c" : d.WState === "warn" ? "#8a5a00" : "#463c55";
  return (
    <svg className="spark fluid" width="100%" height={22} viewBox="0 0 96 22" preserveAspectRatio="none" aria-hidden="true">
      <path d={d.Line} fill="none" stroke={stroke} strokeWidth={1.5} strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
    </svg>
  );
});

/** The max under a list cell's average, small: "max 3.9k" (the cell's tooltip says which max it is). */
function MaxPart({ v, avg, kind, fmt }: { v: number | null | undefined; avg: number; kind: MaxKind | undefined; fmt: (n: number) => string }) {
  // The max equal to the average beside it tells nothing (UX audit F38): left out, the tooltip still has it.
  if (v == null || !Number.isFinite(v) || !maxAdds(avg, v, fmt)) return null;
  // "max 5m": the highest 5-min value (an average or a 5-min array sample), not the worst moment; the tooltip says which.
  return <small className="muted stat-max">{kind === "avg5" || kind === "array5" ? "max 5m" : "max"} {fmt(v)}</small>;
}

/** IOPS, read + write: the 15-minute average and its max; the tooltip has the split and what the max is. */
export const StatIOPS = memo(function StatIOPS({ s }: { s: RowStat }) {
  if (s === undefined) return <CellSkel />;
  if (s?.IOPS == null) return <span className="muted">–</span>;
  const title = [splitText(s.ReadIOPS, s.WriteIOPS, iops), s.IOPSMax != null ? `max: ${maxWhat(s.IOPSMaxKind)}, last 15 min${s.ReadIOPSMax != null || s.WriteIOPSMax != null ? ` (${splitText(s.ReadIOPSMax, s.WriteIOPSMax, iops)})` : ""}` : ""].filter(Boolean).join("\n");
  return <span title={title || undefined}>{num(Math.round(s.IOPS))}<MaxPart v={s.IOPSMax} avg={s.IOPS} kind={s.IOPSMaxKind} fmt={kilo} /></span>;
});

/** MB/s (decimal), read + write: the 15-minute average and its max; the tooltip has the split and what the max is. */
export const StatMBps = memo(function StatMBps({ s }: { s: RowStat }) {
  if (s === undefined) return <CellSkel />;
  if (s?.Bps == null) return <span className="muted">–</span>;
  const mb = (n: number | null | undefined) => (n == null ? "–" : `${mbPerSec(n)} MB/s`);
  const title = [splitText(s.ReadBps, s.WriteBps, mb), s.BpsMax != null ? `max: ${maxWhat(s.BpsMaxKind)}, last 15 min${s.ReadBpsMax != null || s.WriteBpsMax != null ? ` (${splitText(s.ReadBpsMax, s.WriteBpsMax, mb)})` : ""}` : ""].filter(Boolean).join("\n");
  return <span title={title || undefined}>{mbPerSec(s.Bps)}<MaxPart v={s.BpsMax} avg={s.Bps} kind={s.BpsMaxKind} fmt={mbPerSec} /></span>;
});

// The latency and sparkline cells of a row ask for the median of the same array: sort it once.
const medians = new WeakMap<number[], number | null>();

export function median(v: number[]): number | null {
  if (!v.length) return null;
  let m = medians.get(v);
  if (m === undefined) {
    const s = [...v].sort((a, b) => a - b);
    m = s[Math.floor(s.length / 2)];
    medians.set(v, m);
  }
  return m;
}

