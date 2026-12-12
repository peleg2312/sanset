import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ApiError, api, enc } from "../api";
import { iops, ms } from "../format";
import { Spark } from "./Stats";

// Per-path I/O of one ESXi host (api pathio.go): read and write IOPS and
// latency of each HBA-to-array-port path, from a vcenter source only. The
// stored view (what the 5-minute cycle keeps when vcenter.path_luns is set)
// shows first; "Read now from vCenter" asks the last 5 minutes live (one
// call, through the collector's live-read queue). Paths are checked: no I/O
// while siblings carry it, much slower than siblings, I/O on non-optimized
// paths, dead paths.

type Num = number | null;
type Pt = { T: string; ReadMs: Num; WriteMs: Num; ReadIOPS: Num; WriteIOPS: Num };
export type PathRow = {
  NAA: string; Name: string; HBA: string; HBAWWPN: string; Fabric: string; Switch: string; SwitchPort: string;
  TargetWWPN: string; Target: string; TargetHref: string; TSwitch: string; TSwitchPrt: string; Platform: string;
  /** ESXi's target number of the array port on the HBA (the T of vmhba2:C0:T1:L5), when the vCenter source read it. */
  T?: number; Zone?: string;
  State: string; ALUA: string; Working?: boolean; Policy: string;
  ReadIOPS: Num; WriteIOPS: Num; ReadMs: Num; WriteMs: Num; PeakMs: Num; Share: Num;
  Flag?: string; Tone?: string; Points?: Pt[] | null;
};
export type PathAnswer = {
  VC: string; Host: string; Covered: boolean; Source: string; Live: boolean; At: string; Stored: boolean; Range: string;
  Note?: string; Capped?: boolean; NotFC?: number;
  Problems: { Tone: string; Text: string; NAA: string }[] | null;
  Paths: PathRow[] | null;
};

const portHref = (sw: string, p: string) => `/fabric/${enc(sw)}?port=${encodeURIComponent(p)}`;
const tot = (a: Num, b: Num) => (a == null && b == null ? null : (a ?? 0) + (b ?? 0));
const lat = (p: PathRow) => {
  const r = p.ReadIOPS ?? 0, w = p.WriteIOPS ?? 0;
  if (p.ReadMs == null && p.WriteMs == null) return null;
  return r + w > 0 ? ((p.ReadMs ?? 0) * r + (p.WriteMs ?? 0) * w) / (r + w) : Math.max(p.ReadMs ?? 0, p.WriteMs ?? 0);
};
const latCls = (v: Num) => (v == null ? "n" : v >= 20 ? "n crit" : v >= 5 ? "n warn" : "n");
/** " T1" after the HBA: with it, a log line's vmhbaN:C0:T1 names this exact array port. */
const tNum = (p: PathRow) => (p.T != null ? ` T${p.T}` : "");
const shortNAA = (n: string) => (n.length > 16 ? "…" + n.slice(-8) : n);
const aluaText = (p: PathRow) =>
  p.ALUA === "optimized" ? "Optimized" : p.ALUA === "non-optimized" ? "Non-optimized" : p.ALUA === "active/active" ? "Active/active" : p.Working === false && p.State === "active" ? "Standby for I/O" : "–";

type PathGroup = { key: string; p: PathRow; devs: number; io: number | null; lat: number | null; peak: number | null; flag: string; flagged: number; tone: string };

/** One row per HBA-to-array-port path over all devices: a bad cable or port shows once, not once per device. */
function byPath(paths: PathRow[]): PathGroup[] {
  const m = new Map<string, PathGroup & { lw: number; ls: number }>();
  for (const p of paths) {
    const key = `${p.HBAWWPN}|${p.TargetWWPN}`;
    let g = m.get(key);
    if (!g) { g = { key, p, devs: 0, io: null, lat: null, peak: null, flag: "", flagged: 0, tone: "", lw: 0, ls: 0 }; m.set(key, g); }
    g.devs++;
    const io = tot(p.ReadIOPS, p.WriteIOPS);
    if (io != null) g.io = (g.io ?? 0) + io;
    const l = lat(p);
    if (l != null) { const w = Math.max(io ?? 0, 0.01); g.ls += l * w; g.lw += w; g.lat = g.ls / g.lw; }
    if (p.PeakMs != null) g.peak = Math.max(g.peak ?? 0, p.PeakMs);
    if (p.Flag) {
      g.flagged++;
      if (!g.flag || p.Tone === "crit") g.flag = p.Flag.replace(/ \(.*\)$/, "");
      if (p.Tone === "crit" || !g.tone) g.tone = p.Tone ?? "";
    }
  }
  return [...m.values()].sort((a, b) => (a.tone === "crit" ? 0 : a.tone ? 1 : 2) - (b.tone === "crit" ? 0 : b.tone ? 1 : 2) || a.p.HBA.localeCompare(b.p.HBA) || a.p.Target.localeCompare(b.p.Target));
}

/** The per-path table and checks for one host, or one device on it (naa). */
export function PathIOCard({ vc, host, naa, title }: { vc: string; host: string; naa?: string; title?: string }) {
  const base = `/api/hosts/${enc(vc)}/${enc(host)}/paths`;
  const qs = naa ? `?naa=${encodeURIComponent(naa)}` : "";
  const stored = useQuery({ queryKey: ["pathio", vc, host, naa ?? ""], queryFn: ({ signal }) => api<PathAnswer>(`${base}/io${qs}`, signal), staleTime: 60_000, retry: false });
  const [live, setLive] = useState(false);
  const [all, setAll] = useState(false);
  const [each, setEach] = useState(false);
  const lq = useQuery({
    queryKey: ["pathio-live", vc, host, naa ?? ""],
    queryFn: ({ signal }) => api<PathAnswer>(`${base}/live${qs}`, signal),
    enabled: live,
    retry: false,
    staleTime: 30_000,
  });
  const s = stored.data;
  if (stored.isPending) return null;
  const head = (
    <div className="ph">
      <h2 id="h-pathio">{title ?? "Path I/O"}</h2>
      <span className="note">each path from the HBA to the array port, as ESXi counts it</span>
      {s?.Covered && <button type="button" className="btn xs" style={{ marginLeft: "auto" }} onClick={() => (live ? lq.refetch() : setLive(true))} disabled={lq.isFetching}>{lq.isFetching ? "Asking vCenter…" : live ? "Read again" : "Read now from vCenter"}</button>}
    </div>
  );
  if (stored.isError || !s) {
    return <section className="pn" aria-labelledby="h-pathio">{head}<p className="pb note" style={{ margin: 0 }}>Path I/O is not available: {(stored.error as Error)?.message ?? "no answer"}.</p></section>;
  }
  let d: PathAnswer = s;
  let liveNote: string | null = null;
  if (live && lq.data) d = lq.data;
  else if (live && lq.isError) {
    const busy = lq.error instanceof ApiError && lq.error.status === 429;
    liveNote = busy ? "Many live reads of this vCenter just now, so SANset holds back to keep the load on it low. Try again in a minute." : `vCenter did not answer: ${(lq.error as Error).message}`;
  }
  // Devices with a flagged path first (stable: each device's paths stay together).
  const rank = new Map<string, number>();
  for (const p of d.Paths ?? []) rank.set(p.NAA, Math.min(rank.get(p.NAA) ?? 2, p.Tone === "crit" ? 0 : p.Tone === "warn" ? 1 : 2));
  const paths = [...(d.Paths ?? [])].sort((a, b) => (rank.get(a.NAA) ?? 2) - (rank.get(b.NAA) ?? 2));
  const hasNums = d.Live || d.Stored;
  const devs = new Set(paths.map((p) => p.NAA.toLowerCase()));
  const many = !naa && devs.size > 1;
  const probs = d.Problems ?? [];
  // Without numbers a whole host's path list is long and says little: the
  // table waits for a read (one device's paths always show).
  const showTable = paths.length > 0 && (hasNums || !!naa);
  const cap = 24;
  const sum = many && hasNums && !each ? byPath(paths) : null;
  const shown = all ? paths : paths.slice(0, cap);
  return (
    <section className="pn" aria-labelledby="h-pathio">
      {head}
      <div className="pb" style={{ paddingTop: 0 }}>
        <p className="note" style={{ margin: "0 0 6px" }}>
          {d.Live ? `Read from vCenter (${d.Source}) just now: the last 5 minutes at 20 seconds.` : d.Stored ? `Stored by the 5-minute cycle: average of the last ${d.Range}.` : ""}
          {d.Capped ? " The host has more paths than one read takes: the devices its VMs use most come first." : ""}
          {d.NotFC ? ` ${d.NotFC} path${d.NotFC === 1 ? " is" : "s are"} not Fibre Channel and not shown.` : ""}
        </p>
        {liveNote && <p className="note warn" style={{ margin: "0 0 6px" }}>{liveNote}</p>}
        {d.Note && <p className="note" style={{ margin: "0 0 6px" }}>{d.Note}</p>}
        {probs.length > 0 && (
          <div className={`callout ${probs.some((p) => p.Tone === "crit") ? "crit" : "warn"} slim`} role="status">
            {probs.slice(0, 6).map((p, i) => <p key={i} style={{ margin: "2px 0" }}>{p.Text}</p>)}
            {probs.length > 6 && <p style={{ margin: "2px 0" }}>and {probs.length - 6} more below.</p>}
          </div>
        )}
        {hasNums && paths.length > 0 && probs.length === 0 && <p className="note ok" style={{ margin: "0 0 6px" }}>No path stands out: I/O is spread as the path policy expects and no path is slower than its siblings.</p>}
      </div>
      {sum && (
        <div className="scroll">
          <table style={{ whiteSpace: "nowrap" }}>
            <thead><tr><th>HBA</th><th>Switch port</th><th>Array port</th><th className="n">Devices</th><th className="n" title="Read + write, all devices">IOPS</th><th className="n" title="Weighted by I/O">Latency</th><th className="n">Worst</th><th /></tr></thead>
            <tbody>
              {sum.map((g) => (
                <tr key={g.key} className={g.tone === "crit" ? "hot" : undefined}>
                  <td className="mono" title={g.p.HBAWWPN}>{g.p.HBA || g.p.HBAWWPN}{tNum(g.p)}{g.p.Fabric && <span className={`tag ${g.p.Fabric === "B" ? "lane-b" : "lane-a"}`} style={{ marginLeft: 6 }}>{g.p.Fabric}</span>}</td>
                  <td className="mono">{g.p.Switch && g.p.SwitchPort ? <Link to={portHref(g.p.Switch, g.p.SwitchPort)}>{g.p.Switch} {g.p.SwitchPort}</Link> : <span className="muted">?</span>}</td>
                  <td className="mono" title={g.p.TargetWWPN}>{g.p.TargetHref ? <Link to={g.p.TargetHref}>{g.p.Target}</Link> : g.p.Target || g.p.TargetWWPN}</td>
                  <td className="n">{g.devs}</td>
                  <td className="n">{iops(g.io)}</td>
                  <td className={latCls(g.lat)}>{ms(g.lat)}</td>
                  <td className={latCls(g.peak)}>{ms(g.peak)}</td>
                  <td style={{ whiteSpace: "normal", minWidth: 160 }} className={g.tone === "crit" ? "crit" : g.tone === "warn" ? "warn" : "muted"}>{g.flagged ? `${g.flag}${g.flagged > 1 ? ` (${g.flagged} devices)` : ""}` : ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="st-foot">
            <span>{sum.length} paths (HBA to array port) over {devs.size} devices</span>
            <button type="button" className="more" onClick={() => setEach(true)}>Show each device's paths</button>
          </div>
        </div>
      )}
      {showTable && !sum && (
        <div className="scroll">
          <table style={{ whiteSpace: "nowrap" }}>
            <thead>
              <tr>
                {many && <th>Device</th>}
                <th>HBA</th><th>Switch port</th><th>Array port</th><th>State</th><th title="ALUA: I/O goes to optimized paths; non-optimized ones (another node's LIFs) only when those fail">ALUA</th>
                {hasNums && <><th className="n" title="Read + write">IOPS</th><th className="n" title="This path's part of the device's I/O">Share</th><th className="n">Read</th><th className="n">Write</th><th className="n" title="Worst 20-second sample (live) or worst 5-minute average (stored)">Worst</th>{d.Live && <th>Last 5 min</th>}</>}
                <th />
              </tr>
            </thead>
            <tbody>
              {shown.map((p, i) => {
                const io = tot(p.ReadIOPS, p.WriteIOPS);
                const first = many && (i === 0 || shown[i - 1].NAA !== p.NAA);
                return (
                  <tr key={`${p.NAA}|${p.HBAWWPN}|${p.TargetWWPN}`} className={p.Tone === "crit" ? "hot" : undefined}>
                    {many && <td className="mono">{first ? <Link to={`/luns/${enc(p.NAA)}`} title={p.NAA}>{shortNAA(p.NAA)}</Link> : ""}</td>}
                    <td className="mono" title={p.HBAWWPN}>{p.HBA || p.HBAWWPN}{tNum(p)}{p.Fabric && <span className={`tag ${p.Fabric === "B" ? "lane-b" : "lane-a"}`} style={{ marginLeft: 6 }}>{p.Fabric}</span>}</td>
                    <td className="mono">{p.Switch && p.SwitchPort ? <Link to={portHref(p.Switch, p.SwitchPort)}>{p.Switch} {p.SwitchPort}</Link> : <span className="muted">?</span>}</td>
                    <td className="mono" title={`${p.TargetWWPN}${p.TSwitch ? `, logs in on ${p.TSwitch} ${p.TSwitchPrt}` : ""}${p.Zone ? `, zone ${p.Zone}` : ""}`}>{p.TargetHref ? <Link to={p.TargetHref}>{p.Target}</Link> : p.Target || p.TargetWWPN}</td>
                    <td className={p.State === "dead" || p.State === "off" ? "crit" : p.State === "standby" ? "warn" : undefined}>{p.State || <span className="muted">?</span>}{p.Working ? <span className="muted"> · I/O</span> : null}</td>
                    <td>{aluaText(p)}</td>
                    {hasNums && <>
                      <td className="n" title={`read ${iops(p.ReadIOPS)} / write ${iops(p.WriteIOPS)}`}>{iops(io)}</td>
                      <td className="n">{p.Share == null ? "–" : `${Math.round(p.Share * 100)}%`}</td>
                      <td className={latCls(p.ReadMs)}>{ms(p.ReadMs)}</td>
                      <td className={latCls(p.WriteMs)}>{ms(p.WriteMs)}</td>
                      <td className={latCls(p.PeakMs)}>{ms(p.PeakMs)}</td>
                      {d.Live && <td>{p.Points?.length ? <Spark points={p.Points.map((x) => Math.max(x.ReadMs ?? 0, x.WriteMs ?? 0))} w={100} h={24} /> : null}</td>}
                    </>}
                    <td style={{ whiteSpace: "normal", minWidth: 160 }} className={p.Tone === "crit" ? "crit" : p.Tone === "warn" ? "warn" : "muted"} title={lat(p) != null ? `latency ${ms(lat(p))}` : undefined}>{p.Flag ?? ""}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          {paths.length > cap && (
            <div className="st-foot">
              <span>{shown.length} of {paths.length} paths{many ? `, ${devs.size} devices` : ""}</span>
              <button type="button" className="more" aria-expanded={all} onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${paths.length}`}</button>
            </div>
          )}
        </div>
      )}
    </section>
  );
}

/** A LUN's per-path I/O on one of the hosts that see it (pick the host). */
export function LunPathIO({ naa, hostRefs }: { naa: string; hostRefs: string[] }) {
  const refs = hostRefs.filter((r) => r.includes("/"));
  const [pick, setPick] = useState(refs[0] ?? "");
  if (!refs.length) return null;
  const cur = refs.includes(pick) ? pick : refs[0];
  const i = cur.indexOf("/");
  const vc = cur.slice(0, i), host = cur.slice(i + 1);
  return (
    <div>
      {refs.length > 1 && (
        <div className="pb" style={{ display: "flex", gap: 8, alignItems: "baseline", paddingBottom: 0 }}>
          <small className="muted">Path I/O on host</small>
          <select className="sel sm" aria-label="Host for path I/O" value={cur} onChange={(e) => setPick(e.target.value)}>
            {refs.slice(0, 300).map((r) => <option key={r} value={r}>{r.slice(r.indexOf("/") + 1)}</option>)}
          </select>
          {refs.length > 300 && <small className="muted">first 300 of {refs.length} hosts</small>}
        </div>
      )}
      <PathIOCard key={cur} vc={vc} host={host} naa={naa} title={`Path I/O on ${host}`} />
    </div>
  );
}
