import { smooth } from "../base";
import { ErrText } from "../components/ErrText";
import "./storage.css";
import "./fabric.css";
import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayHref, arrayLabel, rateBytes, enc, iopsShort, ms, num, ratio, type Consumer, type NeighboursResp, type Resource } from "../api";
import { Failed, Loading } from "../components/Status";
import { StaleNote, useFreshness } from "../components/Stale";
import { neighboursUnread, storeState } from "../coldstart";
import { Purpose } from "../components/Purpose";
import { hasPlatform, usePresent } from "../components/present";
import { ListFilters } from "../components/ListFilters";
import { ArrayLink } from "../components/ArrayLink";
import { Select, optsFrom } from "../components/Select";
import { sortRows } from "../components/SortTh";
import { matchText } from "../components/listFilter";

// Default: most slowed first, so the resource that hurts the most leads (an old ?sort=-slowed link reads the same).
const nbSorts = [
  { value: "", label: "Worst first" },
  { value: "-stress", label: "Most stressed" },
  { value: "-iops", label: "Most IOPS" },
  { value: "system", label: "Array or switch" },
];
import { setFilters } from "../components/urlState";
import { neighboursQuiet } from "../sitetext";
import { stressRank, worstRank } from "../nbsort";
import { objectHref, poolHref, unitHref } from "../links";
import { headroomText, windowLabel } from "../format";

const kindText: Record<Resource["Kind"], string> = { array: "Array pool", director: "FE director", port: "FE port", pool: "PowerFlex pool", aggr: "NetApp aggregate", isl: "ISL" };

/** One plain line per resource kind, for the title= tooltip on the jargon. */
const kindHelp: Record<Resource["Kind"], string> = {
  array: "The PowerMax array's shared disk pool: every storage group on the array uses it",
  director: "Front-end director: the PowerMax board whose ports the hosts connect to",
  port: "Front-end port: a PowerMax port the hosts connect to through the switches",
  pool: "PowerFlex storage pool: the disks its volumes share",
  aggr: "NetApp aggregate: the group of disks its volumes share",
  isl: "Inter-switch link: the cable between two SAN switches that traffic crosses",
};

/** Slowed lists longer than this fold behind "N more". */
const foldAt = 5;

/** A card's id, for the jump list at the top. */
const cardId = (r: Resource) => `nb-${r.Kind}-${r.System}-${r.ID}`.replace(/[^A-Za-z0-9_-]/g, "_");

/** The resource-type filter (?type=): FE directors and ports go together. */
const types: { key: string; label: string; kinds: Resource["Kind"][] }[] = [
  { key: "pmax-pool", label: "PowerMax pool", kinds: ["array"] },
  { key: "fe", label: "FE port", kinds: ["director", "port"] },
  { key: "pflex", label: "PowerFlex pool", kinds: ["pool"] },
  { key: "aggr", label: "NetApp aggregate", kinds: ["aggr"] },
  { key: "isl", label: "ISL", kinds: ["isl"] },
];

/** PowerMax serials read best as their last digits; a switch names its fabric. */
function sys(r: { System: string; Fabric?: string }, platform: string): string {
  if (platform === "mds") return r.Fabric ? `${r.System} (fabric ${r.Fabric})` : r.System;
  return platform === "powermax" ? arrayLabel(r.System) : r.System;
}

/** What the members are called, by platform. */
const memberText: Record<Resource["Platform"], [string, string]> = {
  powermax: ["Storage group", "group"], powerflex: ["Volume", "volume"], ontap: ["Volume", "volume"], mds: ["Host", "host"],
};

/** IOPS, or a host's switch port use in %. */
function load(c: Consumer): string {
  return c.Unit === "%" ? `${c.IOPS.toFixed(0)}%` : iops(c.IOPS);
}
function loadNormal(c: Consumer): string {
  return c.Unit === "%" ? `${c.IOPSNormal.toFixed(0)}%` : iops(c.IOPSNormal);
}

const iops = iopsShort;

/** "FA-1D … FA-8D (8)" for a long list of directors or ports. */
function idText(id: string, kind: string): string {
  const ids = id.split(", ");
  return ids.length > 3 ? `${ids[0]} … ${ids[ids.length - 1]} (${ids.length} ${kind}s)` : id;
}

function times(now: number, normal: number): string {
  return normal > 0 ? ratio(now / normal) : "";
}

function stressText(r: Resource, short = false): string {
  const s = r.Stress;
  if (!s) return "";
  // An aggregate is measured against its optimal point (Harvest headroom), so it can pass 100%: not "busy".
  // short: the list's Load column (the pill was cut at 1180: "91% busy (15-min av"); the full text is its hover.
  if (s.Unit === "%" && short) return r.Kind === "aggr" ? `headroom ${s.Now.toFixed(0)}%` : `${s.Now.toFixed(0)}% busy`;
  if (s.Unit === "%") return r.Kind === "aggr" ? `aggregate headroom ${headroomText(s.Now, "15m")}` : `${s.Now.toFixed(0)}% busy (${windowLabel("15m")})`;
  if (s.Unit === "ms") return s.Normal > 0 ? `${ms(s.Now)} ${ratio(s.Now / s.Normal)} normal` : ms(s.Now);
  return `${rateBytes(s.Now)} rebuild`;
}

/** The server writes "3.5x its normal"; the app writes "×3.5 normal" everywhere else. */
function verdictText(v: string): string {
  return v.replace(/(\d+(?:\.\d+)?)x its normal/g, "×$1 its normal").replace(/(\d+(?:\.\d+)?)x\b/g, "×$1");
}

function name(c: Consumer) {
  const label = c.ID;
  if (c.Kind === "host") return <Link to={`/hosts/${enc(c.System)}/${enc(c.ID)}`} title={`${c.ID} (${c.System})`}>{label}</Link>;
  // ONTAP volume names repeat across clusters: the volume on its own cluster's page (latency, LUNs, hosts).
  // Each name opens its own page: the ONTAP volume, the storage group, the PowerFlex volume (names repeat across systems: the link names both).
  if (c.Kind === "navol") return <Link to={unitHref("ontap", c.System, c.ID)} title={`${c.ID} on ${c.System}`}>{label}</Link>;
  if (c.Kind === "sg") return <Link to={objectHref("sg", { array: c.System, sg: c.ID })}>{label}</Link>;
  return <Link to={objectHref("pfvol", { system: c.System, volume: c.ID })}>{label}</Link>;
}

/** A busy shared resource's own page: director, port, pool (SRP, PowerFlex pool), aggregate. "" for several at once or none. */
function resHref(r: Resource): string {
  const one = !!r.ID && !/[\s,…]/.test(r.ID);
  switch (r.Kind) {
    case "director": return one ? objectHref("director", { array: r.System, director: r.ID }) : "";
    case "port": return one && r.Platform === "powermax" ? objectHref("pmax-port", { array: r.System, port: r.ID }) : "";
    case "pool": return r.Platform === "powermax" ? objectHref("srp", { array: r.System, srp: one ? r.ID : "" }) : one ? poolHref(r.Platform, r.System, r.ID) : "";
    case "aggr": return one ? objectHref("aggr", { cluster: r.System, aggr: r.ID }) : "";
    case "isl": return "";
  }
  return "";
}

// Noisy neighbours: shared array resources under stress, the storage groups
// or volumes that grew into them, and the ones slowed down.
const CARDS = 3;

export function NeighboursPage() {
  const [sp, setSp] = useSearchParams();
  const [allCards, setAllCards] = useState(false);
  const type = sp.get("type") ?? "";
  const setType = (t: string) => set({ type: t });
  const set = (kv: Record<string, string>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(kv)) { if (v) n.set(k, v); else n.delete(k); }
    setFilters(setSp, sp, n);
  };
  const f = { q: sp.get("q") ?? "", array: sp.get("array") ?? "", vc: "", sort: sp.get("sort") === "-slowed" ? "" : sp.get("sort") ?? "" };
  const present = usePresent();
  const q = useQuery({ queryKey: ["neighbours"], queryFn: ({ signal }) => api<NeighboursResp>("/api/neighbours", signal), refetchInterval: 60_000 });
  const fr = useFreshness();
  if (q.isPending) return <Loading what="shared resources" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const all = d.Resources ?? [];
  const pick = types.find((t) => t.key === type);
  // Only what the site has: no "0 PowerFlex pools" where there is no PowerFlex.
  const lookedAt = [
    hasPlatform(present, "powermax") && `${num(d.Groups)} storage groups on ${num(d.Arrays)} arrays`,
    hasPlatform(present, "powerflex") && `${num(d.Pools)} PowerFlex pools`,
    hasPlatform(present, "netapp") && `${num(d.Aggrs ?? 0)} NetApp aggregates`,
    hasPlatform(present, "mds") && `${num(d.ISLs ?? 0)} ISL ports`,
  ].filter(Boolean).join(", ");
  const byType = pick ? all.filter((r) => pick.kinds.includes(r.Kind)) : all;
  const member = (c: Consumer) => c.ID;
  const rs = sortRows(byType.filter((r) => (!f.array || r.System === f.array) && matchText(f.q, r.System, sys(r, r.Platform), r.ID, kindText[r.Kind], ...r.Greedy.map(member), ...r.Top.map(member), ...r.Victims.map(member))), f.sort || "-slowed", {
    slowed: worstRank, stress: stressRank, iops: (r) => r.IOPS, system: (r) => sys(r, r.Platform),
  });
  const count = (kinds: Resource["Kind"][]) => all.filter((r) => kinds.includes(r.Kind)).length;
  const hurt = rs.reduce((a, r) => a + r.VictimsTotal, 0);
  // No store, an empty store or no array numbers: "not readable" / "not in yet", never "nothing busy".
  const unread = neighboursUnread({ ...d, Resources: all }, { powermax: hasPlatform(present, "powermax"), powerflex: hasPlatform(present, "powerflex"), netapp: hasPlatform(present, "netapp") }, storeState(fr.data, fr.isError));
  return (
    <>
      <div className="st-head">
        <div><h1>Noisy neighbours<small>{rs.length ? `${rs.length} busy · ${num(hurt)} slowed` : unread ? unread.head : "nothing busy"}</small></h1><Purpose /></div>
        <details className="how rp-how">
          <summary>How it's measured</summary>
          <p>Last 15 minutes. Grew: IOPS {d.IOPSJump}× its 7-day normal and 1,000 above it. Slowed: writes over {d.SlowMs} ms and {d.SlowRatio}× normal.</p>
          <p>
            Looked at {lookedAt}.{hasPlatform(present, "powermax") && <> Directors and ports come from zoning: the array ports each group's hosts are zoned to
            {d.Unmapped ? ` (${num(d.Unmapped)} groups not zoned to ESXi hosts count on their array only)` : ""}.</>}
          </p>
          {hasPlatform(present, "netapp") && <p>Aggregate: its volumes, busy at 85% of its optimal point (Harvest headroom).</p>}
          {hasPlatform(present, "mds") && <p>ISL: the hosts on its switch zoned to a target on another switch; grew is their switch port use. SANset reads no FSPF routes, so every ISL of the switch counts.</p>}
        </details>
      </div>
      <StaleNote types={["aria", "unisphere", "powerflex", "mds"]} />
      {d.Errors?.length ? <p className="note warn">Some numbers are missing: <ErrText list={d.Errors} /></p> : null}
      <section className="pn st-bar nb-bar" aria-label="Filters">
        <div className="seg sm" role="group" aria-label="Resource type">
          <button type="button" aria-pressed={!pick} onClick={() => setType("")}>All</button>
          {types.filter((t) => hasPlatform(present, t.key === "fe" ? "powermax" : t.key)).map((t) => <button key={t.key} type="button" title={kindHelp[t.kinds[0]]} aria-pressed={pick?.key === t.key} onClick={() => setType(t.key)}>{t.label} <span className="muted">{count(t.kinds)}</span></button>)}
        </div>
        {all.length > 0 && (
          <ListFilters f={f} set={set} placeholder="Array, port, group or host" arrays={optsFrom(byType, (r) => r.System, (k) => { const r = byType.find((x) => x.System === k)!; return sys({ System: k }, r.Platform); })}>
            <Select size="sm" label="Sort by" prefix="Sort" value={f.sort} onChange={(v) => set({ sort: v })} options={nbSorts} />
          </ListFilters>
        )}
      </section>
      {!rs.length && unread && (
        <section className="pn nb-empty" role="status">
          <p>Neighbours {unread.head}. {unread.why}</p>
        </section>
      )}
      {!rs.length && !unread && (
        <section className="pn nb-empty">
          <p>{f.q || f.array ? "Nothing matches these filters." : pick ? `Nothing to do on ${pick.label} resources.` : neighboursQuiet({ powermax: hasPlatform(present, "powermax"), powerflex: hasPlatform(present, "powerflex"), netapp: hasPlatform(present, "netapp"), mds: hasPlatform(present, "mds") })}</p>
          <p className="note">Looked at {lookedAt}.</p>
        </section>
      )}
      {rs.length > 1 && <Summary rs={rs} onJump={() => setAllCards(true)} />}
      {/* Calm (Dec 12): the summary lists every busy resource; the detail cards of the worst three show, the rest on request. */}
      {(allCards ? rs : rs.slice(0, CARDS)).map((r) => <ResourceCard key={`${r.Kind}/${r.System}/${r.ID}`} r={r} />)}
      {!allCards && rs.length > CARDS && <p className="note"><button type="button" className="btn sm" onClick={() => setAllCards(true)}>Show the other {rs.length - CARDS} cards</button></p>}
    </>
  );
}

function ResourceCard({ r }: { r: Resource }) {
  const bad = r.Stress?.Bad;
  const grew = r.Greedy.length > 0;
  const users = grew ? r.Greedy : r.Top;
  const [who, one] = memberText[r.Platform] ?? ["Member", "member"];
  const pct = r.Platform === "mds";
  const [all, setAll] = useState(false);
  const victims = all ? r.Victims : r.Victims.slice(0, foldAt);
  // Next step: when it started (heatmap), or the switch for an ISL.
  const next = r.Platform === "mds" ? <Link className="btn xs" to={`/fabric/${enc(r.System)}`} title={`Switch ${r.System}`}>Switch</Link>
    : <Link className="btn xs" to={r.Platform === "powermax" ? `/heatmap?array=${enc(r.System)}` : `/heatmap?platform=${r.Platform}&array=${enc(r.System)}`} title={`Latency heatmap of ${sys(r, r.Platform)}`}>Heatmap</Link>;
  const own = r.Platform === "mds" ? null : <Link className="btn xs" to={arrayHref(r.System, r.Kind === "director" || r.Kind === "port" ? "frontend" : r.Kind === "pool" || r.Kind === "aggr" ? "capacity" : "groups", r.Platform)} title={`Open ${sys(r, r.Platform)}`}>Array</Link>;
  return (
    <section className="pn nb-card fadein" id={cardId(r)} aria-label={`${kindText[r.Kind]} ${r.ID}`}>
      <div className="ph">
        <h2>
          <span className="nb-kind" title={kindHelp[r.Kind]}>{kindText[r.Kind]}</span> {r.Platform === "mds" ? <Link to={`/fabric/${enc(r.System)}`} title={`Switch ${r.System}`}>{sys(r, r.Platform)}</Link> : <ArrayLink name={r.System} platform={r.Platform} title={`Open ${sys(r, r.Platform)}`}>{sys(r, r.Platform)}</ArrayLink>}{r.ID ? <span title={r.ID}> · {resHref(r) ? <Link to={resHref(r)}>{idText(r.ID, r.Kind)}</Link> : idText(r.ID, r.Kind)}</span> : r.Kind === "pool" && resHref(r) ? <> · <Link to={resHref(r)}>pool</Link></> : ""}
        </h2>
        <span style={{ display: "inline-flex", gap: 8, alignItems: "center" }}>
          {r.Stress && <span className={`tag ${bad ? "crit" : "warn"}`} title={r.Stress.Unit === "ms" ? `Normal ${ms(r.Stress.Normal)}` : undefined}>{stressText(r)}</span>}
          {own}{next}
        </span>
      </div>
      {/* The "(92% busy)" aside repeats the pill beside the title. */}
      <p className="nb-verdict">{r.Stress?.Unit === "%" ? verdictText(r.Verdict).replace(/\s*\(\d+% busy\)/, "") : verdictText(r.Verdict)}</p>
      <div className="nb-cols">
        <div>
          <h3>{grew ? "Grew: the likely cause" : "Biggest users now"}<small>{num(r.Members)} {one}{r.Members === 1 ? " uses" : "s share"} it{pct ? "" : ` · ${iops(r.IOPS)} IOPS`}</small></h3>
          <table className="fixed nb-tbl">
            <colgroup><col style={{ width: "38%" }} /><col style={{ width: "22%" }} /><col style={{ width: "14%" }} /><col style={{ width: "13%" }} /><col style={{ width: "13%" }} /></colgroup>
            <thead><tr><th>{who}</th><th className="r" title={pct ? "The host's switch port use, last 15 minutes" : undefined}>{pct ? "Port use" : "IOPS"}</th><th className="r">Normal</th><th className="r">Share</th><th className="r">VMs</th></tr></thead>
            <tbody>
              {users.map((c) => (
                <tr key={c.ID}>
                  <td>{name(c)}</td>
                  <td className="r"><b>{load(c)}</b>{grew && <span className="nb-x warn"> {times(c.IOPS, c.IOPSNormal)}</span>}</td>
                  <td className="r muted">{loadNormal(c)}</td>
                  <td className="r">{(c.Share * 100).toFixed(0)}%</td>
                  <td className="r">{c.VMs != null ? num(c.VMs) : "–"}</td>
                </tr>
              ))}
              {!users.length && <tr><td colSpan={5} className="muted">No I/O numbers yet.</td></tr>}
            </tbody>
          </table>
        </div>
        <div>
          <h3>Slowed: who suffers<small>{r.VictimsTotal > r.Victims.length ? `worst ${r.Victims.length} of ${num(r.VictimsTotal)}` : r.VictimsTotal ? `${num(r.VictimsTotal)}` : "none"}</small></h3>
          <table className="fixed nb-tbl">
            <colgroup><col style={{ width: "40%" }} /><col style={{ width: "28%" }} /><col style={{ width: "18%" }} /><col style={{ width: "14%" }} /></colgroup>
            <thead><tr><th>{who}</th><th className="r" title={pct ? "Mean write latency of the host's VMs, last 15 minutes" : "Write latency, last 15 minutes"}>Write</th><th className="r">Normal</th><th className="r">VMs</th></tr></thead>
            <tbody>
              {victims.map((c) => (
                <tr key={c.ID}>
                  <td>{name(c)}</td>
                  <td className="r"><b className="crit">{ms(c.LatMs)}</b><span className="nb-x"> {times(c.LatMs, c.LatNormal)}</span></td>
                  <td className="r muted">{ms(c.LatNormal)}</td>
                  <td className="r">{c.VMs != null ? num(c.VMs) : "–"}</td>
                </tr>
              ))}
              {!r.Victims.length && <tr><td colSpan={4} className="muted">Nothing slower than normal yet.</td></tr>}
            </tbody>
          </table>
          {r.Victims.length > foldAt && (
            <button type="button" className="linkish nb-more" aria-expanded={all} onClick={() => setAll(!all)}>
              {all ? "Show fewer" : `Show ${r.Victims.length - foldAt} more`}
            </button>
          )}
        </div>
      </div>
      {r.Stress?.Note && <p className="note nb-foot">{r.Stress.Note}</p>}
    </section>
  );
}

/** One line per busy resource, so the whole list fits on the first screen; a click jumps to its card. */
function Summary({ rs, onJump }: { rs: Resource[]; onJump: () => void }) {
  const jump = (r: Resource) => { onJump(); setTimeout(() => document.getElementById(cardId(r))?.scrollIntoView({ behavior: smooth(), block: "start" }), 0); };
  return (
    <section className="pn nb-sum" aria-label="Busy resources">
      <table className="fixed">
        <colgroup><col style={{ width: "44%" }} /><col style={{ width: "16%" }} /><col style={{ width: "30%" }} /><col style={{ width: "10%" }} /></colgroup>
        <thead><tr><th>Busy resource</th><th>Load</th><th title="The member that grew the most, or the biggest user when none grew">Likely cause</th><th className="r" title="Members slower than normal">Slowed</th></tr></thead>
        <tbody>
          {rs.map((r) => {
            const cause = r.Greedy[0] ?? r.Top[0];
            return (
              <tr key={cardId(r)}>
                <td>
                  <div className="nb-res">
                    <span className="nb-kind" title={kindHelp[r.Kind]}>{kindText[r.Kind]}</span>
                    <button type="button" className="linkish nb-jump" title={`${sys(r, r.Platform)}${r.ID ? ` · ${r.ID}` : ""}: jump to its card`} onClick={() => jump(r)}>{sys(r, r.Platform)}{r.ID ? ` · ${idText(r.ID, r.Kind)}` : ""}</button>
                  </div>
                </td>
                <td>{r.Stress ? <span className={`tag ${r.Stress.Bad ? "crit" : "warn"}`} title={stressText(r)}>{stressText(r, true)}</span> : <span className="muted">–</span>}</td>
                <td>{cause ? <>{name(cause)} <span className={r.Greedy.length ? "nb-x warn" : "nb-x"}>{r.Greedy.length ? `grew ${times(cause.IOPS, cause.IOPSNormal)}` : "biggest user"}</span></> : <span className="muted">–</span>}</td>
                <td className="r">{r.VictimsTotal ? <b className="crit">{num(r.VictimsTotal)}</b> : <span className="muted">0</span>}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </section>
  );
}
