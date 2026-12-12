import { useSite } from "../site";
import { ErrText } from "../components/ErrText";
import "./fabric.css";
import "./fabricmap.css";
import { Fragment, useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type FabricMapResp, type MapFILink, type MapLink, type MapSwitch } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote } from "../components/Stale";
import { Purpose } from "../components/Purpose";
import { Chips } from "../components/Chips";
import { SortTh } from "../components/SortTh";
import { useUrlState } from "../components/urlState";
import { rate } from "../components/PortTraffic";
import { waitPct } from "./CongestionPage";
import { Answer, type Tone } from "../components/Answer";
import { Term } from "../components/Term";
import { glossary } from "../glossary";
import { fabricQ } from "../queries";

// Fabric map (NDFC SAN "Topology"): every switch and ISL per site and fabric,
// each ISL coloured by its state and load (docs/fabric-map.md). Read-only.

const pct = (v: number) => `${(v * 100).toFixed(v > 0 && v < 0.1 ? 1 : 0)}%`;
const gbps = (s: string) => { const m = /([\d.]+)\s*G/i.exec(s); return m ? parseFloat(m[1]) : 0; };
const levelText: Record<string, string> = { ok: "Fine", warn: "Look at", bad: "Busy", down: "Down" };
const hwFaults = (s: MapSwitch) => s.FanBad + s.PowerBad + s.TempHot;
const linkKey = (l: MapLink) => `${l.A}/${l.APort}>${l.B}/${l.BPort}`;

type Group = { key: string; site: string; fabric: string; switches: MapSwitch[]; links: MapLink[]; fis: MapFILink[] };
const plural = (n: number, one: string, many = `${one}s`) => `${num(n)} ${n === 1 ? one : many}`;

function groups(d: FabricMapResp, siteOrder: string[]): Group[] {
  const by = new Map<string, Group>();
  const key = (site: string, fabric: string) => `${site}|${fabric}`;
  for (const s of d.Switches) {
    const k = key(s.Site, s.Fabric);
    if (!by.has(k)) by.set(k, { key: k, site: s.Site, fabric: s.Fabric, switches: [], links: [], fis: [] });
    by.get(k)!.switches.push(s);
  }
  const at = new Map(d.Switches.map((s) => [s.Name, key(s.Site, s.Fabric)]));
  for (const l of d.Links) {
    const k = at.get(l.A) ?? at.get(l.B);
    if (k && by.has(k)) by.get(k)!.links.push(l);
  }
  for (const f of d.FILinks ?? []) {
    const k = at.get(f.Switch);
    if (k && by.has(k)) by.get(k)!.fis.push(f);
  }
  // A link between two groups (cross-site ISL) is drawn in the first one's group only; the table lists all.
  // Sites in the site picker's order (Settings), then any other by name.
  const rank = (x: string) => { const i = siteOrder.indexOf(x); return i < 0 ? siteOrder.length : i; };
  return [...by.values()].sort((a, b) => rank(a.site) - rank(b.site) || a.site.localeCompare(b.site) || a.fabric.localeCompare(b.fabric));
}

/** One site and fabric: switches on a circle, ISLs as lines. */
function GroupMap({ g, sel, pick, utilShown }: { g: Group; sel: string; pick: (k: string) => void; utilShown: boolean }) {
  // Hovering or focusing a switch dims the links and switches it does not touch.
  const [hov, setHov] = useState("");
  // A switch with ISLs opens on its ISLs tab; one without opens on its ports.
  const swHref = (n: string) => `/fabric/${enc(n)}${g.links.some((l) => l.A === n || l.B === n) ? "?tab=isls" : ""}`;
  const nav = useNavigate();
  const W = 560, H = g.switches.length > 4 ? 380 : g.switches.length > 2 ? 280 : 200, R = Math.min(W, H) / 2 - 62, cx = W / 2, cy = H / 2;
  const pos = new Map<string, [number, number]>();
  g.switches.forEach((s, i) => {
    const n = g.switches.length;
    const a = n === 1 ? 0 : (2 * Math.PI * i) / n - Math.PI / 2;
    // Three switches with no ISL (Gilad's MDS link only to FIs, hosts and arrays) sit in a row: a triangle of unlinked boxes left a blank band.
    const row = n === 3 && !g.links.length;
    pos.set(s.Name, n === 1 ? [cx, cy] : n === 2 ? [cx + (i ? 1 : -1) * (W / 2 - 110), cy] : row ? [cx + (i - 1) * 186, cy] : [cx + (W / 2 - 96) * Math.cos(a), cy + R * Math.sin(a)]);
  });
  // Centre the drawing (a triangle leaves the bottom empty).
  if (g.switches.length > 2) {
    const ys = [...pos.values()].map((p) => p[1]);
    const dy = cy - (Math.min(...ys) + Math.max(...ys)) / 2;
    for (const [k, p] of pos) pos.set(k, [p[0], p[1] + dy]);
  }
  // Crop to the drawing plus room for the boxes.
  const ys2 = [...pos.values()].map((p) => p[1]);
  const vy = Math.max(0, Math.min(...ys2) - 48), vh = Math.min(H, Math.max(...ys2) + 48 - vy);
  // Several ISLs between the same two switches bend apart.
  const pairN = new Map<string, number>();
  const pairI = new Map<string, number>();
  for (const l of g.links) { const p = [l.A, l.B].sort().join("|"); pairN.set(p, (pairN.get(p) ?? 0) + 1); }
  const fabCls = g.fabric === "B" ? "fm-b" : "fm-a";
  return (
    <svg className={`fm-svg ${fabCls}${hov ? " fm-hov" : ""}`} viewBox={`0 ${vy} ${W} ${vh}`} role="img" aria-label={`Fabric ${g.fabric}${g.site ? ` at ${g.site}` : ""}: ${g.switches.length} switches, ${g.links.length} ISLs`}>
      {g.links.map((l) => {
        const a = pos.get(l.A), b = pos.get(l.B);
        if (!a || !b) return null;
        const p = [l.A, l.B].sort().join("|");
        const n = pairN.get(p) ?? 1, i = pairI.get(p) ?? 0;
        pairI.set(p, i + 1);
        const off = (i - (n - 1) / 2) * 26;
        const mx = (a[0] + b[0]) / 2, my = (a[1] + b[1]) / 2;
        const dx = b[0] - a[0], dy = b[1] - a[1], len = Math.hypot(dx, dy) || 1;
        const qx = mx - (dy / len) * off * 2, qy = my + (dx / len) * off * 2;
        const lx = mx - (dy / len) * off, ly = my + (dx / len) * off;
        const w = Math.max(2, Math.min(9, 1.5 + Math.log2(Math.max(gbps(l.Speed), 8) / 8) * 1.6));
        const k = linkKey(l);
        const title = `${l.A} ${l.APort} ↔ ${l.B} ${l.BPort}${l.Speed ? ` · ${l.Speed}` : ""}${l.Members ? ` · ${l.MembersUp} of ${l.Members} members up` : ""}${utilShown ? ` · busy ${pct(l.Util)}` : ""}${l.Why ? ` · ${l.Why}` : ""}`;
        return (
          <g key={k} className={`fm-link lv-${l.Level}${sel === k ? " on" : ""}${hov && (l.A === hov || l.B === hov) ? " near" : ""}`} onClick={() => pick(sel === k ? "" : k)} tabIndex={0} role="button" aria-label={title}
            onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); pick(sel === k ? "" : k); } }}>
            <title>{title}</title>
            <path d={`M${a[0]},${a[1]} Q${qx},${qy} ${b[0]},${b[1]}`} className="fm-hit" />
            <path d={`M${a[0]},${a[1]} Q${qx},${qy} ${b[0]},${b[1]}`} className="fm-line" style={{ strokeWidth: w }} pathLength={l.Level === "down" ? undefined : 1} />
            {(utilShown || l.Level !== "ok") && (
              <g transform={`translate(${lx},${ly})`} className="fm-tag">
                <rect x={-26} y={-10} width={52} height={20} rx={10} />
                <text y={4} textAnchor="middle">{l.Level === "down" ? "down" : utilShown ? pct(l.Util) : "!"}</text>
              </g>
            )}
          </g>
        );
      })}
      {g.switches.map((s) => {
        const [x, y] = pos.get(s.Name)!;
        const bad = hwFaults(s);
        return (
          <g key={s.Name} className={`fm-node${hov && (hov === s.Name || g.links.some((l) => (l.A === hov && l.B === s.Name) || (l.B === hov && l.A === s.Name))) ? " near" : ""}`} transform={`translate(${x},${y})`}
            onMouseEnter={() => setHov(s.Name)} onMouseLeave={() => setHov("")} onFocus={() => setHov(s.Name)} onBlur={() => setHov("")} onClick={() => nav(swHref(s.Name))} tabIndex={0} role="link"
            aria-label={`${s.Name}: ${s.Model || "model unknown"}, ${s.Hosts} host HBAs, ${s.Storage} array ports${bad ? `, ${bad} hardware faults` : ""}`}
            onKeyDown={(e) => { if (e.key === "Enter") nav(swHref(s.Name)); }}>
            <title>{`${s.Name}${s.Hostname && s.Hostname !== s.Name ? ` (${s.Hostname})` : ""} · ${s.Model || "model not read"} · NX-OS ${s.Version || "?"} · ${num(s.PortsUp)} of ${num(s.Ports)} ports up`}</title>
            <rect x={-80} y={-30} width={160} height={60} rx={10} className={bad ? "bad" : undefined} />
            <text y={-10} textAnchor="middle" className="fm-name">{s.Name}</text>
            <text y={6} textAnchor="middle" className="fm-sub">{num(s.Hosts)} HBA{s.Hosts === 1 ? "" : "s"} · {num(s.Storage)} array port{s.Storage === 1 ? "" : "s"}</text>
            {(() => {
              // The FIs whose uplinks land here and the ports (port-channels) they land on (audit F137).
              const mine = g.fis.filter((f) => f.Switch === s.Name);
              const nFI = new Set(mine.map((f) => f.FI)).size;
              return nFI > 0 ? <text y={20} textAnchor="middle" className="fm-sub">{plural(nFI, "UCS FI")} · {plural(mine.length, "uplink port")}</text>
                : s.FIs > 0 ? <text y={20} textAnchor="middle" className="fm-sub">{plural(s.FIs, "FI uplink port")}</text> : null;
            })()}
            {bad > 0 && <circle cx={72} cy={-24} r={7} className="fm-fault"><title>{`${bad} hardware fault${bad === 1 ? "" : "s"}`}</title></circle>}
          </g>
        );
      })}
    </svg>
  );
}

function LinkCard({ l, d, close }: { l: MapLink; d: FabricMapResp; close: () => void }) {
  const end = (sw: string, port: string, state: string) => (
    <div><small>{sw}</small><b><Link className="mono" to={`/fabric/${enc(sw)}?tab=isls&port=${enc(port)}`}>{port}</Link>{state && !/^up|trunking/i.test(state) && <span className="tag crit" style={{ marginLeft: 6 }}>{state}</span>}</b></div>
  );
  return (
    <section className={`pn fm-card${l.Level === "bad" || l.Level === "down" ? " hot" : ""}`} aria-label="ISL">
      <div className="ph">
        <h2 className="mono">{l.A} ↔ {l.B}</h2>
        {l.Level !== "ok" && <span className={`tag ${l.Level === "warn" ? "warn" : "crit"}`}>{l.Why || levelText[l.Level]}</span>}
        <span className="fz-acts"><button type="button" className="btn xs" onClick={close}>Close</button></span>
      </div>
      <div className="pb fz-facts">
        {end(l.A, l.APort, l.State)}
        {end(l.B, l.BPort, l.BState)}
        <div><small>Speed</small><b>{l.Speed || "–"}</b></div>
        <div><small><Term k="portchannel">Members</Term></small><b>{l.Members ? `${l.MembersUp} of ${l.Members} up` : "single port"}</b></div>
        {d.Metrics && <>
          <div title="Last 15 minutes, as seen from the first end"><small>Rx / Tx</small><b>{rate(l.RxBps)} / {rate(l.TxBps)}</b></div>
          <div title="Busier end and direction: last 15 minutes, and the peak 5 minutes of the last hour"><small>Busy</small><b className={l.Util >= d.UtilBad ? "crit" : l.Util >= d.UtilWarn ? "warn" : undefined}>{pct(l.Util)}</b> <span className="note">peak {pct(l.UtilPeak)}</span></div>
          <div title="Worse end, last hour"><small><Term k="txwait">TxWait</Term></small><b className={l.TxWaitPct >= 1 ? "warn" : undefined}>{waitPct(l.TxWaitPct)}</b></div>
          <div title="Both ends, last hour"><small><Term k="crc">CRC errors</Term></small><b className={l.CRC > 0 ? "crit" : undefined}>{l.CRC > 0 ? num(Math.round(l.CRC)) : "none"}</b></div>
        </>}
        {l.OneSided && <div className="fz-who"><small>Note</small><b className="note">Only one end lists this link. The far switch's last read is older, or it refused <span className="mono">show topology</span>.</b></div>}
      </div>
      <div className="fm-acts"><Link to={`/impact?kind=port&value=${enc(`${l.A}/${l.APort}`)}`}>What uses this ISL</Link> · <Link to={`/fabric/${enc(l.A)}?port=${enc(l.APort)}`}>Traffic chart</Link></div>
    </section>
  );
}

/** Plain answer for someone who does not know SAN switches: are the links between switches OK, and who acts. */
function MapAnswer({ d, probs, faults }: { d: FabricMapResp; probs: MapLink[]; faults: MapSwitch[] }) {
  const down = probs.filter((l) => l.Level === "down").length;
  const busy = probs.filter((l) => l.Level === "bad").length;
  const look = probs.length - down - busy;
  const tone: Tone = !d.Switches.length || (!d.Links.length && d.Unmatched.some((x) => x.Why === "peers not read") && !faults.length) ? "none" : down || busy || faults.length ? "crit" : look ? "warn" : "ok";
  const parts = [down && `${num(down)} down`, busy && `${num(busy)} very busy`, look && `${num(look)} to look at`].filter(Boolean).join(", ");
  // ISL ports whose far end was never read (the switch's "show topology" not read): not "every link fine".
  const unread = d.Unmatched.filter((x) => x.Why === "peers not read").length;
  const headline = !d.Switches.length ? "No switches read yet."
    : !d.Links.length && unread ? <>{num(unread)} ISL{unread === 1 ? "" : "s"} (E-mode ports and port-channels) seen on the switches, but which switch {unread === 1 ? "it goes" : "they go"} to was not read yet{faults.length ? `; ${num(faults.length)} switch${faults.length === 1 ? " has" : "es have"} a hardware fault` : ""}.</>
    : !d.Links.length && !d.Unmatched.length ? <>No links between switches: no port is in ISL (E) mode{faults.length ? `; ${num(faults.length)} switch${faults.length === 1 ? " has" : "es have"} a hardware fault` : ""}.</>
    : probs.length ? <>{num(probs.length)} of {num(d.Links.length)} links between switches {probs.length === 1 ? "needs" : "need"} a look: {parts}{faults.length ? `; ${num(faults.length)} switch${faults.length === 1 ? " has" : "es have"} a hardware fault` : ""}.</>
    : faults.length ? <>Every link between switches is fine, but {num(faults.length)} switch{faults.length === 1 ? " has" : "es have"} a hardware fault.</>
    : <>All {num(d.Links.length)} links between switches are fine.</>;
  return (
    <Answer tone={tone} headline={headline} lines={[
      { label: "What this shows", body: <>Each box is a SAN switch, each line an <Term k="isl">ISL</Term> (a cable between two switches). Under each fabric, the UCS fabric interconnects whose uplinks (a <Term k="portchannel">port-channel</Term>) land on each switch. Fabric A and B are two separate networks: every server uses both, so one can fail.</> },
      ...(tone !== "ok" && tone !== "none" ? [{ label: "What to do", body: <>{probs.length ? (down || busy ? "Click a red line to see which ports. " : "Click an amber line to see why. ") : "Open the switch with the fault below. "}A down link, errors or a hardware fault is for the SAN network team; a busy link slows the servers behind it, so check <Link to="/top-ports">Top ports</Link> for who sends the traffic.</> }] : []),
    ]} />
  );
}

export function FabricMapPage() {
  const [u, set] = useUrlState({ isl: "", show: "", sort: "-busy" });
  const q = useQuery({ queryKey: ["fabric-map"], queryFn: ({ signal }) => api<FabricMapResp>("/api/fabric/map", signal), refetchInterval: 60_000 });
  const fq = useQuery(fabricQ()); // UCS FIs: Gilad's MDS have no ISLs, their port-channels are uplinks to the FIs
  const d = q.data;
  const { sites } = useSite();
  const siteOrder = useMemo(() => sites.map((x) => x.Name), [sites]);
  const gs = useMemo(() => (d ? groups(d, siteOrder) : []), [d, siteOrder]);
  if (q.isPending) return <Loading what="the fabric map" />;
  if (q.isError) return <Failed error={q.error} />;
  if (!d) return null;
  const sel = d.Links.find((l) => linkKey(l) === u.isl);
  const probs = d.Links.filter((l) => l.Level !== "ok");
  const faults = d.Switches.filter((s) => hwFaults(s) > 0);
  const rows = (u.show === "problems" ? probs : d.Links).slice().sort((a, b) => {
    const s = u.sort.replace(/^-/, ""), dir = u.sort.startsWith("-") ? -1 : 1;
    const v = (l: MapLink) => s === "busy" ? l.Util : s === "crc" ? l.CRC : s === "txwait" ? l.TxWaitPct : s === "speed" ? gbps(l.Speed) : 0;
    return s === "name" ? dir * (`${a.A}${a.APort}`).localeCompare(`${b.A}${b.APort}`) : dir * (v(a) - v(b));
  });
  const th = (id: string, label: string, title?: string) => <SortTh id={id} sort={u.sort} onSort={(v) => set({ sort: v })} first="-" title={title} className="r">{label}</SortTh>;
  // "every ISL fine" only when there are ISLs and each was read; unread far ends say so.
  const unreadIsl = d.Unmatched.filter((x) => x.Why === "peers not read").length;
  const sub = !d.Switches.length ? "no switches"
    : [plural(d.Switches.length, "switch", "switches"),
      d.Links.length ? `${num(d.Links.length)} ISLs${probs.length ? `, ${num(probs.length)} to look at` : ", every one fine"}` : "",
      unreadIsl ? `${num(unreadIsl)} ISL${unreadIsl === 1 ? "" : "s"}, far end not read` : "",
      !d.Links.length && !d.Unmatched.length ? "no ISL ports" : ""].filter(Boolean).join(" · ");
  return (
    <div className="fz fm">
      <div className="fz-head">
        <div><h1>Fabric map<small>{sub}</small></h1><Purpose /></div>
      </div>
      <StaleNote types={["mds"]} />
      <MapAnswer d={d} probs={probs} faults={faults} />
      {!d.Known && <p className="note warn">This topology was built before SANset read ISL peers. The map fills in after the next hourly switch read.</p>}
      {d.Errors?.length ? <p className="note warn">Some ISL counters are missing: <ErrText list={d.Errors} /></p> : null}
      {faults.length > 0 && (
        <p className="note warn fm-faults">Hardware faults: {faults.map((s, i) => <Fragment key={s.Name}>{i > 0 && ", "}<Link to={`/fabric/${enc(s.Name)}?tab=hardware`}>{s.Name}</Link> ({[s.FanBad && `${s.FanBad} fan`, s.PowerBad && `${s.PowerBad} power supply`, s.TempHot && `${s.TempHot} hot sensor`].filter(Boolean).join(", ")})</Fragment>)}</p>
      )}
      <div className="fm-legend" aria-hidden="true">
        <span><i className="lv-ok" />Fine</span><span><i className="lv-warn" />Look at: busy over {pct(d.UtilWarn)}, a cable of the bundle down, <Term k="crc">errors</Term> or <Term k="txwait">waits</Term></span><span><i className="lv-bad" />Busy over {pct(d.UtilBad)}</span><span><i className="lv-down" />Down</span>
        <span className="note">Line width is link speed. Click a switch to open it, a line for the ISL.</span>
      </div>
      {sel && <LinkCard l={sel} d={d} close={() => set({ isl: "" })} />}
      <div className="fm-grid">
        {gs.map((g) => (
          <section key={g.key} className={`pn fm-group ${g.fabric === "B" ? "fb" : "fa"}`} aria-label={`Fabric ${g.fabric}${g.site ? ` ${g.site}` : ""}`}>
            <div className="ph"><h2><span className={g.fabric === "B" ? "lane-b" : "lane-a"}>Fabric {g.fabric}</span>{g.site && <span className="note"> · {g.site}</span>}</h2>
              <span className="note">{plural(g.switches.length, "switch", "switches")}{g.links.length ? ` · ${plural(g.links.length, "ISL")}` : ""}{g.links.some((l) => l.Level !== "ok") ? ` · ${num(g.links.filter((l) => l.Level !== "ok").length)} to look at` : ""}{g.fis.length ? ` · ${plural(new Set(g.fis.map((f) => f.FI)).size, "UCS FI")}` : ""}</span></div>
            {g.switches.length > 0 && <GroupMap g={g} sel={u.isl} pick={(k) => set({ isl: k })} utilShown={d.Metrics} />}
            {(() => {
              const fis = (fq.data?.FIs ?? []).filter((f) => f.Side === g.fabric && (!g.site || (f.Site ?? "") === g.site)).sort((x, y) => x.Domain.localeCompare(y.Domain, undefined, { numeric: true }));
              if (!fis.length) return g.links.length === 0 && <p className="note pad">{g.switches.length > 1 ? d.Known ? "No ISLs between these switches." : "No ISL read between these switches yet." : "One switch: no ISLs inside this fabric."}</p>;
              return (
                <div className="fm-fis">
                  <small>Uplinks to UCS fabric interconnects</small>
                  <ul>{fis.map((f) => {
                    const down = f.Uplinks - f.UplinksUp;
                    return <li key={`${f.Domain}/${f.Side}`}><Link to={`/fabric/fi/${enc(f.Domain)}/${enc(f.Side)}`} title={`${f.Domain} FI-${f.Side}: ${f.UplinksUp} of ${f.Uplinks} uplinks up`}>{down > 0 && <span className="fz-sdot crit" aria-hidden="true" />}{f.Domain} <b>{f.UplinksUp}/{f.Uplinks}</b></Link></li>;
                  })}</ul>
                </div>
              );
            })()}
          </section>
        ))}
      </div>

      {(d.Links.length > 0 || d.Unmatched.length > 0) && <section className="pn" aria-labelledby="h-isls">
        <div className="ph"><h2 id="h-isls"><Term k="isl">ISLs</Term><span className="count">{num(rows.length)}</span></h2>
          <Chips label="Show" value={u.show} onChange={(v) => set({ show: v })} options={[{ value: "problems", label: "To look at", count: probs.length }]} /></div>
        {rows.length === 0 ? <p className="note pad">{u.show && d.Links.length ? "Every ISL is fine." : unreadIsl ? `No ISL read yet: ${num(unreadIsl)} ISL${unreadIsl === 1 ? "" : "s"} below, far end not read.` : d.Unmatched.length ? "No ISL with both ends read." : "No ISL ports: the switches link to UCS FIs, hosts and arrays only."}</p> : (
          <div className="scroll">
            <table className="fm-tbl">
              <thead><tr>
                <SortTh id="name" sort={u.sort} onSort={(v) => set({ sort: v })}>From</SortTh><th>To</th>
                {th("speed", "Speed")}<th className="r" title="Cables in this link (a port-channel bundles several)"><Term k="portchannel">Members</Term></th>
                {d.Metrics && <>{th("busy", "Busy", `${glossary.busy.text} Busier end and direction, last 15 minutes; peak of the last hour.`)}<th className="r">Rx / Tx</th>{th("txwait", "TxWait", `${glossary.txwait.text} Last hour.`)}{th("crc", "CRC", `${glossary.crc.text} Both ends, last hour.`)}</>}
                <th>State</th>
              </tr></thead>
              <tbody>
                {rows.map((l) => (
                  <tr key={linkKey(l)} className={u.isl === linkKey(l) ? "sel" : undefined}>
                    <td className="mono"><Link to={`/fabric/${enc(l.A)}?tab=isls&port=${enc(l.APort)}`}>{l.A} {l.APort}</Link> <span className={l.Fabric === "B" ? "lane-b" : "lane-a"}>{l.Fabric}</span></td>
                    <td className="mono"><Link to={`/fabric/${enc(l.B)}?tab=isls&port=${enc(l.BPort)}`}>{l.B} {l.BPort}</Link>{l.BSite && l.BSite !== l.ASite && <span className="note"> · {l.BSite}</span>}</td>
                    <td className="r">{l.Speed ? l.Speed.replace(/\s*Gbps$/i, "G") : "–"}</td>
                    <td className={`r${l.Members && l.MembersUp < l.Members ? " warn" : ""}`}>{l.Members ? `${l.MembersUp}/${l.Members}` : "–"}</td>
                    {d.Metrics && <>
                      <td className={`r${l.Util >= d.UtilBad ? " crit" : l.Util >= d.UtilWarn ? " warn" : ""}`}>{pct(l.Util)}<div className="note">peak {pct(l.UtilPeak)}</div></td>
                      <td className="r">{rate(l.RxBps)}<div className="note">{rate(l.TxBps)}</div></td>
                      <td className={`r${l.TxWaitPct >= 1 ? " warn" : ""}`}>{waitPct(l.TxWaitPct)}</td>
                      <td className={`r${l.CRC > 0 ? " crit" : ""}`}>{l.CRC > 0 ? num(Math.round(l.CRC)) : "–"}</td>
                    </>}
                    <td><button type="button" className={`linkbtn ${l.Level === "ok" ? "muted" : l.Level === "warn" ? "warn" : "crit"}`} onClick={() => set({ isl: linkKey(l) })}>{l.Level === "ok" ? "fine" : l.Why || levelText[l.Level]}</button></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>}

      {d.Unmatched.length > 0 && (
        <section className="pn" aria-labelledby="h-unm">
          <div className="ph"><h2 id="h-unm">{unreadIsl === d.Unmatched.length ? "ISLs, far end not read" : "ISLs to switches SANset does not poll or did not read"}<span className="count">{num(d.Unmatched.length)}</span></h2>
            <span className="note">Add the far switch as a source to see both ends, or check the peer read.</span></div>
          <div className="scroll">
            <table className="fm-tbl">
              <thead><tr><th>Port</th><th>Far end</th><th>Why</th></tr></thead>
              <tbody>
                {d.Unmatched.map((x) => (
                  <tr key={`${x.Switch}/${x.Port}`}>
                    <td className="mono"><Link to={`/fabric/${enc(x.Switch)}?tab=isls&port=${enc(x.Port)}`}>{x.Switch} {x.Port}</Link></td>
                    <td>{x.PeerName || x.PeerIP ? <>{x.PeerName || x.PeerIP} <span className="mono">{x.PeerPort}</span>{x.PeerDomain ? <span className="note"> · domain {x.PeerDomain}</span> : null}</> : <span className="muted">unknown</span>}</td>
                    <td className="note">{x.Why === "not polled" ? "Not a switch SANset polls" : x.Why === "peers not read" ? "This switch's ISL peers (show topology) were not read yet" : "No ISL peer listed for this E port"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
    </div>
  );
}
