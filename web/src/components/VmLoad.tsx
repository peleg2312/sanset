import type { ReactNode } from "react";
import { bps, iops, latState, ms, offNormal, ratio, type HopHealth, type VMStat } from "../api";
import { useStat } from "./Stats";

/** "1.2k" or "–": a read or write half of the load. Unknown is a dash, never 0. */
const half = (label: string, v: string) => <span className="vml-half"><i>{label}</i> <b>{v}</b></span>;

function Tile({ title, hint, children }: { title: string; hint: string; children: ReactNode }) {
  return (
    <div className="vl-tile" title={hint}>
      <span className="vl-t">{title}</span>
      <span className="vl-v">{children}</span>
    </div>
  );
}

function LatTile({ title, now, normal, hops }: { title: string; now: number | null | undefined; normal: number | null | undefined; hops?: HopHealth }) {
  const st = latState(now, normal, hops?.SlowMs, hops?.SlowRatio);
  const off = now != null && offNormal(now, normal);
  const hint = normal != null && normal > 0 ? `${title} now ${ms(now)}; normal ${ms(normal)}, median of the last 4 weeks` : `${title} now ${ms(now)}; no normal yet`;
  return (
    <Tile title={title} hint={hint}>
      <b className={st === "crit" || st === "warn" ? st : undefined}>{ms(now)}</b>
      <small className="muted"> normal {normal != null && normal > 0 ? ms(normal) : "–"}{off && now != null && normal ? ` · ${ratio(now / normal)}` : ""}</small>
    </Tile>
  );
}

/**
 * The VM's load at a glance (Aria, 15-minute averages): read and write IOPS, read and write MB/s (decimal),
 * and read and write latency now against normal. "–" is not known, never 0.
 */
export function VmLoad({ stat, hops }: { stat: VMStat | null | undefined; hops?: HopHealth }) {
  const mb = (n: number | null | undefined) => bps(n);
  const none = stat === null || (stat !== undefined && stat.IOPS == null && stat.Bps == null);
  return (
    <section className="pn vmp vl" aria-label="Load">
      <Tile title="IOPS" hint="Reads and writes per second, 15-minute average (Aria, all the VM's disks)">
        {stat === undefined ? <span className="skel cell-sk" /> : <>{half("read", iops(stat?.ReadIOPS))} {half("write", iops(stat?.WriteIOPS))}</>}
      </Tile>
      <Tile title="Throughput" hint="Data read and written per second, 15-minute average (Aria, all the VM's disks). Decimal units: 1 MB/s = 1,000,000 bytes per second">
        {stat === undefined ? <span className="skel cell-sk" /> : <>{half("read", mb(stat?.ReadBps))} {half("write", mb(stat?.WriteBps))}</>}
      </Tile>
      <LatTile title="Write latency" now={hops?.Write.Now} normal={hops?.Write.Normal} hops={hops} />
      <LatTile title="Read latency" now={hops?.Read?.Now ?? hops?.ReadNow} normal={hops?.Read?.Normal} hops={hops} />
      {none && <p className="note vl-note">No IOPS or throughput from Aria for this VM yet.</p>}
    </section>
  );
}

/** The VM's load: its stats call (shared with the list) and the hop health the page already has. */
export function VmLoadFor({ vc, name, hops }: { vc: string; name: string; hops?: HopHealth }) {
  const q = useStat(`${vc}/${name}`);
  return <VmLoad stat={q.isPending ? undefined : q.isError ? null : q.data} hops={hops} />;
}
