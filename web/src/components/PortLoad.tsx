// PortLoad: why one MDS port is congested and who drives its load.
// Behind a UCS fabric interconnect many ESXi hosts share each MDS port (the FI's
// uplinks are a port-channel), so the port alone names nobody: the hosts are the
// vHBAs logged in through it, each with its own HBA numbers, and their VMs.
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, enc, num, qs } from "../api";
import { fiLink } from "../data/fabric";
import { blindPractice } from "../practice";
import { ChangeChart, hhmm, type Timeline } from "./ChangeChart";

export type PortLoadResp = {
  Switch: string; Port: string; PortChannel?: string;
  Members?: { Port: string; State: string; Speed: string; Util?: number; TxWait?: number; RxMBps?: number; TxMBps?: number }[];
  FI?: string;
  Hosts: { VC: string; Host: string; WWPN: string; HBA: string; MBps?: number; IOPS?: number; ViaFI?: string }[];
  HostsTotal: number;
  /** Every host's HBA on the link together; PortMBps: the link's own Rx + Tx from the switch. */
  HostsMBps?: number; HostsIOPS?: number; PortMBps?: number;
  /** MBps, IOPS: the VM's total over all its paths; PortMBps, PortIOPS: its share on this link. */
  VMs: { VC: string; VM: string; Host: string; MBps: number; IOPS: number; PortMBps?: number; PortIOPS?: number }[];
  Notes?: string[];
  Changes?: { What: string; Kind: string; VC?: string; VM?: string; Host?: string; Now: number; Normal: number; Since: number; Usual?: number; IsUsual?: boolean }[];
  Timeline?: Timeline;
  /** Behind a UCS FI (NPV): the vHBA SAN Analytics points at as the slow drainer (docs/congestion.md). */
  Drain?: FIDrain;
};

export type DrainRank = { VC: string; Host: string; WWPN: string; HBA: string; FCID: string; MBps?: number; ECTMs?: number; Outstanding?: number; AbortsPerMin?: number; Score: number; Why?: string };
export type FIDrain = { Read: boolean; Note?: string; Likely?: DrainRank; Ranked?: DrainRank[] | null; Text: string; Window: string };

/** Which vHBA behind an FI uplink is the likely slow drainer, ranked by SAN Analytics (not by MB/s). */
export function DrainBlock({ d }: { d: FIDrain }) {
  const n = (v: number | undefined, unit = "") => (v == null ? "–" : `${v >= 100 ? Math.round(v) : v.toFixed(1)}${unit}`);
  return (
    <div className="pl-chg" aria-label="Likely slow drainer">
      <small>Slow drainer behind this FI link (SAN Analytics, last {d.Window})</small>
      <p className={d.Likely ? "pl-lead" : "note"}>{d.Likely ? <><b>{d.Likely.Host ? <Link to={`/hosts/${enc(d.Likely.VC)}/${enc(d.Likely.Host)}`}>{d.Likely.Host}</Link> : d.Likely.WWPN}</b> {d.Text.replace(/^likely slow drainer: \S+ /, "")}</> : d.Text}</p>
      {d.Ranked && d.Ranked.length > 1 && (
        <table className="pl-t"><thead><tr><th>Host</th><th>vHBA</th><th className="n" title="Exchange completion time: command to status, as the switch sees it">ECT ms</th><th className="n" title="I/Os in flight, average">Outstanding</th><th className="n">MB/s</th><th className="n">Aborts/min</th></tr></thead>
          <tbody>{d.Ranked.map((r) => <tr key={r.WWPN} className={d.Likely?.WWPN === r.WWPN ? "hot" : undefined} title={r.Why}><td>{r.Host || "–"}</td><td className="mono muted" title={r.WWPN}>{r.HBA || r.WWPN}</td><td className="n">{n(r.ECTMs)}</td><td className="n">{n(r.Outstanding)}</td><td className="n">{n(r.MBps)}</td><td className="n">{n(r.AbortsPerMin)}</td></tr>)}</tbody>
        </table>
      )}
      <span className="note">Ranked by how long each vHBA keeps I/Os open for the data it moves, not by who moves the most.</span>
    </div>
  );
}

/** One "What changed" line: "app-1373: 3,237 MB/s since 10:05, normal 24 MB/s (+3,213)". */
function ChangeLine({ c }: { c: NonNullable<PortLoadResp["Changes"]>[number] }) {
  const unit = c.Kind === "vm" ? " MB/s" : "%";
  const f = (v: number) => (c.Kind === "vm" ? mb(v) : pct(v).replace("%", ""));
  const name = c.Kind === "vm" ? <><Link to={`/vms/${enc(c.VC!)}/${enc(c.VM!)}`}>{c.VM}</Link> <span className="muted">({c.Host})</span></> : c.Kind === "busy" ? "Port busy" : "Port TxWait";
  const x = c.Normal > 0 ? c.Now / c.Normal : 0;
  if (c.IsUsual) return <li className="muted"><b>{name}</b>: {f(c.Now)}{unit} since {hhmm(c.Since)}: <b>usual at this hour</b> (earlier days up to {f(c.Usual ?? 0)}{unit})</li>;
  return <li><b>{name}</b>: {f(c.Now)}{unit} since <b>{hhmm(c.Since)}</b>, normal {f(c.Normal)}{unit} <span className="crit">(+{f(c.Now - c.Normal)}{unit}{x >= 2 ? `, ${x >= 10 ? Math.round(x) : x.toFixed(1)}×` : ""})</span>{c.Usual != null ? <span className="muted"> · not usual: earlier days at this hour up to {f(c.Usual)}{unit}</span> : null}</li>;
}

/** What a congestion cause means, what usually causes it, and the fix, in plain words. */
export const causeHelp: Record<string, { means: string; causes: string; fix: string }> = {
  "over-utilization": {
    means: "The link is nearly full. Frames wait for room, so every host sharing it gets slower.",
    causes: "One workload moves much more data than usual (backup, copy, restore, storage vMotion), or the link runs below its full speed.",
    fix: "Find the busiest VM below and move its job to a quiet time or limit it. Check every link of the port-channel runs at full speed and carries a fair share. Add a link to the port-channel if it is full every day.",
  },
  "slow-drain": {
    means: "The device on this port takes its frames too slowly. Frames queue in the switch and delay everyone who shares those buffers.",
    causes: "A host HBA or FI that cannot keep up (old driver or firmware, CPU starved, queue too deep), or a link that lost credits.",
    fix: "Look at the hosts below with the most I/O. Check HBA driver and firmware on that host, its queue depth, and the link for credit loss or errors. Do not just add bandwidth: it does not help a slow receiver.",
  },
  victim: {
    means: "This port is fine. Congestion on another port filled the switch buffers and holds it back.",
    causes: "A slow-drain or busy port on the same switch.",
    fix: "Fix the culprit port on the Congestion page; this one recovers by itself.",
  },
  "isl-tx": {
    means: "The switch at the far end of this link is not taking frames.",
    causes: "A slow or busy device on the far switch.",
    fix: "Open the far switch and look for its culprit port.",
  },
  "credit-loss": {
    means: "The link lost buffer credits and the switch had to reset them (credit loss recovery). Every recovery stalls the link for about a second.",
    causes: "A weak optic or dirty fibre corrupts the small credit-return messages, or the device on the port stopped returning credits.",
    fix: "Replace the SFP and cable on this link (both ends, one at a time). If it keeps happening, check the HBA or FI port firmware.",
  },
  errors: {
    means: "Frames arrive damaged (CRC errors). Each bad frame is thrown away and the host has to send it again, so I/O on this link stalls now and then.",
    causes: "A dirty or bent fibre, a failing optic (look at Optic Rx: low or dropping), or a loose patch.",
    fix: "Clean or replace the cable and the optics on both ends, one end at a time. Watch the errors stop on the Traffic chart.",
  },
  flap: {
    means: "The link goes down and comes back again and again. Each time, the host loses this path and has to fail over.",
    causes: "A bad cable or optic, an unstable HBA or FI port, or speed negotiation that fails.",
    fix: "Look at the Log tab for the up/down times, then replace the cable or optic. Pin the speed if negotiation keeps failing.",
  },
  down: {
    means: "The link is down. Hosts on it run on their other fabric only, with no spare path.",
    causes: "A pulled or broken cable, a shut port, or a failed optic, HBA or FI port.",
    fix: "Bring the link back (no shutdown, reseat or replace the cable or optic), then check the hosts show all their paths again.",
  },
  "timeout-drops": {
    means: "The switch threw frames away after they waited past the drop timeout (500 ms by default). Each one is an I/O the host waits out and retries, so VMs freeze for seconds while averages look almost normal.",
    causes: "A device behind the port that takes its frames too slowly (a slow-drain host or vHBA behind the FI), or a link that resets.",
    fix: "Find the slow drainer below (Who drives the load, SAN Analytics per vHBA) and fix it; then consider a lower edge congestion-drop timeout, no-credit-drop or DIRL on the switch.",
  },
  "isl-rx": {
    means: "This switch holds credits back on the link because its own buffers are full.",
    causes: "A slow device on this switch.",
    fix: "Look for a slow-drain port on this switch.",
  },
};

const mb = (v?: number) => (v == null ? "–" : v >= 100 ? num(Math.round(v)) : v.toFixed(1));
const pct = (v?: number) => (v == null ? "–" : `${v >= 10 ? v.toFixed(0) : v.toFixed(1)}%`);

export function CauseHelp({ cause }: { cause: string }) {
  const h = causeHelp[cause];
  if (!h || blindPractice()) return null; // a detective game: what it means and how to fix it is the answer
  return (
    <div className="pl-help" aria-label="What it means">
      <div><small>What it means</small><p>{h.means}</p></div>
      <div><small>What usually causes it</small><p>{h.causes}</p></div>
      <div><small>How to fix</small><p>{h.fix}</p></div>
    </div>
  );
}

/** A line rate in MB/s from a speed ("32G": 3,200 MB/s), 0 when not known. */
export function speedMBps(sp: string): number {
  const m = /(\d+(?:\.\d+)?)/.exec(sp || "");
  if (!m) return 0;
  const g = Number(m[1]);
  return (g >= 1000 ? g / 1000 : g) * 100;
}

/** The port-channel's own row (audit F128): Rx and Tx the sum of its members, its speed the members that are up
 *  times their speed, busy the busier direction against that. */
export function pcTotals(mem: { State: string; Speed: string; RxMBps?: number; TxMBps?: number }[]) {
  const up = mem.filter((m) => !m.State || /up|trunk/i.test(m.State));
  const rx = mem.reduce((t, m) => t + (m.RxMBps ?? 0), 0), tx = mem.reduce((t, m) => t + (m.TxMBps ?? 0), 0);
  const cap = up.reduce((t, m) => t + speedMBps(m.Speed), 0);
  const per = up.length ? speedMBps(up[0].Speed) : 0;
  const same = up.every((m) => speedMBps(m.Speed) === per);
  return { rx, tx, cap, up: up.length, speed: cap ? (same && per ? `${up.length} × ${per / 100}G = ${cap / 100}G` : `${cap / 100}G`) : "–", busy: cap ? (Math.max(rx, tx) / cap) * 100 : undefined };
}

function PCTotal({ pc, mem }: { pc: string; mem: { State: string; Speed: string; RxMBps?: number; TxMBps?: number }[] }) {
  if (!mem.some((m) => m.RxMBps != null || m.TxMBps != null)) return null;
  const t = pcTotals(mem);
  return <tfoot><tr className="pl-tot"><td className="mono" title="The port-channel: its members together">{pc}</td><td title={`${t.up} of ${mem.length} links up`}>{t.speed}</td><td className="n">{mb(t.rx)}</td><td className="n">{mb(t.tx)}</td><td className="n" title="The busier direction against the speed of the links that are up">{pct(t.busy)}</td><td /></tr></tfoot>;
}

export function PortLoad({ sw, port }: { sw: string; port: string }) {
  const q = useQuery({
    queryKey: ["port-load", sw, port],
    queryFn: ({ signal }) => api<PortLoadResp>(`/api/fabric/port-load${qs({ switch: sw, port })}`, signal),
    staleTime: 60_000,
  });
  if (q.isPending) return <p className="note">Finding who drives the load…</p>;
  if (q.isError || !q.data) return null;
  const d = q.data;
  if (d.Hosts.length === 0 && (d.Members ?? []).length === 0) return null;
  // A VM's share on this link (audit F130), its total over all paths when its host's HBAs are not read.
  const share = d.VMs.some((v) => v.PortMBps != null);
  const onLink = (v: PortLoadResp["VMs"][number]) => (share ? v.PortMBps ?? 0 : v.MBps);
  const top = d.VMs[0], second = d.VMs[1];
  const stands = top && onLink(top) > 0 && (!second || onLink(top) >= 2 * onLink(second));
  const vmSum = d.VMs.reduce((t, v) => t + onLink(v), 0);
  const vmIOSum = d.VMs.reduce((t, v) => t + (share ? v.PortIOPS ?? 0 : v.IOPS), 0);
  const mem = d.Members ?? [];
  const busiest = mem.reduce((b, m, i) => ((m.Util ?? -1) > (mem[b]?.Util ?? -1) ? i : b), 0);
  const [dom, side] = (d.FI ?? "").split("/");
  return (
    <div className="pl" aria-label="Who drives the load">
      <h3>Who drives the load</h3>
      {d.FI && <p className="note">Behind UCS fabric interconnect <Link to={fiLink(dom, side)}>{dom} FI-{side}</Link>{d.PortChannel ? <> over {d.PortChannel}</> : null}: {num(d.HostsTotal)} ESXi host{d.HostsTotal === 1 ? " uses" : "s share"} this link, so each host's own HBA numbers show who uses it.</p>}
      {d.Drain && <DrainBlock d={d.Drain} />}
      {stands && <p className="pl-lead"><b>{top.VM}</b> on {top.Host} moves {mb(onLink(top))} MB/s {share ? "over this link" : "(all its paths)"}, more than twice any other VM here.</p>}
      {(d.Changes?.length || d.Timeline) ? (
        <div className="pl-chg" aria-label="What changed">
          <small>What changed, last 6 hours</small>
          {d.Changes?.length ? <ul>{d.Changes.map((c) => <ChangeLine key={c.Kind + (c.VM ?? "")} c={c} />)}</ul> : <p className="note">Nothing rose in the last 6 hours: the port and its busiest VMs run at their normal.</p>}
          {d.Timeline && <ChangeChart t={d.Timeline} />}
        </div>
      ) : null}
      <div className="pl-grid">
        {d.VMs.length > 0 && (
          <div>
            <small>{share ? "Busiest VMs on this link" : "Busiest VMs (their totals, all paths)"}</small>
            <table className="pl-t"><thead><tr><th>VM</th><th>Host</th>
              {share ? <><th className="n" title="Its share on this link: the VM's I/O times its host's HBA on this link over all the host's HBAs">MB/s here</th><th className="n" title="Its share on this link">IOPS here</th><th className="n" title="The VM's total over every path of both fabrics">VM total MB/s</th></>
                : <><th className="n" title="The VM's total over every path of both fabrics">MB/s, all paths</th><th className="n">IOPS, all paths</th></>}</tr></thead>
              <tbody>{d.VMs.map((v, i) => <tr key={`${v.VC}/${v.VM}`} className={i === 0 && stands ? "hot" : undefined}><td><Link to={`/vms/${enc(v.VC)}/${enc(v.VM)}`}>{v.VM}</Link></td><td className="muted">{v.Host}</td>
                {share ? <><td className="n">{mb(v.PortMBps)}</td><td className="n">{v.PortIOPS == null ? "–" : num(Math.round(v.PortIOPS))}</td><td className="n muted">{mb(v.MBps)}</td></>
                  : <><td className="n">{mb(v.MBps)}</td><td className="n">{num(Math.round(v.IOPS))}</td></>}</tr>)}</tbody>
              <tfoot><tr className="pl-tot"><td colSpan={2}>These {num(d.VMs.length)} VMs{share ? " on this link" : ""}</td><td className="n">{mb(vmSum)}</td><td className="n">{num(Math.round(vmIOSum))}</td>{share && <td />}</tr></tfoot>
            </table>
          </div>
        )}
        {d.Hosts.length > 0 && (
          <div>
            <small>Hosts on this link, their HBA</small>
            <table className="pl-t"><thead><tr><th>Host</th><th>HBA</th><th className="n">MB/s</th><th className="n">IOPS</th></tr></thead>
              <tbody>{d.Hosts.slice(0, 10).map((h) => <tr key={h.WWPN}><td><Link to={`/hosts/${enc(h.VC)}/${enc(h.Host)}`}>{h.Host}</Link></td><td className="mono muted" title={h.WWPN}>{h.HBA || h.WWPN}</td><td className="n">{mb(h.MBps)}</td><td className="n">{h.IOPS == null ? "–" : num(Math.round(h.IOPS))}</td></tr>)}</tbody>
              <tfoot>
                {d.HostsMBps != null && <tr className="pl-tot"><td colSpan={2}>All {num(d.HostsTotal)} host{d.HostsTotal === 1 ? "" : "s"}, their HBAs</td><td className="n">{mb(d.HostsMBps)}</td><td className="n">{d.HostsIOPS == null ? "–" : num(Math.round(d.HostsIOPS))}</td></tr>}
                {d.PortMBps != null && <tr className="pl-tot muted"><td colSpan={2} title="Rx + Tx of the link, from the switch, last 15 minutes">The link itself (switch, Rx + Tx)</td><td className="n">{mb(d.PortMBps)}</td><td /></tr>}
              </tfoot>
            </table>
            {d.HostsTotal > 10 && <span className="note">and {num(d.HostsTotal - 10)} more hosts</span>}
          </div>
        )}
        {mem.length > 0 && (
          <div>
            <small>{d.PortChannel} links, side by side</small>
            <table className="pl-t"><thead><tr><th>Link</th><th>Speed</th><th className="n">Rx MB/s</th><th className="n">Tx MB/s</th><th className="n">Busy</th><th className="n">TxWait</th></tr></thead>
              <tbody>{mem.map((m, i) => <tr key={m.Port} className={m.Port === port ? "me" : undefined}><td className="mono">{m.Port}{m.Port === port ? " (this)" : ""}</td><td>{m.Speed || "–"}{m.State && !/up|trunk/i.test(m.State) ? <span className="crit"> {m.State}</span> : null}</td><td className="n">{mb(m.RxMBps)}</td><td className="n">{mb(m.TxMBps)}</td><td className={`n${i === busiest && mem.length > 1 && (m.Util ?? 0) >= 80 ? " crit" : ""}`}>{pct(m.Util)}</td><td className="n">{pct(m.TxWait)}</td></tr>)}</tbody>
              <PCTotal pc={d.PortChannel ?? "port-channel"} mem={mem} />
            </table>
            <span className="note">The links should share the load evenly and run at the same speed.</span>
          </div>
        )}
      </div>
    </div>
  );
}
