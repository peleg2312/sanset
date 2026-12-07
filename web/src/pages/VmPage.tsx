import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { arrayLabel, bytes, enc, issueText, latState, ms, platformName, refLink, type HopHealth, type Measure, type VMDetail, type VolumeHealth } from "../api";
import { Failed, Loading } from "../components/Status";
import { SanPath, devName, diskHealth, disksOf, pathProblems, type Disk, type PathMode, type Problem } from "../components/SanPath";
import { LatencyChart } from "../components/LatencyChart";
import { Diagnosis, causeLabel, useDiagnosis } from "../components/Diagnosis";
import { hopsQ, vmQ } from "../queries";
import "./vm.css";
import { PathChanges, usePathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";

const ranges = ["1h", "6h", "24h", "168h"];
const rangeLabel: Record<string, string> = { "1h": "1 hour", "6h": "6 hours", "24h": "24 hours", "168h": "7 days" };

// The VM page, top to bottom: who it is and its numbers at a glance, why it
// is slow (if it is), the SAN path, its disks, the latency chart, and the
// rest (HBAs, shared datastore, inventory findings) folded into tabs.
export function VmPage() {
  const { vc = "", name = "" } = useParams();
  const [sp, setSp] = useSearchParams();
  const q = useQuery(vmQ(vc, name));
  const hq = useQuery({ ...hopsQ(vc, name), refetchInterval: 60_000 });
  const dg = useDiagnosis(vc, name);
  const chg = usePathChanges(`vm:${vc}/${name}`);
  const paths = useMemo(() => q.data?.Paths ?? [], [q.data]);
  const disks = useMemo(() => disksOf(paths), [paths]);
  const swap = useSmoothSwap(`${sp.get("disk") ?? ""}|${sp.get("paths") ?? ""}`);
  const [copied, setCopied] = useState(false);
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const hops = hq.data;
  // Selected disk: ?disk=<naa>; default: every disk for a VM with several, else its only one.
  const want = sp.get("disk") ?? "";
  const selected = disks.some((x) => x.naa === want) ? want : disks.length === 1 ? disks[0].naa : "";
  const mode = (sp.get("paths") as PathMode) || "grouped";
  const range = sp.get("range") ?? "6h";
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    setSp(n, { replace: true });
  };
  const all = pathProblems(d, paths, disks, "", hops);
  const view = selected ? pathProblems(d, paths, disks, selected, hops) : all;
  const top = all.problems[0];
  const fc = paths.filter((p) => p.WWPN);
  const hbas = new Set(fc.map((p) => p.WWPN));
  const upHBAs = new Set(fc.filter((p) => p.HostSeesLUN && (p.Switch || p.FabricPolled === false)).map((p) => p.WWPN));
  const noSwitches = fc.length > 0 && fc.every((p) => !p.Switch && p.FabricPolled === false);
  const fabrics = [...new Set(fc.filter((p) => p.HostSeesLUN && p.Switch && p.Fabric).map((p) => p.Fabric))].sort();
  const verdict = dg.data?.Verdict;
  const slowCause = verdict?.State === "cause" && dg.data?.VM.Slow;
  const vmSt = latState(hops?.Write.Now, hops?.Write.Normal, hops?.SlowMs, hops?.SlowRatio);
  const pathBad = all.problems.find((p) => p.state === "crit" && (p.at.startsWith("hba:") || p.at.startsWith("zone:") || (p.at.startsWith("dev:") && p.text.includes("does not see"))));
  const status = slowCause ? { cls: "", text: `Slow: ${causeLabel(verdict!.Layer)}` }
    : vmSt === "crit" ? { cls: "", text: "Slow" }
      : pathBad ? { cls: "", text: (d.Issues ?? []).some((i) => i.Kind === "single_fabric") || fabrics.length === 1 ? "One fabric only" : "Path problem" }
        : all.problems.length ? { cls: "warn", text: `${all.problems.length} to look at` }
          : { cls: "ok", text: "Healthy" };
  const rdms = disks.filter((x) => x.via === "rdm");
  const ds = disks.find((x) => x.via === "datastore");
  const plats = [...new Set(disks.map((x) => x.platform))].map((p) => platformName[p]);
  // A path problem the diagnosis does not already lead with gets one line on top.
  const showCallout = top && top.state === "crit" && !(slowCause && (top.at.startsWith("group:") || top.at.startsWith("fe:") || top.at.startsWith("port:") || top.at === "host" || top.at.startsWith("dev:")));

  return (
    <>
      <header className="vmhead">
        <div className="vmtitle">
          <h1>{d.Name}</h1>
          <span className={`status ${status.cls}`}>{status.text}</span>
        </div>
        <div className="vmacts">
          {d.URL && <a className="btn xs" href={d.URL} rel="noreferrer">Open in vCenter</a>}
          <button className="btn xs" type="button" aria-live="polite" onClick={() => {
            navigator.clipboard?.writeText(pathReport(d, disks, all.problems)).then(() => { setCopied(true); setTimeout(() => setCopied(false), 1600); }, () => {});
          }}>{copied ? "Copied" : "Copy path report"}</button>
        </div>
        <p className="vmmeta">
          <Link to={`/vms?vc=${enc(vc)}`}>{vc}</Link>
          {d.Cluster && <><span aria-hidden="true">·</span><Link to={`/vms?vc=${enc(vc)}&cluster=${enc(d.Cluster)}`}>{d.Cluster}</Link></>}
          {d.Host && <><span aria-hidden="true">·</span><Link to={`/hosts/${enc(vc)}/${enc(d.Host)}`}>{d.Host}</Link></>}
          {d.Datastore && <><span aria-hidden="true">·</span>{ds ? <Link to={`/luns/${enc(ds.naa)}`}>{d.Datastore}</Link> : <span>{d.Datastore}</span>}{d.DatastoreSize > 0 && <span className="muted">{bytes(d.DatastoreSize)}</span>}</>}
        </p>
      </header>
      <StaleNote types={["aria", "unisphere", "powerflex", "mds"]} arrays={paths.map((p) => p.Array).filter(Boolean)}
        systems={paths.flatMap((p) => (p.PFSystem ? [p.PFSystem] : []))} switches={paths.map((p) => p.Switch).filter(Boolean)} />

      <div className="vstats" aria-label="At a glance">
        <Stat label="Write latency" m={hops?.Write} hops={hops} />
        <Stat label="Read latency" m={hops?.Read ?? (hops ? { Now: hops.ReadNow, Normal: null } : undefined)} hops={hops} />
        <div className="vstat"><small>IOPS</small><b>{hops?.IOPSNow != null ? Math.round(hops.IOPSNow).toLocaleString("en-US") : "–"}</b><span>last 15 minutes</span></div>
        <a className="vstat" href="#disks-h">
          <small>Storage</small><b className={plats.length > 1 ? "two" : undefined}>{plats.join(" + ") || "–"}</b>
          <span>{ds ? "datastore" : "no datastore"}{rdms.length ? ` + ${rdms.length} RDM${rdms.length > 1 ? "s" : ""}` : ""}</span>
        </a>
        <div className={`vstat${pathBad && hbas.size ? " crit" : ""}`}>
          <small>Paths</small>
          {hbas.size ? <><b>{upHBAs.size} of {hbas.size} HBAs</b><span>{noSwitches ? "switches not polled" : fabrics.length === 2 ? "fabric A + B" : fabrics.length === 1 ? `fabric ${fabrics[0]} only` : "no fabric"}{disks.some((x) => x.ip) ? ", SDC over IP" : ""}</span></>
            : <><b>{disks.some((x) => x.ip) ? "SDC over IP" : "none"}</b><span>{disks.some((x) => x.ip) ? "PowerFlex, no FC HBA" : "no path in inventory"}</span></>}
        </div>
      </div>

      {showCallout && (
        <section className="callout crit slim" aria-label="Fix first">
          <p><b>Fix first:</b> {headline(top!)}. {shortWhy(top!, d.Host)}</p>
          {top!.link && <Link className="btn sm" to={top!.link.to === "/hosts" ? `/hosts/${enc(vc)}/${enc(d.Host)}` : top!.link.to}>{top!.link.label}</Link>}
        </section>
      )}

      <Diagnosis vc={vc} name={name} />

      <section className="pn vmp" aria-labelledby="path-h">
        <div className="ph">
          <h2 id="path-h">SAN path</h2>
          <div className="tools">
            <DiskPicker disks={disks} selected={selected} hops={hops} onSelect={(n) => set("disk", n)} />
            {hbas.size > 2 && (
              <select className="sel sm" aria-label="Paths" value={mode} onChange={(e) => set("paths", e.target.value === "grouped" ? "" : e.target.value)}>
                <option value="grouped">Paths grouped</option>
                <option value="all">Every path</option>
                <option value="problems">Problems only</option>
              </select>
            )}
          </div>
        </div>
        {hq.isError && <p className="note pad">Hop health needs the metrics store; showing the topology only.</p>}
        <div ref={swap} className="vmp-swap">
        <SanPath vm={d} paths={paths} disks={disks} selected={selected} hops={hops} mode={mode} problems={view.problems} onSelect={(n) => set("disk", n)} />
        {view.problems.length > 0 && (
          <ol className="probs p3" aria-label="Problems on this path">
            {view.problems.map((p) => (
              <li key={p.n}>
                <span className={`pnum ${p.state}`}>{p.n}</span>
                <span><b>{p.title}</b> {p.text}</span>
                {p.link ? <Link className="lnk" to={p.link.to === "/hosts" ? `/hosts/${enc(vc)}/${enc(d.Host)}` : p.link.to}>{p.link.label}</Link> : <span />}
              </li>
            ))}
          </ol>
        )}
        </div>
      </section>

      <DiskTable disks={disks} selected={selected} hops={hops} onSelect={(n) => set("disk", n)} />

      <section className="pn vmp" aria-labelledby="lat-h">
        <div className="ph">
          <h2 id="lat-h">Latency</h2>
          <div className="seg sm" role="group" aria-label="Range">
            {ranges.map((r) => <button key={r} type="button" aria-pressed={range === r} onClick={() => set("range", r === "6h" ? "" : r)}>{rangeLabel[r]}</button>)}
          </div>
        </div>
        <div className="pb"><LatencyChart vc={vc} name={name} range={range} marks={chg.data?.Rows ?? undefined} /></div>
      </section>

      <PathChanges related={`vm:${vc}/${name}`} what="this VM's storage path" />

      <More d={d} disks={disks} />
    </>
  );
}

/**
 * Smooth swap: when key changes (another disk, another path mode), the box
 * eases from its old height to its new one and fades in. No remount, so the
 * SVG does not replay its entry animation.
 */
function useSmoothSwap(key: string) {
  const ref = useRef<HTMLDivElement | null>(null);
  // The box's height, kept by a ResizeObserver so that a render does not force a layout to read it
  // (the page renders several times as its queries land; reading offsetHeight each time cost ~150 ms on a 132-path VM).
  const h = useRef(0);
  const last = useRef(key);
  const attach = useCallback((el: HTMLDivElement | null) => {
    ref.current = el;
    if (!el) return;
    const ro = new ResizeObserver(([e]) => { h.current = e.borderBoxSize?.[0]?.blockSize ?? el.offsetHeight; });
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || last.current === key) return;
    last.current = key;
    const from = h.current;
    if (!from || matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    const to = el.offsetHeight;
    el.animate(
      [{ height: `${from}px`, opacity: 0.35 }, { height: `${to}px`, opacity: 1 }],
      { duration: 240, easing: "cubic-bezier(.2,.7,.2,1)" },
    );
  }, [key]);
  return attach;
}

/** One number at the top: now, and how it compares with its 4-week normal. */
function Stat({ label, m, hops }: { label: string; m?: Measure; hops?: HopHealth }) {
  const st = latState(m?.Now, m?.Normal, hops?.SlowMs, hops?.SlowRatio);
  const x = m?.Now != null && m.Normal ? m.Now / m.Normal : null;
  return (
    <div className={`vstat ${st === "crit" ? "crit" : st === "warn" ? "warn" : ""}`}>
      <small>{label}</small>
      <b>{ms(m?.Now)}</b>
      <span>{m?.Normal != null ? `normal ${ms(m.Normal)}${x != null && x >= 1.5 ? `, ${x >= 10 ? Math.round(x) : x.toFixed(1)}×` : ""}` : hops ? "no normal yet" : "needs metrics"}</span>
    </div>
  );
}

function headline(p: Problem): string {
  if (p.at.startsWith("hba:")) return `${p.title} is not logged in`;
  if (p.at.startsWith("zone:")) return `${p.title} is in no zone`;
  if (p.at.startsWith("dev:")) return `the host does not see ${p.title.replace(/^Device /, "")}`;
  if (p.at.startsWith("group:")) return `storage group ${p.title} is slow`;
  if (p.at.startsWith("port:")) return `${p.title} has errors`;
  return p.title;
}

function shortWhy(p: Problem, host: string): string {
  if (p.at.startsWith("hba:")) return `${host} has no fabric redundancy for this VM until it is back.`;
  if (p.at.startsWith("zone:")) return "Zone it with the array ports of its fabric.";
  if (p.at.startsWith("dev:")) return "Check masking on the array and rescan the host.";
  return p.text;
}

function DiskPicker({ disks, selected, hops, onSelect }: { disks: Disk[]; selected: string; hops?: HopHealth; onSelect: (n: string) => void }) {
  if (disks.length <= 1) return null;
  const flag = (x: Disk) => {
    if (x.seen < x.paths) return "problem";
    const h = diskHealth(x, hops);
    const s = latState(h?.Now, h?.Normal, hops?.SlowMs, hops?.SlowRatio);
    return s === "crit" ? "slow" : "";
  };
  const vols = new Map((hops?.Volumes ?? []).map((v) => [v.NAA, v]));
  const label = (x: Disk) => `${x.via === "rdm" ? "RDM" : "Datastore"} in ${storageOf(x, vols)[0]}`;
  if (disks.length <= 3) {
    return (
      <div className="seg sm" role="group" aria-label="Disk">
        <button type="button" aria-pressed={!selected} onClick={() => onSelect("")}>All {disks.length} disks</button>
        {disks.map((x) => (
          <button key={x.naa} type="button" aria-pressed={selected === x.naa} onClick={() => onSelect(x.naa)}>
            {flag(x) && <span className="dot crit" aria-label={flag(x)} />}{label(x)}
          </button>
        ))}
      </div>
    );
  }
  // Many disks: one select, devices grouped by where they live, problems marked.
  const byG = new Map<string, Disk[]>();
  for (const x of disks) {
    const k = x.via === "datastore" ? "Datastore"
      : x.platform === "powerflex" ? `RDMs on PowerFlex ${x.pfSystem}`
        : x.platform === "netapp" ? "RDMs on NetApp"
          : `RDMs in ${x.group || "no storage group"}${x.array ? ` (${arrayLabel(x.array)})` : ""}`;
    byG.set(k, [...(byG.get(k) ?? []), x]);
  }
  return (
    <select className="sel sm" aria-label="Disk" value={selected} onChange={(e) => onSelect(e.target.value)}>
      <option value="">All {disks.length} disks</option>
      {[...byG.entries()].map(([k, xs]) => (
        <optgroup key={k} label={k}>
          {xs.map((x) => <option key={x.naa} value={x.naa}>{`${devName(x)}${flag(x) ? `  (${flag(x)})` : ""}`}</option>)}
        </optgroup>
      ))}
    </select>
  );
}

/** A disk's storage group by name (PowerMax storage group, ONTAP volume, PowerFlex pool), then where it is. */
function storageOf(x: Disk, vols: Map<string, VolumeHealth>): [string, string] {
  if (x.platform === "powerflex") return [x.pfPool || "pool not known", `PowerFlex ${x.pfSystem}`];
  if (x.platform === "netapp") {
    const v = vols.get(x.naa);
    if (!v?.System) return ["not known", "NetApp, Harvest has no labels for it"];
    const [svm, vol] = v.Pool.split("/");
    return [vol, `NetApp ${v.System}, SVM ${svm}`];
  }
  if (x.platform === "powermax") return [x.group || "no storage group", `PowerMax ${arrayLabel(x.array).replace(/^PMAX /, "")}`];
  return ["not known", "not in Unisphere, PowerFlex or Harvest"];
}

function DiskTable({ disks, selected, hops, onSelect }: { disks: Disk[]; selected: string; hops?: HopHealth; onSelect: (n: string) => void }) {
  const [more, setMore] = useState(false);
  const [filter, setFilter] = useState("");
  const vols = new Map((hops?.Volumes ?? []).map((v) => [v.NAA, v]));
  const rank = (x: Disk) => {
    if (x.seen < x.paths) return 0;
    const h = diskHealth(x, hops);
    return ["crit", "warn", "ok", "none"].indexOf(latState(h?.Now, h?.Normal, hops?.SlowMs, hops?.SlowRatio)) + 1;
  };
  const sorted = [...disks].sort((a, b) => rank(a) - rank(b) || (a.via === b.via ? 0 : a.via === "datastore" ? -1 : 1) || devName(a).localeCompare(devName(b)));
  const f = filter.trim().toLowerCase();
  const list = f ? sorted.filter((x) => `${devName(x)} ${x.naa} ${x.group} ${x.pfPool} ${storageOf(x, vols).join(" ")}`.toLowerCase().includes(f)) : sorted;
  const shown = more || f ? list : list.slice(0, 6);
  const plats = new Set(disks.map((x) => x.platform));
  const one = plats.size === 1 ? [...plats][0] : "";
  const groupHead = one === "netapp" ? "NetApp volume" : one === "powerflex" ? "PowerFlex pool" : one === "powermax" ? "Storage group" : "Storage group or pool";
  const lat = (v: number | null | undefined, st: string) => <span className={st === "crit" ? "crit" : st === "warn" ? "warn" : undefined}>{ms(v)}</span>;
  return (
    <section className="pn vmp" aria-labelledby="disks-h">
      <div className="ph">
        <h2 id="disks-h">Disks <small className="count">{disks.length}</small></h2>
        {disks.length > 6 && <input className="inp sm" placeholder="Filter disks" aria-label="Filter disks" value={filter} onChange={(e) => setFilter(e.target.value)} />}
      </div>
      <div className="scroll">
        <table className="disklist">
          <thead><tr><th>Disk</th><th>{groupHead}</th><th className="n">Write</th><th className="n">Read</th><th className="n">Paths</th>{disks.length > 1 && <th />}</tr></thead>
          <tbody>
            {shown.map((x) => {
              const h = diskHealth(x, hops);
              const st = latState(h?.Now, h?.Normal, hops?.SlowMs, hops?.SlowRatio);
              const [where, sub] = storageOf(x, vols);
              const blind = x.seen < x.paths;
              const name = x.platform === "netapp" ? vols.get(x.naa)?.Name || devName(x) : devName(x);
              return (
                <tr key={x.naa} aria-selected={disks.length > 1 && selected === x.naa} className={blind ? "hot" : undefined}>
                  <td><Link className="mono" to={`/luns/${enc(x.naa)}`} title={x.naa}>{name}</Link><span className="sub">{x.via === "rdm" ? "RDM" : "Datastore"}</span></td>
                  <td><b className="sg">{where}</b><span className="sub">{sub}</span></td>
                  <td className="n" title={h ? `${h.label}, normal ${ms(h.Normal)}` : undefined}>{lat(h?.Now, st)}</td>
                  <td className="n">{ms(h?.Read)}</td>
                  <td className={`n${blind ? " crit" : ""}`}>{x.ip ? (x.seen ? "SDC" : <>SDC<span className="sub">not seen</span></>) : `${x.seen} of ${x.paths}`}{!x.ip && x.fabrics.length === 1 && <span className="sub warn">{x.fabrics[0]} only</span>}</td>
                  {disks.length > 1 && <td className="n"><button className="lnk" type="button" aria-pressed={selected === x.naa} onClick={() => onSelect(selected === x.naa ? "" : x.naa)}>{selected === x.naa ? "Show all" : "Draw path"}</button></td>}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <p className="note dfoot">
        <span>Last 15 minutes, {[plats.has("powermax") && "per storage group", (plats.has("netapp") || plats.has("powerflex")) && `per ${plats.has("netapp") ? "LUN" : "volume"}`].filter(Boolean).join(", ") || "per disk"}.</span>
        {!f && list.length > 6 && <button className="linkish" type="button" aria-expanded={more} onClick={() => setMore(!more)}>{more ? "Show fewer" : `Show all ${list.length}`}</button>}
      </p>
    </section>
  );
}

/** The rest, one tab at a time: HBAs, the shared datastore, inventory findings. */
function More({ d, disks }: { d: VMDetail; disks: Disk[] }) {
  const paths = (d.Paths ?? []).filter((p) => p.WWPN);
  const hbas = [...new Set(paths.map((p) => p.WWPN))];
  const shared = d.SharedDatastoreVMs ?? [];
  const issues = d.Issues ?? [];
  const tabs = [
    { k: "hbas", label: "HBAs", n: hbas.length, show: hbas.length > 0 },
    { k: "shared", label: "Shared datastore", n: shared.length, show: !!d.Datastore },
    { k: "issues", label: "Inventory findings", n: issues.length, show: issues.length > 0 },
  ].filter((t) => t.show);
  const [tab, setTab] = useState(issues.length ? "issues" : tabs[0]?.k ?? "");
  if (!tabs.length) return null;
  const cur = tabs.some((t) => t.k === tab) ? tab : tabs[0].k;
  return (
    <section className="pn" aria-label="More about this VM">
      <div className="tabs pad" role="tablist">
        {tabs.map((t) => <button key={t.k} role="tab" type="button" aria-selected={cur === t.k} onClick={() => setTab(t.k)}>{t.label}<small>{t.n}</small></button>)}
      </div>
      {cur === "hbas" && (
        <div className="scroll">
          <table>
            <thead><tr><th>HBA</th><th>Fabric</th><th>Interconnect and switch port</th><th className="n">Array ports</th><th className="n">Disks seen</th></tr></thead>
            <tbody>
              {hbas.map((w) => {
                const ps = paths.filter((p) => p.WWPN === w);
                const p = ps.find((x) => x.Switch) ?? ps[0];
                const seen = ps.filter((x) => x.HostSeesLUN).length;
                const t = new Set(ps.flatMap((x) => (x.Targets ?? []).map((y) => y.WWPN)));
                return (
                  <tr key={w} className={!p.Switch || seen < ps.length ? "hot" : undefined}>
                    <td className="mono">{w}</td>
                    <td>{p.Fabric || p.FISide || "?"}</td>
                    <td>{p.UCSDomain ? `${p.UCSDomain} FI-${p.FISide}` : p.FI || "?"}<span className="sub">{p.Switch ? `${p.Switch} ${p.SwitchPort}` : "not logged in"}</span></td>
                    <td className="n">{t.size || (p.Switch ? "no zone" : "–")}</td>
                    <td className={`n${seen < ps.length ? " crit" : ""}`}>{seen} of {ps.length}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {cur === "shared" && (
        <div className="pb shared">
          <p><b>{d.Datastore}</b>{d.DatastoreCluster ? ` in ${d.DatastoreCluster}` : ""}{d.DatastoreSize ? `, ${bytes(d.DatastoreSize)}` : ""}. {shared.length === 0 ? "No other VM uses it." : `${shared.length} other VM${shared.length > 1 ? "s" : ""} use it:`}</p>
          {shared.length > 0 && (
            <div>
              {shared.slice(0, 40).map((r) => <Link key={r} className="chip" to={refLink("vm", r)}>{r.split("/")[1]}</Link>)}
              {shared.length > 40 && <span className="note"> and {shared.length - 40} more</span>}
            </div>
          )}
          {disks.some((x) => x.via === "rdm") && <p className="note">RDMs are this VM's own (or its cluster partners'); they are in the disk list.</p>}
        </div>
      )}
      {cur === "issues" && (
        <table><tbody>
          {issues.map((i, n) => <tr key={n}><td><span className="tag crit">{issueText[i.Kind] ?? i.Kind}</span></td><td>{i.Detail}</td></tr>)}
        </tbody></table>
      )}
    </section>
  );
}

function pathReport(d: VMDetail, disks: Disk[], problems: Problem[]): string {
  const lines = [`SAN path report: ${d.VC}/${d.Name}`, `Host ${d.Host} (cluster ${d.Cluster}), datastore ${d.Datastore}`, ""];
  for (const p of d.Paths ?? []) {
    if (!p.WWPN) {
      lines.push(`${p.NAA} (${p.Via}, PowerFlex ${p.PFSystem} volume ${p.PFVolume}) over IP by the SDC${p.HostSeesLUN ? "" : ", HOST DOES NOT SEE IT"}`);
      continue;
    }
    lines.push(`${p.NAA} (${p.Via}${p.Device ? `, device ${p.Device}` : ""}${p.Array ? ` on ${p.Array}` : p.Platform === "netapp" ? " on NetApp" : ""}) via HBA ${p.WWPN}, fabric ${p.Fabric || "?"}, ${p.Switch ? `${p.Switch} ${p.SwitchPort}` : "not logged in"}${(p.Targets ?? []).length ? `, ${(p.Targets ?? []).length} array ports` : ""}${p.HostSeesLUN ? "" : ", HOST DOES NOT SEE IT"}`);
  }
  lines.push("", `${disks.length} disks. Problems:`);
  for (const p of problems) lines.push(`${p.n}. ${p.state === "crit" ? "Critical" : "Warning"}: ${p.title} ${p.text}`);
  if (problems.length === 0) lines.push("none");
  return lines.join("\n");
}
