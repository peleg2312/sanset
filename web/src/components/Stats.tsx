import { useQuery } from "@tanstack/react-query";
import { api, latState, ms, type VMStat } from "../api";

// Row cells ask for one VM's numbers; the batcher collects every name asked
// for within 25 ms and makes one /api/vmstats call, so a page of 100 virtual
// rows costs one request, not 100.
type Waiter = { name: string; resolve: (v: VMStat | null) => void; reject: (e: unknown) => void };
let queue: Waiter[] = [];
let timer: ReturnType<typeof setTimeout> | null = null;

function flush() {
  const batch = queue;
  queue = [];
  timer = null;
  const names = [...new Set(batch.map((w) => w.name))];
  for (let i = 0; i < names.length; i += 150) {
    const part = names.slice(i, i + 150);
    const url = `/api/vmstats?${part.map((n) => `vm=${encodeURIComponent(n)}`).join("&")}`;
    api<Record<string, VMStat>>(url)
      .then((m) => batch.filter((w) => part.includes(w.name)).forEach((w) => w.resolve(m[w.name] ?? null)))
      .catch((e) => batch.filter((w) => part.includes(w.name)).forEach((w) => w.reject(e)));
  }
}

export function loadVMStat(name: string): Promise<VMStat | null> {
  return new Promise((resolve, reject) => {
    queue.push({ name, resolve, reject });
    if (!timer) timer = setTimeout(flush, 25);
  });
}

export function useVMStat(name: string) {
  return useQuery({ queryKey: ["vmstat", name], queryFn: () => loadVMStat(name), staleTime: 60_000, retry: false });
}

export function Spark({ points, state, w = 60, h = 22 }: { points: number[]; state?: string; w?: number; h?: number }) {
  if (points.length < 2) return <span className="muted">–</span>;
  const max = Math.max(...points, 1);
  const min = Math.min(...points, 0);
  const sx = w / (points.length - 1);
  const d = points.map((v, i) => `${i ? "L" : "M"}${(i * sx).toFixed(1)},${(h - 2 - ((v - min) / (max - min || 1)) * (h - 4)).toFixed(1)}`).join(" ");
  const stroke = state === "crit" ? "#cf3f1c" : state === "warn" ? "#8a5a00" : "#463c55";
  return (
    <svg className="spark" width={w} height={h} viewBox={`0 0 ${w} ${h}`} aria-hidden="true">
      <path d={d} fill="none" stroke={stroke} strokeWidth={1.5} strokeLinejoin="round" />
    </svg>
  );
}

/** Write latency now, coloured by how far it is from the VM's last 24 hours. */
export function LatencyCell({ name }: { name: string }) {
  const q = useVMStat(name);
  if (q.isPending) return <span className="muted">…</span>;
  if (q.isError || !q.data || q.data.Write == null) return <span className="muted">–</span>;
  const base = median(q.data.Spark ?? []);
  const st = latState(q.data.Write, base);
  return <b className={st === "crit" ? "crit" : st === "warn" ? "warn" : undefined} style={{ fontWeight: st === "ok" ? 400 : 700 }}>{ms(q.data.Write)}</b>;
}

export function SparkCell({ name }: { name: string }) {
  const q = useVMStat(name);
  const pts = q.data?.Spark ?? [];
  return <Spark points={pts} state={latState(q.data?.Write, median(pts))} />;
}

export function IOPSCell({ name }: { name: string }) {
  const q = useVMStat(name);
  return <>{q.data?.IOPS != null ? Math.round(q.data.IOPS).toLocaleString("en-US") : "–"}</>;
}

export function median(v: number[]): number | null {
  if (!v.length) return null;
  const s = [...v].sort((a, b) => a - b);
  return s[Math.floor(s.length / 2)];
}

