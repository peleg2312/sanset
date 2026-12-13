// The switch page's Connected tab: everything attached to one MDS switch, grouped (ESXi hosts, UCS
// fabric interconnects, arrays, ISLs, other devices), with a small diagram on top whose boxes filter
// the list. Built only from what the switch page already loads (its port list with logins, the fabric
// port states and the switch's syslog ports): no extra request, except the FI uplink
// load ("one down", /api/fabric/fi-load) read when the switch has FIs behind it.
import { Fragment, type KeyboardEvent, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { isISL, pcIsISL } from "../islkind";
import { arrayLabel, enc, num, type PortChannel, type SwitchPort } from "../api";
import { ArrayLink } from "../components/ArrayLink";
import { FilterInput } from "../components/FilterInput";
import { matchText } from "../components/listFilter";
import { fiHrefIn } from "../links";
import { useQuery } from "@tanstack/react-query";
import { switchFILoadQ } from "../queries";
import { laneDown } from "../components/FILoad";

export type Group = "host" | "fi" | "array" | "isl" | "other";
type Tone = "" | "warn" | "crit";
type Link1 = { port: string; wwpn: string; extra?: string };
type HostRow = { key: string; vc: string; host: string; links: Link1[]; via: string };
type ArrayRow = { array: string; links: Link1[] };
type FIRow = { fi: string; ports: string[]; vhbas: number };
type OtherRow = { port: string; wwpn: string; what: string; zones: number };

const crit = new Set(["errors", "down", "flap", "log"]);
const toneOf = (st?: string): Tone => (!st || st === "ok" || st === "unused" ? "" : crit.has(st) ? "crit" : "warn");
const worst = (ts: Tone[]): Tone => (ts.includes("crit") ? "crit" : ts.includes("warn") ? "warn" : "");
const isUp = (st: string) => ["up", "trunking"].includes(st.toLowerCase());

/** What an unknown WWPN probably is, by its vendor prefix. */
function guess(w: string): string {
  if (w.startsWith("50:00:09:7")) return "PowerMax port (array not read)";
  if (w.toLowerCase().includes(":00:a0:98:")) return "NetApp port (cluster not read)";
  return "Not an ESXi HBA or array port SANset knows";
}


/** Groups one switch's logins. ISL ports (E/TE, port-channels) are passed in by the page. */
export function connectedOf(ports: SwitchPort[], isISL: (p: SwitchPort) => boolean) {
  const hosts = new Map<string, HostRow>();
  const arrays = new Map<string, ArrayRow>();
  const fis = new Map<string, FIRow>();
  const other: OtherRow[] = [];
  const vh = new Map<string, number>();
  for (const p of ports) {
    if (isISL(p)) continue;
    const ls = p.Logins ?? [];
    // An NPV uplink: the FI's own login, or several vHBAs of one FI on one port.
    const fiHere = ls.find((l) => l.FI)?.FI || (ls.length > 1 && ls.every((l) => l.ViaFI && l.ViaFI === ls[0].ViaFI) ? ls[0].ViaFI! : "");
    if (fiHere) {
      const f = fis.get(fiHere) ?? { fi: fiHere, ports: [], vhbas: 0 };
      if (!f.ports.includes(p.Port)) f.ports.push(p.Port);
      fis.set(fiHere, f);
    }
    for (const l of ls) {
      if (l.ViaFI) vh.set(l.ViaFI, (vh.get(l.ViaFI) ?? 0) + 1);
      if (l.Host) {
        const key = `${l.VC}/${l.Host}`;
        const h = hosts.get(key) ?? { key, vc: l.VC, host: l.Host, links: [], via: "" };
        h.links.push({ port: p.Port, wwpn: l.WWPN });
        if (l.ViaFI) h.via = l.ViaFI;
        hosts.set(key, h);
      } else if (l.Array) {
        const a = arrays.get(l.Array) ?? { array: l.Array, links: [] };
        a.links.push({ port: p.Port, wwpn: l.WWPN, extra: l.ArrayPort });
        arrays.set(l.Array, a);
      } else if (!l.FI && !fiHere) {
        other.push({ port: p.Port, wwpn: l.WWPN, what: l.ViaFI ? `UCS vHBA via ${l.ViaFI}` : guess(l.WWPN), zones: l.Zones });
      }
    }
  }
  // Every FI a host row says it comes through (its "Via"), also one whose uplinks are not on this switch (audit F127):
  // the FI list and the Via column agree.
  for (const [fi, n] of vh) { const f = fis.get(fi) ?? { fi, ports: [], vhbas: 0 }; f.vhbas = n; fis.set(fi, f); }
  const byName = <T,>(m: Map<string, T>, k: (x: T) => string) => [...m.values()].sort((a, b) => k(a).localeCompare(k(b), undefined, { numeric: true }));
  return { hosts: byName(hosts, (h) => h.host), arrays: byName(arrays, (a) => arrayLabel(a.array)), fis: byName(fis, (f) => f.fi), other };
}

export { isISL };

export function SwitchConnected({ sw, fabric, ports, pcs, isISL, state, label, logPorts, far, farOf, peers, q, grp, set, portHref }: {
  sw: string; fabric: string; ports: SwitchPort[]; pcs: PortChannel[]; isISL: (p: SwitchPort) => boolean;
  /** Port state from the fabric page ("errors", "drain", ...), or "log" for a port only syslog flags. */
  state: (port: string) => string | undefined; label: Record<string, string>;
  logPorts: Map<string, string>; far: string; peers: number;
  /** Far switch and port of an ISL (show topology), when SANset read the peers. */
  farOf?: (port: string) => { sw: string; port: string } | undefined;
  q: string; grp: string; set: (kv: { cq?: string; grp?: string }) => void; portHref: (port: string) => string;
}) {
  const c = connectedOf(ports, isISL);
  const fiLoad = useQuery({ ...switchFILoadQ(sw), enabled: c.fis.length > 0 }).data ?? [];
  const isls = ports.filter(isISL);
  const members = new Set(pcs.flatMap((pc) => (pc.Members ?? []).map((m) => m.Port)));
  // Only port-channels that are ISLs: one to a UCS FI (F/TF, logins behind it) is listed under FIs.
  const islPCs = pcs.filter((pc) => pcIsISL(pc, ports, isISL));
  const islRows = [...islPCs.map((pc) => ({ port: pc.Name, members: pc.Members ?? [], speed: pc.Speed, up: isUp(pc.State) })),
    ...isls.filter((p) => !members.has(p.Port) && !pcs.some((pc) => pc.Name === p.Port)).map((p) => ({ port: p.Port, members: [], speed: p.Speed, up: isUp(p.State) }))];
  const tone = (port: string) => toneOf(state(port));
  const linksTone = (ls: Link1[]) => worst(ls.map((l) => tone(l.port)));
  const islTone = (r: (typeof islRows)[number]): Tone => worst([r.up ? "" : "crit", tone(r.port), ...r.members.map((m) => (isUp(m.State) ? tone(m.Port) : "crit"))]);

  const m = (...xs: (string | undefined)[]) => matchText(q, ...xs);
  const hosts = c.hosts.filter((h) => m(h.host, h.vc, h.via, ...h.links.flatMap((l) => [l.port, l.wwpn])));
  const arrays = c.arrays.filter((a) => m(a.array, arrayLabel(a.array), ...a.links.flatMap((l) => [l.port, l.wwpn, l.extra])));
  const fis = c.fis.filter((f) => m(f.fi, ...f.ports));
  const isl = islRows.filter((r) => m(r.port, far, ...r.members.map((x) => x.Port)));
  const other = c.other.filter((o) => m(o.port, o.wwpn, o.what));
  const rank = (t: Tone) => (t === "crit" ? 0 : t === "warn" ? 1 : 2);
  hosts.sort((a, b) => rank(linksTone(a.links)) - rank(linksTone(b.links)));
  arrays.sort((a, b) => rank(linksTone(a.links)) - rank(linksTone(b.links)));
  other.sort((a, b) => rank(tone(a.port)) - rank(tone(b.port)));

  const groups: { id: Group; title: string; n: number; links: number; tone: Tone; sub: string }[] = [
    { id: "host", title: "ESXi hosts", n: c.hosts.length, links: c.hosts.reduce((s, h) => s + h.links.length, 0), tone: worst(c.hosts.map((h) => linksTone(h.links))), sub: "" },
    { id: "fi", title: "UCS fabric interconnects", n: c.fis.length, links: c.fis.reduce((s, f) => s + f.ports.length, 0), tone: worst(c.fis.flatMap((f) => f.ports.map(tone))), sub: c.fis.map((f) => f.fi).join(", ") },
    { id: "array", title: "Arrays", n: c.arrays.length, links: c.arrays.reduce((s, a) => s + a.links.length, 0), tone: worst(c.arrays.map((a) => linksTone(a.links))), sub: c.arrays.map((a) => arrayLabel(a.array)).join(", ") },
    { id: "other", title: "Other devices", n: c.other.length, links: c.other.length, tone: worst(c.other.map((o) => tone(o.port))), sub: "" },
  ];
  const islG = { id: "isl" as Group, title: far || (peers ? `${num(peers)} other fabric ${fabric} switch${peers === 1 ? "" : "es"}` : "Other switches"), n: islRows.length, links: isls.length, tone: worst(islRows.map(islTone)) };
  const show = (g: Group) => !grp || grp === g;
  const pick = (g: Group) => set({ grp: grp === g ? "" : g });
  const shownN = (show("host") ? hosts.length : 0) + (show("array") ? arrays.length : 0) + (show("fi") ? fis.length : 0) + (show("isl") ? isl.length : 0) + (show("other") ? other.length : 0);

  const pill = (port: string, title?: string) => {
    const st = state(port);
    const t = toneOf(st);
    return (
      <Link key={port + (title ?? "")} to={portHref(port)} className={`fz-cport${t ? ` ${t}` : ""}`} title={[title, st && st !== "ok" && st !== "unused" ? (st === "log" ? logPorts.get(port) : label[st] ?? st) : ""].filter(Boolean).join(" · ") || undefined}>
        <span className="mono">{port}</span>{t && <span className={`tag ${t}`}>{st === "log" ? "in log" : label[st!] ?? st}</span>}
      </Link>
    );
  };
  const head = (_g: Group, title: string, n: number, all: number, extra?: ReactNode) => (
    <div className="fz-sub pad"><h3>{title}<span className="count">{n === all ? num(all) : `${num(n)} of ${num(all)}`}</span></h3>{extra}</div>
  );

  return (
    <div className="fz-conn">
      <ConnDiagram sw={sw} fabric={fabric} groups={groups.filter((g) => g.n > 0 || g.id === "host" || g.id === "array")} isl={islG} grp={grp} pick={pick} />
      <div className="fz-bar">
        <FilterInput className="inp search" value={q} onCommit={(v) => set({ cq: v })} placeholder="Host, array, port or WWPN" aria-label="Search what is connected" style={{ flex: "0 1 260px" }} />
        <span className="ss-chips" role="group" aria-label="Show">
          <button type="button" className="ss-chip" aria-pressed={!grp} onClick={() => set({ grp: "" })}>All</button>
          {[...groups, islG].filter((g) => g.n > 0).map((g) => (
            <button key={g.id} type="button" className="ss-chip" aria-pressed={grp === g.id} onClick={() => pick(g.id)}>
              {g.id === "isl" ? "ISLs" : g.title.replace("UCS fabric interconnects", "FIs")} {num(g.n)}{g.tone && <span className={`fz-dot ${g.tone}`} aria-label="has problem ports" />}
            </button>
          ))}
        </span>
        {(q || grp) && <span className="note">{num(shownN)} shown</span>}
      </div>

      {show("host") && c.hosts.length > 0 && <>
        {head("host", "ESXi hosts", hosts.length, c.hosts.length, <span className="note">each host's HBAs on this switch, problems first</span>)}
        <div className="scroll fz-conn-list">
          <table className="fz-ctbl">
            <thead><tr><th>Host</th><th>vCenter</th><th>Ports (HBA WWPN on hover)</th><th>Via</th></tr></thead>
            <tbody>
              {hosts.map((h) => (
                <tr key={h.key} className={linksTone(h.links) === "crit" ? "hot" : undefined}>
                  <td><Link to={`/hosts/${enc(h.vc)}/${enc(h.host)}`}>{h.host}</Link></td>
                  <td className="note">{h.vc}</td>
                  <td><span className="fz-cports">{h.links.map((l) => pill(l.port, l.wwpn))}</span></td>
                  <td className="note">{h.via ? <>UCS {fiHrefIn(h.via) ? <Link to={fiHrefIn(h.via)}>{h.via}</Link> : h.via}</> : "direct"}</td>
                </tr>
              ))}
              {!hosts.length && <tr><td colSpan={4} className="note">No host matches.</td></tr>}
            </tbody>
          </table>
        </div>
      </>}

      {show("fi") && c.fis.length > 0 && <>
        {head("fi", "UCS fabric interconnects (NPV uplinks)", fis.length, c.fis.length)}
        <table className="fz-ctbl">
          <thead><tr><th>Fabric interconnect</th><th>Uplink ports</th><th className="n">vHBAs behind it</th><th title="vHBAs : uplink speed, last week's peak, and with one uplink or member down">Load, one down</th><th /></tr></thead>
          <tbody>
            {fis.map((f) => (
              <tr key={f.fi} className={worst(f.ports.map(tone)) === "crit" ? "hot" : undefined}>
                <td>{fiHrefIn(f.fi) ? <Link to={fiHrefIn(f.fi)} title="Open this fabric interconnect: uplinks, port-channels, faults">{f.fi}</Link> : f.fi}</td>
                <td>{f.ports.length ? <span className="fz-cports">{f.ports.map((p) => pill(p))}</span> : <span className="note" title="Its vHBAs log in on this switch, but no uplink of the FI is seen logged in here">no uplink on this switch</span>}</td>
                <td className="n">{num(f.vhbas)}</td>
                <td>{(fiLoad.find((x) => x.FI === f.fi)?.Lanes ?? []).map((l) => (
                  <span key={l.Lane} className={`sub${l.Over ? " crit" : ""}`} title={`${num(l.VHBAs)} vHBAs, ${num(l.Hosts)} hosts (${l.CountedBy === "logins" ? "by MDS logins" : l.CountedBy})`}>
                    {l.Lane} {l.Ratio ? `${l.Ratio.toFixed(1)}:1` : ""}{l.PeakUtil != null ? `, peak ${Math.round(l.PeakUtil * 100)}%` : ""} · {laneDown(l)}
                  </span>))}</td>
                <td className="n fz-act"><Link to={`/impact?kind=fi&value=${enc(f.fi)}`}>Impact</Link></td>
              </tr>
            ))}
          </tbody>
        </table>
      </>}

      {show("array") && c.arrays.length > 0 && <>
        {head("array", "Arrays", arrays.length, c.arrays.length, <span className="note">front-end port → switch port</span>)}
        <table className="fz-ctbl">
          <thead><tr><th>Array</th><th className="n">Links</th><th>Front-end ports on this switch</th></tr></thead>
          <tbody>
            {arrays.map((a) => (
              <tr key={a.array} className={linksTone(a.links) === "crit" ? "hot" : undefined}>
                <td><ArrayLink name={a.array} tab="frontend" /></td>
                <td className="n">{num(a.links.length)}</td>
                <td><span className="fz-cports">{a.links.map((l) => (
                  <span key={l.port + l.wwpn} className="fz-cfe"><span className="mono">{l.extra || l.wwpn}</span> on {pill(l.port, l.wwpn)}</span>
                ))}</span></td>
              </tr>
            ))}
            {!arrays.length && <tr><td colSpan={3} className="note">No array matches.</td></tr>}
          </tbody>
        </table>
      </>}

      {show("isl") && islRows.length > 0 && <>
        {head("isl", "ISLs to other switches", isl.length, islRows.length, <span className="note">{far ? <>far end <Link to={`/fabric/${enc(far)}?tab=connected`}>{far}</Link></> : farOf ? "far ends from show topology" : "SANset reads no ISL peers: the far switch is not known"} · <Link to={`/fabric/${enc(sw)}?tab=isls`}>ISLs tab</Link></span>)}
        <table className="fz-ctbl">
          <thead><tr><th>ISL</th>{farOf && <th>Far end</th>}<th>Speed</th><th>Member ports</th></tr></thead>
          <tbody>
            {isl.map((r) => (
              <tr key={r.port} className={islTone(r) === "crit" ? "hot" : undefined}>
                <td>{pill(r.port)}</td>
                {farOf && <td>{(() => { const f = farOf(r.port); return f ? <><Link to={`/fabric/${enc(f.sw)}?tab=connected`}>{f.sw}</Link> {f.port}</> : <span className="note">not listed</span>; })()}</td>}
                <td>{r.speed || "–"}</td>
                <td><span className="fz-cports">{r.members.length ? r.members.map((x) => pill(x.Port, x.State)) : <span className="note">single link</span>}</span></td>
              </tr>
            ))}
          </tbody>
        </table>
      </>}

      {show("other") && c.other.length > 0 && <>
        {head("other", "Other devices", other.length, c.other.length, <span className="note">logged in, not an ESXi HBA, array port or FI SANset knows</span>)}
        <div className="scroll fz-conn-list">
          <table className="fz-ctbl">
            <thead><tr><th>Port</th><th>WWPN</th><th>Probably</th><th className="n">Zones</th></tr></thead>
            <tbody>
              {other.map((o) => (
                <tr key={o.port + o.wwpn} className={tone(o.port) === "crit" ? "hot" : undefined}>
                  <td>{pill(o.port)}</td>
                  <td className="mono">{o.wwpn}</td>
                  <td className="note">{o.what}</td>
                  <td className={`n${o.zones === 0 ? " warn" : ""}`}>{num(o.zones)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </>}
      {shownN === 0 && <p className="note fz-foot">{q ? "Nothing connected matches." : "Nothing logged in on this switch."}</p>}
    </div>
  );
}

/** The switch in the middle, its neighbour switches on the left and what hangs off it on the right.
 *  A box's edge is red or amber when a port in that group has a problem; a box filters the list. */
function ConnDiagram({ sw, fabric, groups, isl, grp, pick }: {
  sw: string; fabric: string; grp: string; pick: (g: Group) => void;
  groups: { id: Group; title: string; n: number; links: number; tone: Tone; sub: string }[];
  isl: { id: Group; title: string; n: number; links: number; tone: Tone };
}) {
  const W = 960, rowH = 40, gap = 8;
  const H = Math.max(120, groups.length * (rowH + gap) + 12);
  const sx = 390, sw0 = 180, sy = H / 2 - 30;
  const key = (g: Group) => (e: KeyboardEvent) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); pick(g); } };
  const stroke = (t: Tone) => (t === "crit" ? "var(--critical)" : t === "warn" ? "var(--warning)" : "var(--fz-dline, #cfc6b8)");
  const short = (s: string, n: number) => (s.length > n ? s.slice(0, n - 1) + "…" : s);
  const box = (g: { id: Group; title: string; n: number; tone: Tone }, x: number, y: number, w: number, lines: [string, string]) => (
    <g key={g.id} className={`fz-dbox${grp === g.id ? " on" : ""}${g.n ? "" : " none"}`} role="button" tabIndex={g.n ? 0 : -1} aria-pressed={grp === g.id}
      aria-label={`${lines[0]}: show in the list`} onClick={() => g.n && pick(g.id)} onKeyDown={key(g.id)}>
      <rect x={x} y={y} width={w} height={rowH} rx={8} style={{ stroke: stroke(g.tone) }} strokeWidth={g.tone ? 2 : 1} />
      <text x={x + 12} y={y + 17} className="t">{short(lines[0], 34)}</text>
      <text x={x + 12} y={y + 32} className="s">{short(lines[1], 44)}</text>
    </g>
  );
  return (
    <svg className="fz-diag" viewBox={`0 0 ${W} ${H}`} role="group" aria-label={`What is connected to ${sw}`} style={{ maxHeight: H }}>
      {/* Neighbour switches (ISLs) on the left. */}
      {isl.n > 0 && <>
        <line x1={230} y1={H / 2} x2={sx} y2={H / 2} style={{ stroke: stroke(isl.tone) }} strokeWidth={isl.tone ? 2.5 : 1.5} />
        <text x={(230 + sx) / 2} y={H / 2 - 6} className="e" textAnchor="middle">{num(isl.n)} ISL{isl.n === 1 ? "" : "s"} · {num(isl.links)} ports</text>
        {box(isl, 10, H / 2 - rowH / 2, 220, [isl.title, "neighbour switches"])}
      </>}
      {/* The switch. */}
      <rect x={sx} y={sy} width={sw0} height={60} rx={10} className={`fz-dsw ${fabric === "B" ? "fb" : "fa"}`} />
      <text x={sx + sw0 / 2} y={sy + 27} className="t" textAnchor="middle">{sw}</text>
      <text x={sx + sw0 / 2} y={sy + 45} className="s" textAnchor="middle">Fabric {fabric || "?"}</text>
      {/* What hangs off it, on the right. */}
      {groups.map((g, i) => {
        const y = 6 + i * (rowH + gap);
        const x2 = 700;
        return (
          <Fragment key={g.id}>
            <path d={`M${sx + sw0} ${H / 2} C ${sx + sw0 + 60} ${H / 2}, ${x2 - 60} ${y + rowH / 2}, ${x2} ${y + rowH / 2}`} fill="none" style={{ stroke: stroke(g.tone) }} strokeWidth={g.tone ? 2.5 : 1.5} />
            <text x={x2 - 8} y={y + rowH / 2 - 5} className="e" textAnchor="end">{g.n ? `${num(g.links)} link${g.links === 1 ? "" : "s"}` : ""}</text>
            {box(g, x2, y, 250, [`${g.title}: ${num(g.n)}`, g.n ? (g.sub || (g.id === "host" ? `${num(g.links)} HBAs` : "")) : g.id === "array" ? "no array port logged in" : "none"])}
          </Fragment>
        );
      })}
    </svg>
  );
}
