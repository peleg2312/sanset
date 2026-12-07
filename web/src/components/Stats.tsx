import { useQuery } from "@tanstack/react-query";
import { api, latState, ms, ratio, type VMStat } from "../api";

// Row cells ask for one VM's (or storage group's, or PowerFlex volume's) numbers; the batcher collects every key asked
// for within 25 ms and makes one call, so a page of 100 virtual rows costs one request, not 100.
export type StatKind = "vm" | "group" | "pflex" | "ontap";
const endpoint: Record<StatKind, [string, string]> = { vm: ["/api/vmstats", "vm"], group: ["/api/groupstats", "g"], pflex: ["/api/pflexstats", "v"], ontap: ["/api/ontapstats", "v"] };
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

/** Never green-lit past this, whatever its normal: a chronically slow LUN or VM is still worth an eye. */
export const SLOW_FLOOR_MS = 20;

/**
 * One colour rule for every latency cell (write and read): red = slow by the API's rule (>= 5 ms and >= 2x normal),
 * amber = drifting from normal, or at/over SLOW_FLOOR_MS even when that is normal for it. Without a normal
 * (read in lists, until the API sends ReadNormal) only the floor applies: no fixed 5 ms red that write would not get.
 */
export function cellState(now: number | null | undefined, normal: number | null | undefined): "crit" | "warn" | "ok" | "none" {
  if (now == null) return "none";
  const st = normal != null && normal > 0 ? latState(now, normal) : "ok";
  return st === "ok" && now >= SLOW_FLOOR_MS ? "warn" : st;
}

/**
 * The write normal for "×normal": the API's 4-week median once the stats carry WriteNormal (the slow list, causes
 * and VM page use that one), else the median of the 24 h line. `week` says which, for the tooltip.
 */
// The 4-week normals the API adds to the stats (WriteNormal now, ReadNormal later); absent on older APIs.
type Normals = VMStat & { WriteNormal?: number | null; ReadNormal?: number | null };

function writeNormal(d: VMStat): { normal: number | null; week: boolean } {
  const w = (d as Normals).WriteNormal;
  return w != null && w > 0 ? { normal: w, week: true } : { normal: median(d.Spark ?? []), week: false };
}

/** A latency, coloured by cellState, with "×normal" when it is off (or when it is past the floor). */
function LatValue({ v, normal, what, week = false }: { v: number; normal: number | null | undefined; what: string; week?: boolean }) {
  const st = cellState(v, normal);
  const hot = st === "crit" || st === "warn";
  return (
    <>
      <b className={hot ? st : undefined} style={{ fontWeight: hot ? 700 : 400 }}>{ms(v)}</b>
      {hot && normal != null && normal > 0 && <small className="lat-x" title={`Normal ${what}: ${ms(normal)}, median of the last ${week ? "4 weeks" : "24 hours"}`}>{ratio(v / normal)}</small>}
    </>
  );
}

/** Write latency now against its normal: the 4-week WriteNormal when the API sends it, else the 24 h median. */
export function LatencyCell({ name, kind = "vm" }: { name: string; kind?: StatKind }) {
  const q = useStat(name, kind);
  if (q.isPending) return <CellSkel />;
  if (q.isError || !q.data || q.data.Write == null) return <span className="muted">–</span>;
  const n = writeNormal(q.data);
  return <LatValue v={q.data.Write} normal={n.normal} week={n.week} what="write" />;
}

/** Read latency now, by the same rule as write; "×normal" once the stats carry ReadNormal. */
export function ReadCell({ name, kind = "vm" }: { name: string; kind?: StatKind }) {
  const q = useStat(name, kind);
  if (q.isPending) return <CellSkel />;
  const v = q.data?.Read;
  if (q.isError || v == null) return <span className="muted">–</span>;
  return <LatValue v={v} normal={(q.data as Normals).ReadNormal} what="read" week />;
}

export function SparkCell({ name, kind = "vm" }: { name: string; kind?: StatKind }) {
  const q = useStat(name, kind);
  if (q.isPending) return <CellSkel />;
  const pts = q.data?.Spark ?? [];
  return <Spark points={pts} state={cellState(q.data?.Write, q.data ? writeNormal(q.data).normal : null)} w={96} fluid />;
}

export function IOPSCell({ name, kind = "vm" }: { name: string; kind?: StatKind }) {
  const q = useStat(name, kind);
  if (q.isPending) return <CellSkel />;
  return <>{q.data?.IOPS != null ? Math.round(q.data.IOPS).toLocaleString("en-US") : <span className="muted">–</span>}</>;
}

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

