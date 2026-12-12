import { RangePicker, useChartRange } from "../components/RangePicker";
import { WhoIsHurting } from "../components/Analysis";
import { InvestigateButton } from "../components/InvestigateButton";
import { CopyTicket } from "../components/CopyTicket";
import { smooth } from "../base";
import { useCallback, useDeferredValue, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, bps, iops, kilo, mbPerSec, num, type MaxKind, splitText, type VMStat, hitLink, qs, type Hit, arrayLabel, arrayLink, bytes, copyText, enc, issueText, latState, ms, platformName, refLink, refName, type HopHealth, type VMDetail, type VolumeHealth, portLink, aluaLine, shortNAA } from "../api";
import { Failed } from "../components/Status";
import { PathIOCard } from "../components/PathIO";
import { VDisks } from "../components/VDisks";
import { PathObjects, SanPath, devName, diskHealth, disksOf, pathProblems, type Disk, type PathMode, type Problem } from "../components/SanPath";
import { VmDiskChart } from "../components/VmDiskChart";
import { LatencyBudget } from "../components/LatencyBudget";
import { VmLoadFor } from "../components/VmLoad";
import { Diagnosis, causeLabel, useDiagnosis, type PathRisk } from "../components/Diagnosis";
import { hopsQ, vmQ } from "../queries";
import "./vm.css";
import { AsOfButton, TimeMachinePage, useAsOf } from "../components/TimeMachine";
import { devNoun, dsLabel, homeDisk, isNamespace } from "../vmds";
import { PathChanges, historyStart, usePathChanges } from "../components/ChangeList";
import { StaleNote } from "../components/Stale";
import { DegradedNote } from "../components/Degraded";
import { PathStrip } from "../components/Answer";
import { TargetPorts } from "../components/TargetPorts";
import { PathLatencyBlock } from "../components/PathLatency";
import { VmRises } from "../components/VmRises";
import { VmAnswer, slowLimit, vmStops } from "./VmAnswer";
import { shortCause } from "../plain";
import { has, usePresent } from "../components/present";
import { TeamNotes, notesQuery } from "../components/TeamNotes";
import { LiveChecks, type LiveItem } from "../components/LiveCheck";
import type { Diagnosis as DiagnosisData, DiagItem } from "../api";
import { objLink } from "../api";
import { maxAdds, maxShort, maxWhat } from "../format";
import { Crumbs } from "../components/Crumbs";
import type { PFDiskLimit, PFLimits } from "../api";


// The VM page, top to bottom: who it is and its numbers at a glance, why it
// is slow (if it is), the latency chart, the SAN path with its disks as a tab beside it, and the
// rest (HBAs, shared datastore, inventory findings) folded into tabs.
export function VmPage() {
  // ?at=: the VM as it was then (time machine, docs/time-machine.md).
  const at = useAsOf();
  const { vc = "", name = "" } = useParams();
  if (at) return <TimeMachinePage kind="vm" objKey={`${vc}/${name}`} name={name} />;
  return <VmPageNow />;
}

function VmPageNow() {
  const { vc = "", name = "" } = useParams();
  const [sp, setSp] = useSearchParams();
  const q = useQuery(vmQ(vc, name));
  const hq = useQuery({ ...hopsQ(vc, name), refetchInterval: 60_000 });
  // VM names repeat across vCenters (a DR copy, a clone): the header search opens the first, so say there are others.
  const twinQ = useQuery({ queryKey: ["search", "twins", name], queryFn: ({ signal }) => api<{ Hits: Hit[] | null }>(`/api/search${qs({ q: name, limit: 12 })}`, signal), staleTime: 300_000, retry: false });
  const twins = (twinQ.data?.Hits ?? []).filter((h) => h.Kind === "vm" && h.Name === name && h.Ref !== `${vc}/${name}`);
  const noAria = !has(usePresent(), ["Aria"]);
  const dg = useDiagnosis(vc, name);
  const chg = usePathChanges(`vm:${vc}/${name}`);
  // The page renders from deferred copies of the VM and its hop health: when either lands, React draws the
  // (large) page in an interruptible background render that yields to input every few ms, instead of one
  // blocking task (~200 ms of script at 4x CPU on a 33-disk VM). Clicks during the load stay responsive.
  const vm = useDeferredValue(q.data);
  const hopsNow = useDeferredValue(hq.data);
  const paths = useMemo(() => vm?.Paths ?? [], [vm]);
  const disks = useMemo(() => disksOf(paths), [paths]);
  const swap = useSmoothSwap(`${sp.get("disk") ?? ""}|${sp.get("paths") ?? ""}`);
  const [copied, setCopied] = useState(false);
  const [lview, setLview] = useState<"time" | "layers">("time");
  // Every hook before the early returns below (a hook after them broke the page on load, React #310).
  const [range, setRange] = useChartRange();
  if (q.isError) return <Failed error={q.error} />;
  if (!vm) return <VmSkeleton vc={vc} name={name} />;
  const d = vm;
  const hops = hopsNow;
  // Selected disk: ?disk=<naa>; default: every disk for a VM with several, else its only one.
  const want = sp.get("disk") ?? "";
  const selected = disks.some((x) => x.naa === want) ? want : disks.length === 1 ? disks[0].naa : "";
  const mode = (sp.get("paths") as PathMode) || "grouped";
  const setMany = (kv: Record<string, string>) => setSp((prev) => {
    const n = new URLSearchParams(prev);
    for (const [k, v] of Object.entries(kv)) {
      if (v) n.set(k, v);
      else n.delete(k);
    }
    return n;
  }, { replace: true });
  const set = (k: string, v: string) => setMany({ [k]: v });
  const all = pathProblems(d, paths, disks, "", hops);
  const view = selected ? pathProblems(d, paths, disks, selected, hops) : all;
  const top = all.problems[0];
  const fc = paths.filter((p) => p.WWPN);
  const hbas = new Set(fc.map((p) => p.WWPN));
  const upHBAs = new Set(fc.filter((p) => p.HostSeesLUN && (p.Switch || p.FabricPolled === false) && !((p.Targets ?? []).length === 0 && (p.Unmasked ?? []).length > 0)).map((p) => p.WWPN));
  // HBAs seen on no switch while a switch is unread (or no switch is polled): their login is not known.
  const unknownHBAs = new Set(fc.filter((p) => !p.Switch && p.FabricPolled === false).map((p) => p.WWPN)).size;
  const noSwitches = fc.length > 0 && fc.every((p) => !p.Switch && p.FabricPolled === false);
  const fabrics = [...new Set(fc.filter((p) => p.HostSeesLUN && p.Switch && p.Fabric).map((p) => p.Fabric))].sort();
  const verdict = dg.data?.Verdict;
  const slowCause = verdict?.State === "cause" && dg.data?.VM.Slow;
  const vmSt = latState(hops?.Write.Now, hops?.Write.Normal, hops?.SlowMs, hops?.SlowRatio);
  const pathBad = all.problems.find((p) => p.state === "crit" && (p.at.startsWith("hba:") || p.at.startsWith("zone:") || p.at.startsWith("pg:") || (p.at.startsWith("dev:") && p.text.includes("does not see"))));
  const checking = hq.isPending || dg.isPending;
  const status = checking ? { cls: "pending", text: "Checking…" }
    : slowCause ? { cls: "", text: `Slow: ${shortCause(verdict!.Case) ?? causeLabel(verdict!.Layer)}` }
    : vmSt === "crit" ? { cls: "", text: "Slow" }
      : pathBad ? { cls: dg.data && !dg.data.VM.Slow ? "warn" : "", text: (d.Issues ?? []).some((i) => i.Kind === "single_fabric") || fabrics.length === 1 && unknownHBAs === 0 ? "One fabric only" : "Path problem" }
        : all.problems.length ? { cls: "warn", text: `${all.problems.length} to look at` }
          // No Aria latency (VM not in Aria, renamed, its vCenter not mapped): never "Healthy".
          : hops?.Write.Now == null && hops?.Read?.Now == null ? { cls: "pending", text: noAria ? "No latency: no Aria" : "No latency yet" }
          // Its array's numbers are old (Unisphere not answering): "?", never "Healthy" on them.
          : dg.data?.Stale?.length ? { cls: "pending", text: "? Array numbers old" }
          : { cls: "ok", text: "Healthy" };
  // The home datastore's own device (a VM on several datastores has several datastore disks).
  const ds = homeDisk(d, disks);
  const plats = [...new Set(disks.map((x) => x.platform))].map((p) => platformName[p]);
  // A path problem the diagnosis does not already lead with: on a slow VM one line on top,
  // on a VM that is not slow inside the diagnosis box (one message, one tone). Nothing while the diagnosis loads.
  const critTop = top && top.state === "crit" && !(slowCause && (top.at.startsWith("group:") || top.at.startsWith("fe:") || top.at.startsWith("port:") || top.at === "host" || top.at.startsWith("dev:")));
  const topLink = top?.link ? { to: top.link.to === "/hosts" ? `/hosts/${enc(vc)}/${enc(d.Host)}` : top.link.to, label: top.link.label } : undefined;
  // Changes on its path in the last 24 hours: a non-expert's first question after "since when".
  const recent = (chg.data?.Rows ?? []).filter((r) => Date.parse(r.At) > Date.now() - 864e5);
  const risk: PathRisk | undefined = critTop && dg.isSuccess && !dg.data.VM.Slow ? { title: shortWWN(cap(headline(top!))), text: shortWhy(top!, d.Host), link: topLink } : undefined;

  // The specialist detail, one tab at a time (?tab=). Old links (?view=disks, ?more=hbas) still land on their tab.
  const tabList = [
    { k: "why", label: verdict?.State === "cause" || dg.data?.VM.Slow ? "Why it is slow" : "Step by step", show: true },
    { k: "path", label: "Full SAN path", show: true },
    { k: "disks", label: "Disks", n: disks.length, show: disks.length > 0 },
    { k: "hbas", label: "HBAs", n: hbas.size, show: hbas.size > 0 },
    { k: "changes", label: "What changed", n: recent.length || undefined, show: true },
    { k: "shared", label: "Shared datastore", n: (d.SharedDatastoreVMs ?? []).length, show: !!d.Datastore },
    { k: "issues", label: "Findings", n: (d.Issues ?? []).length, show: (d.Issues ?? []).length > 0 },
  ].filter((t) => t.show);
  const legacy = sp.get("view") === "disks" ? "disks" : sp.get("more") ?? "";
  const wantTab = sp.get("tab") ?? legacy;
  const defTab = slowCause || dg.data?.VM.Slow || !(pathBad || all.problems.length) ? "why" : "path";
  const tab = tabList.some((t) => t.k === wantTab) ? wantTab : defTab;
  const openTab = (k: string) => {
    setMany({ tab: k === defTab ? "" : k, view: "", more: "" });
    requestAnimationFrame(() => document.getElementById("vm-detail")?.scrollIntoView({ behavior: smooth(), block: "start" }));
  };
  const diskHead = <h2 id="disks-h">Disks<span className="count">{disks.length}</span></h2>;

  return (
    <>
      <Crumbs steps={[{ label: "Hosts and VMs", to: "/vms" }, { label: vc, to: objLink("vcenter", { name: vc }), title: "vCenter" }, ...(d.Cluster ? [{ label: d.Cluster, to: objLink("vm-cluster", { vc, cluster: d.Cluster }), title: "Cluster" }] : []), { label: d.Name }]} />
      <header className="vmhead">
        <div className="vmtitle">
          <h1>{d.Name}</h1>
          <span className={`status ${status.cls}`}>{status.text}</span>
        </div>
        <div className="vmacts">
          {d.URL && <a className="btn xs" href={d.URL} rel="noreferrer" title={`Opens the vSphere Client: search for ${d.Name}`}>Open in vCenter</a>}
          <button className="btn xs" type="button" aria-live="polite" onClick={() => {
            copyText(pathReport(d, disks, all.problems)).then((ok) => { if (ok) { setCopied(true); setTimeout(() => setCopied(false), 1600); } });
          }}>{copied ? "Copied" : "Copy report"}</button>
          <InvestigateButton req={{ Kind: "vm", Name: d.Name, VC: vc }} label="Investigate" />
          <CopyTicket kind="vm" id={`${vc}/${d.Name}`} />
          <AsOfButton />
        </div>
        {/* Where the VM lives, as labelled fields (Gilad, Dec 12: the plain run-on string "can look better"). */}
        <dl className="vmmeta vmkv">
          <div><dt>vCenter</dt><dd><Link to={objLink("vcenter", { name: vc })}>{vc}</Link></dd></div>
          {d.Cluster && <div><dt>Cluster</dt><dd><Link to={objLink("vm-cluster", { vc, cluster: d.Cluster })}>{d.Cluster}</Link></dd></div>}
          {d.Host && <div><dt>Host</dt><dd><Link to={`/hosts/${enc(vc)}/${enc(d.Host)}`}>{d.Host}</Link></dd></div>}
          {d.Datastore && <div><dt>Datastore</dt><dd><Link to={objLink("datastore", { vc, name: d.Datastore })} title="Open the datastore">{d.Datastore}</Link>{ds && <Link className="vmkv-x" to={`/luns/${enc(ds.naa)}`} title={`Open its ${devNoun(ds)}`}>{devNoun(ds)}</Link>}{d.DatastoreSize > 0 && <span className="vmkv-x">{bytes(d.DatastoreSize)}</span>}</dd></div>}
          {twins.length > 0 && <div className="vm-twins"><dt>Same name</dt><dd>{twins.map((h, i) => <span key={h.Ref}>{i ? ", " : ""}<Link to={hitLink(h)}>{h.Where || h.Ref.split("/")[0]}</Link></span>)}: is this the right VM?</dd></div>}
        </dl>
      </header>
      <StaleNote types={["aria", "unisphere", "powerflex", "mds"]} arrays={paths.map((p) => p.Array).filter(Boolean)}
        systems={paths.flatMap((p) => (p.PFSystem ? [p.PFSystem] : []))} switches={paths.map((p) => p.Switch).filter(Boolean)} vcs={[vc]} />
      <DegradedNote d={d.HostDegraded} host={d.Host ? { vc, name: d.Host } : undefined} counts={d.PathCounts} />

      <VmAnswer d={d} dg={dg.data} dgPending={dg.isPending} hops={hops} hopsPending={hq.isPending} noAria={noAria}
        vmSt={vmSt} top={critTop ? top : undefined} topLink={topLink} disks={disks} hbas={hbas.size} upHBAs={upHBAs.size} unknownHBAs={unknownHBAs} fabrics={fabrics}
        noSwitches={noSwitches} pathBad={!!pathBad} recent={recent} chgPending={chg.isPending} chgFrom={historyStart(chg.data?.From, 864e5)} issues={(d.Issues ?? []).length} problems={all.problems.filter((p) => !(p.at.startsWith("group:") || p.at.startsWith("fe:") || p.at === "host")).length} open={openTab} />

      <PathStrip stops={vmStops(d, vc, disks, plats, fabrics, hbas.size, upHBAs.size, fc, dg.data, vmSt, hq.isPending || dg.isPending, () => openTab("path"),
        (a, g) => hq.data?.Groups?.find((x) => x.Array === a && x.Name === g)?.Devices)} />
      <TargetPorts ports={hops?.TargetPorts} notes={hops?.PortNotes} />
      <PathLatencyBlock vm={`${vc}/${name}`} vmMs={hops?.Write.Now} slowMs={slowLimit(hops)} names={disks.map((x) => ({ naa: x.naa, name: x.na?.LUN || devName(x), array: x.array || (x.na ? `NetApp ${x.na.Cluster}` : "") }))} />

      {/* Load: IOPS, MB/s and latency now, read and write. */}
      <VmLoadFor vc={vc} name={name} hops={hops} />
      {/* What changed: when it began and what rose with it. */}
      <VmRises vc={vc} name={name} range={range} />

      {/* Since when: the chart, with its usual range shaded, before any detail. */}
      <section className="pn vmp" aria-labelledby="lat-h">
        <div className="ph">
          <div className="seg sm vmp-lview" role="group" aria-label="View">
            <button type="button" aria-pressed={lview === "time"} onClick={() => setLview("time")}><h2 id="lat-h" style={{ display: "inline", font: "inherit" }}>How fast its disks answer</h2></button>
            <button type="button" aria-pressed={lview === "layers"} onClick={() => setLview("layers")}>Where the latency comes from</button>
          </div>
          <RangePicker value={range} onChange={setRange} />
        </div>
        {lview === "time"
          ? <div className="pb"><VmDiskChart vc={vc} name={name} range={range} marks={chg.data?.Rows ?? undefined} normal={hops?.Write.Normal} slowAt={slowLimit(hops)} /></div>
          : <div className="vmp-budget">{/* Where the latency comes from over the same range (latency budget, docs/latency-budget.md). */}<LatencyBudget vc={vc} name={name} range={range} /></div>}
      </section>

      <section className="vm-detail" id="vm-detail" aria-labelledby="vm-detail-h">
        <div className="vmd-head">
          <h2 id="vm-detail-h">Details for specialists</h2>
          <div className="tabs vmp-tabs" role="tablist" aria-label="Details" onKeyDown={tabKeys(tabList.map((t) => t.k), tab, openTab, (k) => `vt-${k}`)}>
            {tabList.map((t) => (
              <button key={t.k} id={`vt-${t.k}`} role="tab" type="button" aria-selected={tab === t.k} aria-controls="vm-tab" tabIndex={tab === t.k ? 0 : -1} onClick={() => openTab(t.k)}>
                {t.label}{t.n ? <small>{t.n}</small> : null}
              </button>
            ))}
          </div>
        </div>
        <div id="vm-tab" role="tabpanel" aria-labelledby={`vt-${tab}`} className="vm-tabpanel" key={tab}>
          {tab === "why" && (
            <>
              <Diagnosis vc={vc} name={name} risk={risk} />
              {dg.data?.VM.Slow && <WhoIsHurting q={{ kind: "vm", vc, name }} range={range} cause={verdict?.State === "cause" ? verdict.Case : undefined} />}
              {dg.data && <DiagBrain d={dg.data} host={d.Host} />}
            </>
          )}
          {tab === "path" && (
            <section className="pn vmp" aria-labelledby="path-h">
              <div className="ph">
                <h2 id="path-h">SAN path</h2>
                <div className="tools">
                  <DiskPicker vm={d} disks={disks} selected={selected} hops={hops} onSelect={(n) => set("disk", n)} />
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
              <div ref={swap} className="vmp-swap" id="vmp-pane">
                <SanPath vm={d} paths={paths} disks={disks} selected={selected} hops={hops} mode={mode} problems={view.problems} onSelect={(n) => set("disk", n)} />
                <PathObjects paths={paths} selected={selected} />
                {view.problems.length > 0 && (
                  <ol className="probs p3" aria-label="Problems on this path">
                    {view.problems.map((p) => (
                      <li key={p.n}>
                        <span className={`pnum ${p.state}`}>{p.n}</span>
                        <span title={`${p.title} ${p.text}`}>{brief(p)}</span>
                        {p.link ? <Link className="lnk" to={p.link.to === "/hosts" ? `/hosts/${enc(vc)}/${enc(d.Host)}` : p.link.to}>{p.link.label}</Link> : <span />}
                      </li>
                    ))}
                  </ol>
                )}
              </div>
            </section>
          )}
          {tab === "disks" && <DiskTable vm={d} tabs={diskHead} disks={disks} selected={selected} hops={hops} onSelect={(n) => setMany({ disk: n, tab: "path", view: "", more: "" })} filter={sp.get("dq") ?? ""} onFilter={(v) => set("dq", v)} />}
          {tab === "disks" && <VDisks vc={vc} vm={name} />}
          {tab === "changes" && <PathChanges related={`vm:${vc}/${name}`} what="this VM's storage path" />}
          {(tab === "hbas" || tab === "shared" || tab === "issues") && <More d={d} disks={disks} tab={tab} />}
        </div>
      </section>
      {tab === "path" && d.Host && (selected || disks[0]?.naa) && !["powerflex", "vast"].includes(disks.find((x) => x.naa === (selected || disks[0]?.naa))?.platform ?? "") && <PathIOCard key={selected || disks[0]?.naa} vc={vc} host={d.Host} naa={selected || disks[0]?.naa} title={selected ? "Path I/O of this disk" : `Path I/O of ${devName(disks[0])}`} />}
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

/** A number tile while hop health loads. */
function Skel() {
  return <span className="skel" style={{ width: 60, height: 22, minHeight: 22, margin: "2px 0" }} aria-hidden="true" />;
}

/** The page while the VM loads: its name from the URL at once, the rest as placeholders. */
function VmSkeleton({ vc, name }: { vc: string; name: string }) {
  return (
    <>
      <header className="vmhead" aria-busy="true">
        <div className="vmtitle">
          <h1>{name}</h1>
          <span className="status pending">Checking…</span>
        </div>
        <p className="vmmeta"><Link to={`/vms?vc=${enc(vc)}`}>{vc}</Link></p>
      </header>
      <section className="ans pending" aria-label="In plain words">
        <div className="ans-main"><span className="ans-mark pending" aria-hidden="true">…</span><div className="ans-text"><p className="ans-head">Checking {name}…</p><Skel /></div></div>
      </section>
      <section className="pn" role="status" aria-label={`Loading ${name}`}>
        <div className="pb vmp-sk">
          <div className="skel" style={{ height: 58, borderRadius: 10 }} />
          {[0, 1, 2, 3].map((i) => <div key={i} className="skel" style={{ height: 18, width: `${70 - i * 10}%` }} />)}
        </div>
      </section>
      <section className="pn"><div className="pb"><div className="skel" style={{ height: 300, borderRadius: 10 }} /></div></section>
    </>
  );
}

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** Tabs keyboard (WAI-ARIA): arrow keys, Home and End pick a tab; it gets focus once it is drawn (the panel may remount). */
function tabKeys(keys: string[], cur: string, go: (k: string) => void, id: (k: string) => string) {
  return (e: KeyboardEvent) => {
    const i = keys.indexOf(cur);
    const n = keys.length;
    const j = e.key === "ArrowRight" ? (i + 1) % n : e.key === "ArrowLeft" ? (i - 1 + n) % n : e.key === "Home" ? 0 : e.key === "End" ? n - 1 : -1;
    if (j < 0 || j === i) return;
    e.preventDefault();
    go(keys[j]);
    requestAnimationFrame(() => document.getElementById(id(keys[j]))?.focus());
  };
}

/** One short line per numbered problem under the SAN path; the diagnosis above carries the explanation. */
function brief(p: Problem): string {
  return shortWWN(briefLong(p));
}

/** WWNs as their last three bytes ("HBA …0b:6e:10"), as on the path's HBA cards: UCS pools give a host's fabric A and B
 *  HBAs the same last two bytes (…0a:00:1f and …0b:00:1f), so two bytes would name both. The full WWN stays in the tooltip. */
export const shortWWN = (s: string) => s.replace(/\b(?:[0-9a-f]{2}:){5}((?:[0-9a-f]{2}:){2}[0-9a-f]{2})\b/gi, "…$1");

function briefLong(p: Problem): string {
  const t = p.text.replace(/\.$/, "");
  if (p.at.startsWith("hba:")) return `${p.title} not logged in`;
  if (p.at.startsWith("zone:")) return `${p.title} in no zone`;
  if (p.at.startsWith("pg:")) return `${p.title} not in the port group`;
  if (p.at.startsWith("port:")) return `${p.title}: ${t}`;
  if (p.at.startsWith("fe:")) return `${p.title}: ${t.split(" (limit")[0]}`;
  if (p.at.startsWith("group:")) return `${p.title} slow: ${t.replace(/^on .*? averages /, "").replace(/ write against a 4-week normal of /, " vs ").split(";")[0]}`;
  if (p.at === "host") return "Not the array: check the host queue and fabric";
  if (p.at.startsWith("dev:")) {
    const m = /^is on (\d+) of (\d+) paths/.exec(t);
    if (m) return `${p.title} hidden on ${m[1]} of ${m[2]} paths`;
    return `${p.title}: ${t.replace(/^writes in /, "").replace(/ against a 4-week normal of /, " vs ")}`;
  }
  return `${p.title} ${t}`;
}

function headline(p: Problem): string {
  if (p.at.startsWith("hba:")) return `${p.title} is not logged in`;
  if (p.at.startsWith("zone:")) return `${p.title} is in no zone`;
  if (p.at.startsWith("pg:")) return `${p.title} reaches no port of the port group`;
  if (p.at.startsWith("dev:")) return p.text.includes("does not see") ? `the host does not see ${p.title}` : `${p.title} is slow`;
  if (p.at.startsWith("group:")) return `storage group ${p.title} is slow`;
  if (p.at.startsWith("port:")) return `${p.title} has errors`;
  return p.title;
}

function shortWhy(p: Problem, host: string): string {
  if (p.at.startsWith("hba:")) return `${host} has no fabric redundancy for this VM until it is back.`;
  if (p.at.startsWith("zone:")) return "Zone it with the array ports of its fabric.";
  if (p.at.startsWith("pg:")) return "Zone it to a port of the masking view's port group, or add its zoned ports to the port group.";
  if (p.at.startsWith("dev:") && p.text.includes("does not see")) return "Check masking on the array and rescan the host.";
  return p.text;
}

function DiskPicker({ vm, disks, selected, hops, onSelect }: { vm: Pick<VMDetail, "Datastores">; disks: Disk[]; selected: string; hops?: HopHealth; onSelect: (n: string) => void }) {
  if (disks.length <= 1) return null;
  const flag = (x: Disk) => {
    if (x.seen < x.paths) return "problem";
    const h = diskHealth(x, hops);
    const s = latState(h?.Now, h?.Normal, hops?.SlowMs, hops?.SlowRatio);
    return s === "crit" ? "slow" : "";
  };
  const vols = new Map((hops?.Volumes ?? []).map((v) => [v.NAA, v]));
  // Datastore disks by datastore name: two datastores of the VM can sit in one storage group.
  const label = (x: Disk) => (x.via === "rdm" ? `RDM in ${storageOf(x, vols)[0]}` : dsLabel(vm, x.naa) === "Datastore" ? `Datastore in ${storageOf(x, vols)[0]}` : dsLabel(vm, x.naa));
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
    const k = x.via === "datastore" ? dsLabel(vm, x.naa)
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
    if (x.na) return [x.na.Volume, `NetApp ${x.na.Cluster}, SVM ${x.na.SVM}`];
    const v = vols.get(x.naa);
    if (!v?.System) return ["not known", "NetApp, Harvest has no labels for it"];
    const [svm, vol] = v.Pool.split("/");
    return [vol, `NetApp ${v.System}, SVM ${svm}`];
  }
  if (x.platform === "powermax") return [x.group || "no storage group", x.array ? arrayLabel(x.array) : "PowerMax"];
  return ["not known", "not in Unisphere, PowerFlex or Harvest"];
}

/** The array behind a disk, for the link to its page: PowerMax serial, NetApp cluster or PowerFlex system; "" when not known. */
function arrayOf(x: Disk, vols: Map<string, VolumeHealth>): string {
  if (x.platform === "powerflex") return x.pfSystem;
  if (x.platform === "netapp") return x.na?.Cluster || vols.get(x.naa)?.System || "";
  return x.platform === "powermax" ? x.array : "";
}

function DiskTable({ vm, tabs, disks, selected, hops, onSelect, filter: urlFilter, onFilter }: { vm: VMDetail; tabs: ReactNode; disks: Disk[]; selected: string; hops?: HopHealth; onSelect: (n: string) => void; filter: string; onFilter: (v: string) => void }) {
  const [more, setMore] = useState(false);
  // Typed here at once, written to the URL (?dq=) after a pause so the page does not redraw on every key.
  const [filter, setFilterNow] = useState(urlFilter);
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const setFilter = (v: string) => {
    setFilterNow(v);
    clearTimeout(timer.current);
    timer.current = setTimeout(() => onFilter(v.trim()), 350);
  };
  const vols = new Map((hops?.Volumes ?? []).map((v) => [v.NAA, v]));
  const rank = (x: Disk) => {
    if (x.seen < x.paths) return 0;
    const h = diskHealth(x, hops);
    return ["crit", "warn", "ok", "none"].indexOf(latState(h?.Now, h?.Normal, hops?.SlowMs, hops?.SlowRatio)) + 1;
  };
  const sorted = [...disks].sort((a, b) => rank(a) - rank(b) || (a.via === b.via ? 0 : a.via === "datastore" ? -1 : 1) || devName(a).localeCompare(devName(b)));
  const f = filter.trim().toLowerCase();
  const list = f ? sorted.filter((x) => `${devName(x)} ${x.naa} ${x.group} ${x.pfPool} ${storageOf(x, vols).join(" ")}`.toLowerCase().includes(f)) : sorted;
  // Many disks at rest: the disks of one PowerMax storage group (same latency, it is per group) fold into one row.
  const fold = !more && !f && disks.length > 6;
  const byKey = new Map<string, Disk[]>();
  for (const x of list) {
    // A device with numbers of its own (per-device pull) keeps its own row.
    const k = fold && x.platform === "powermax" && !vols.has(x.naa) ? `${x.via}|${x.array}|${x.group}` : x.naa;
    byKey.set(k, [...(byKey.get(k) ?? []), x]);
  }
  const rows = [...byKey.values()];
  const shown = fold ? rows.slice(0, 6) : rows;
  const folded = fold && rows.length < list.length;
  // The array's own numbers per LUN (/api/lunload): one call for the rows on screen.
  const loadNaas = shown.map((xs) => xs[0].naa).slice(0, 200);
  const load = useQuery({ queryKey: ["lunload", ...loadNaas], enabled: loadNaas.length > 0, staleTime: 60_000, retry: false,
    queryFn: ({ signal }) => api<Record<string, VMStat>>(`/api/lunload?${loadNaas.map((n) => `l=${enc(n)}`).join("&")}`, signal) });
  const loadCells = (naa: string) => {
    if (load.isPending) return [<td key="i" className="n"><span className="skel cell-sk" aria-hidden="true" /></td>, <td key="m" className="n"><span className="skel cell-sk" aria-hidden="true" /></td>];
    const st = load.data?.[naa];
    const where = st?.Scope === "group" ? "storage group total" : "array, LUN total";
    // Average · max: the max is the highest array sample of the same 15 minutes (loadmax.go).
    const cell = (k: string, main: string, split: string, max: string | null, kind: MaxKind | undefined) => (
      <td key={k} className="n dl-load" title={main === "–" ? undefined : `${where}${split ? `: ${split}` : ""}${max ? `\nmax: ${maxWhat(kind)}, last 15 min` : ""}`}>
        {main === "–" ? <span className="muted">–</span> : main}
        {/* The max on its own line (it kept the column wide at 1180 px); left out when it says no more than the average. */}
        {main !== "–" && (max || st?.Scope === "group") && <span className="sub">{[max && `${maxShort(kind)} ${max}`, st?.Scope === "group" && "group"].filter(Boolean).join(" · ")}</span>}
      </td>
    );
    return [
      cell("i", st?.IOPS == null ? "–" : num(Math.round(st.IOPS)), splitText(st?.ReadIOPS, st?.WriteIOPS, iops), !maxAdds(st?.IOPS, st?.IOPSMax, kilo) ? null : kilo(st!.IOPSMax!), st?.IOPSMaxKind),
      cell("m", st?.Bps == null ? "–" : mbPerSec(st.Bps), splitText(st?.ReadBps, st?.WriteBps, bps), !maxAdds(st?.Bps, st?.BpsMax, mbPerSec) ? null : mbPerSec(st!.BpsMax!), st?.BpsMaxKind),
    ];
  };
  // PowerFlex: the I/O limit each volume's mapping puts on this host (SDC), and its last-hour peak.
  const pfLim = useQuery({ queryKey: ["pflexlimits", vm.VC, vm.Name], enabled: disks.some((x) => x.platform === "powerflex"), staleTime: 60_000, retry: false,
    queryFn: ({ signal }) => api<PFLimits>(`/api/vms/${enc(vm.VC)}/${enc(vm.Name)}/pflexlimits`, signal) });
  const pfLimOf = (naa: string) => pfLim.data?.Disks.find((l) => l.NAA === naa);
  const plats = new Set(disks.map((x) => x.platform));
  const one = plats.size === 1 ? [...plats][0] : "";
  const groupHead = one === "netapp" ? "NetApp volume" : one === "powerflex" ? "PowerFlex pool" : one === "powermax" ? "Storage group" : "Storage group or pool";
  const pmOwn = disks.some((x) => x.platform === "powermax" && vols.get(x.naa)?.Platform === "powermax");
  const per = [plats.has("powermax") && (pmOwn ? "per device" : "per storage group"), (plats.has("netapp") || plats.has("powerflex")) && `per ${plats.has("netapp") ? (disks.filter((x) => x.platform === "netapp").every(isNamespace) ? "namespace" : disks.some((x) => x.platform === "netapp" && isNamespace(x)) ? "LUN or namespace" : "LUN") : "volume"}`].filter(Boolean).join(", ") || "per disk";
  // Paths, under the HBA count: "8 paths, active/active" (PowerMax) or the NetApp ALUA split.
  const alua = (naa: string) => {
    const c = vm.PathCounts?.find((c) => c.NAA === naa);
    if (c?.Policy === "active-active") return c.Live ? `${c.Live} path${c.Live === 1 ? "" : "s"}, active/active` : "";
    // "2 optimized, 2 non-optimized": the long ALUA names (aluaLine) squeezed IOPS and MB/s at 1180 px.
    return aluaLine(c).replace(/active-non-optimized/g, "non-optimized").replace(/active-optimized/g, "optimized");
  };
  const lat = (v: number | null | undefined, st: string) => <span className={st === "crit" ? "crit" : st === "warn" ? "warn" : undefined}>{ms(v)}</span>;
  return (
    <section className="pn vmp" aria-labelledby="disks-h">
      <div className="ph">
        {tabs}
        <div className="tools">
          <span className="note">latency {per}</span>
          {disks.length > 6 && <input className="inp sm" placeholder="Filter disks" aria-label="Filter disks" value={filter} onChange={(e) => setFilter(e.target.value)} />}
        </div>
      </div>
      <div id="vmp-pane">
      <div className="scroll">
        <table className="disklist">
          <thead><tr><th>Disk</th><th>{groupHead}</th><th className="n">Write</th><th className="n">Read</th><th className="n" title="The array's IOPS for this LUN (not this VM's: a datastore LUN includes every VM on it)">IOPS</th><th className="n" title="The array's MB/s for this LUN, read + write (not this VM's: a datastore LUN includes every VM on it)">MB/s</th><th className="n" title="The host's HBAs that see this LUN, of all its HBAs on the path; below: its ESXi paths">HBAs up</th>{disks.length > 1 && <th />}</tr></thead>
          <tbody>
            {shown.map((xs) => {
              const x = xs[0];
              const h = diskHealth(x, hops);
              const st = latState(h?.Now, h?.Normal, hops?.SlowMs, hops?.SlowRatio);
              const [where, sub] = storageOf(x, vols);
              const blind = x.seen < x.paths;
              const name = x.platform === "netapp" ? x.na?.LUN || vols.get(x.naa)?.Name || devName(x) : devName(x);
              if (xs.length > 1) {
                const names = xs.map(devName).sort();
                const worst = [...xs].sort((a, b) => a.seen - a.paths - (b.seen - b.paths) || a.up - b.up)[0];
                const gBlind = worst.seen < worst.paths;
                const same = xs.every((y) => y.up === worst.up && y.paths === worst.paths);
                const kind = x.via === "rdm" ? "RDMs" : "datastores";
                return (
                  <tr key={`g:${x.via}|${x.array}|${x.group}`} className={`dgrp${gBlind ? " hot" : ""}`}>
                    <td><b>{xs.length} {kind}</b><span className="sub mono">{names[0]} … {names[names.length - 1]}</span></td>
                    <td><b className="sg">{where}</b><span className="sub">{arrayOf(x, vols) ? <Link to={arrayLink(arrayOf(x, vols))}>{sub}</Link> : sub}</span></td>
                    <td className="n" title={h ? `${h.label}, normal ${ms(h.Normal)}` : undefined}>{lat(h?.Now, st)}</td>
                    <td className="n">{ms(h?.Read)}</td>
                    {loadCells(x.naa)}
                    <td className={`n${gBlind ? " crit" : worst.up < worst.paths ? " warn" : ""}`}>{same ? "" : "worst "}{worst.up} of {worst.paths}</td>
                    <td className="n"><button className="lnk" type="button" onClick={() => setFilter(where)} aria-label={`Show the ${xs.length} ${kind} in ${where}`}>Show {xs.length}</button></td>
                  </tr>
                );
              }
              return (
                <tr key={x.naa} aria-selected={disks.length > 1 && selected === x.naa} className={blind ? "hot" : undefined}>
                  <td><Link className="mono" to={`/luns/${enc(x.naa)}`} title={x.naa}>{x.device && name === x.device ? <>{x.platform === "powerflex" ? "volume" : "LUN"} {name}</> : name}</Link><span className="sub">{x.via === "rdm" ? "RDM" : dsLabel(vm, x.naa)}{name !== shortNAA(x.naa) && <> · <span className="mono" title={`The ${isNamespace(x) ? "namespace ID" : "NAA"} ESXi shows: ${x.naa}. The array's ${isNamespace(x) ? "name" : "device ID"} (${name}) is a different ${isNamespace(x) ? "name" : "number"}.`}>{isNamespace(x) ? "ID" : "NAA"} {shortNAA(x.naa)}</span></>}</span></td>
                  <td><b className="sg">{where}</b><span className="sub">{arrayOf(x, vols) ? <Link to={arrayLink(arrayOf(x, vols))}>{sub}</Link> : sub}</span>{x.platform === "powerflex" && <PFLimitLine l={pfLimOf(x.naa)} />}</td>
                  <td className="n" title={h ? `${h.label}, normal ${ms(h.Normal)}` : undefined}>{lat(h?.Now, st)}</td>
                  <td className="n">{ms(h?.Read)}</td>
                  {loadCells(x.naa)}
                  <td className={`n${blind ? " crit" : x.up < x.paths ? " warn" : ""}`} title={x.up < x.seen ? `${x.seen - x.up} more HBA${x.seen - x.up > 1 ? "s see" : " sees"} it but ${x.seen - x.up > 1 ? "are" : "is"} not logged in` : undefined}>{x.ip ? (x.seen ? "SDC" : <>SDC<span className="sub">not seen</span></>) : `${x.up} of ${x.paths}`}{!x.ip && x.fabrics.length === 1 && <span className="sub warn">{x.fabrics[0]} only</span>}{!x.ip && alua(x.naa) && <span className="sub" title={x.platform === "netapp" ? "NetApp ALUA: paths through the node that owns the LUN are optimized" : "ESXi paths to this LUN that are up"}>{alua(x.naa)}</span>}</td>
                  {disks.length > 1 && <td className="n"><button className="lnk" type="button" onClick={() => onSelect(x.naa)} aria-label={`Show the SAN path of ${name}`}>Path</button></td>}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <p className="note dfoot">IOPS and MB/s: from the array, for the whole LUN (a datastore LUN includes every VM on it), 15-minute average, the highest array sample of the same 15 minutes below{plats.has("powermax") || plats.has("powerflex") ? " (PowerMax and PowerFlex sample every 5 min)" : ""}; not this VM's own per-disk numbers, which Aria does not collect.{plats.has("powermax") ? " “group”: the PowerMax storage group's total." : ""}</p>
      {!f && list.length > 6 && (
        <p className="note dfoot">
          <span>{more ? `${list.length} disks` : folded ? `${list.length} disks${shown.length < rows.length ? `, ${shown.length} of ${rows.length} rows` : ""}, grouped by storage group` : `6 of ${list.length}`}</span>
          <button className="linkish" type="button" aria-expanded={more} onClick={() => setMore(!more)}>{more ? "Show fewer" : `Show all ${list.length}`}</button>
        </p>
      )}
      {f && list.length === 0 && <p className="note dfoot">No disk matches “{filter.trim()}”.</p>}
      </div>
    </section>
  );
}

/** "limit 5,000 IOPS / 200 MB/s on this host · peak 4,620 IOPS, 72 MB/s": a PowerFlex disk's per-SDC limit.
 * Not known (the gateway sent no limit fields) shows nothing; 0 = unlimited. */
function PFLimitLine({ l }: { l?: PFDiskLimit }) {
  if (!l || (l.LimitIOPS == null && l.LimitMBps == null)) return null;
  const capped = (v?: number) => v != null && v > 0;
  if (!capped(l.LimitIOPS) && !capped(l.LimitMBps)) return <span className="sub muted" title={`PowerFlex mapping of ${l.Volume} to SDC ${l.SDC}`}>no I/O limit on this host</span>;
  const part = (v: number | undefined, unit: string) => (v == null ? `${unit} not known` : v === 0 ? `${unit} unlimited` : `${num(v)} ${unit}`);
  const peak = [l.PeakIOPS != null && `${num(Math.round(l.PeakIOPS))} IOPS`, l.PeakMBps != null && `${num(Math.round(l.PeakMBps))} MB/s`].filter(Boolean).join(", ");
  const who = l.Exact ? "this host's" : `the volume's total over its ${l.Hosts} hosts`;
  const title = `PowerFlex limit of the mapping of ${l.Volume} to SDC ${l.SDC} (0 = unlimited).${peak ? `\nPeak last hour (${who}): ${peak}.` : ""}${l.Note ? `\n${l.Note}.` : ""}${l.Near ? "\nNear limit: the peak reached 90% of the limit; the SDC holds I/O past it." : ""}`;
  return (
    <span className={`sub${l.Near ? " warn" : ""}`} title={title}>
      limit {part(l.LimitIOPS, "IOPS")} / {part(l.LimitMBps, "MB/s")} on this host
      {peak && <> · peak {peak}{!l.Exact && " (volume total)"}</>}
      {l.Near && <b> · near limit</b>}
    </span>
  );
}

/** The rest, one tab at a time: HBAs, the shared datastore, inventory findings. */
function More({ d, disks, tab: cur }: { d: VMDetail; disks: Disk[]; tab: string }) {
  const paths = (d.Paths ?? []).filter((p) => p.WWPN);
  const hbas = [...new Set(paths.map((p) => p.WWPN))];
  const shared = d.SharedDatastoreVMs ?? [];
  const issues = d.Issues ?? [];
  const title = cur === "hbas" ? "HBAs" : cur === "shared" ? "Shared datastore" : "Findings";
  const n = cur === "hbas" ? hbas.length : cur === "shared" ? shared.length : issues.length;
  return (
    <section className="pn vmp" aria-labelledby="vmp-more-h">
      <div className="ph"><h2 id="vmp-more-h">{title}<span className="count">{n}</span></h2></div>
      <div className="vmp-more" id="vmp-more">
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
                  <tr key={w} className={(!p.Switch && p.FabricPolled !== false) || seen < ps.length ? "hot" : undefined}>
                    <td className="mono">{w}</td>
                    <td>{p.Fabric || p.FISide ? <span className={`tag ${(p.Fabric || p.FISide) === "B" ? "lane-b" : "lane-a"}`}>{p.Fabric || p.FISide}</span> : "?"}</td>
                    <td>{p.UCSDomain ? `${p.UCSDomain} FI-${p.FISide}` : p.FI || "?"}<span className="sub">{p.Switch ? <Link to={portLink(p.Switch, p.SwitchPort)}>{p.Switch} {p.SwitchPort}</Link> : p.FabricPolled === false ? <span title={p.LoginUnknown}>login not known</span> : "not logged in"}</span></td>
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
              {shared.slice(0, 40).map((r) => <Link key={r} className="chip" to={refLink("vm", r)}>{refName(r)}</Link>)}
              {shared.length > 40 && <span className="note"> and {shared.length - 40} more</span>}
            </div>
          )}
          {disks.some((x) => x.via === "rdm") && <p className="note">RDMs are this VM's own (or its cluster partners'); they are in the Disks tab.</p>}
        </div>
      )}
      {cur === "issues" && (
        <table className="vmp-find">
          <thead><tr><th>Finding</th><th>What it means</th></tr></thead>
          <tbody>
            {issues.map((i, n) => <tr key={n}><td><span className="tag crit">{issueText[i.Kind] ?? i.Kind}</span></td><td>{cap(i.Detail)}</td></tr>)}
          </tbody>
        </table>
      )}
      </div>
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
    lines.push(`${p.NAA} (${p.Via}${p.Device ? `, LUN ${p.Device}` : ""}${p.Array ? ` on ${p.Array}` : p.Platform === "netapp" ? ` on NetApp${p.NetApp ? ` ${p.NetApp.Cluster} ${p.NetApp.SVM}/${p.NetApp.Volume}/${p.NetApp.LUN}` : ""}` : ""}) via HBA ${p.WWPN}, fabric ${p.Fabric || "?"}, ${p.Switch ? `${p.Switch} ${p.SwitchPort}` : p.LoginUnknown ? "login not known" : "not logged in"}${(p.Targets ?? []).length ? `, ${(p.Targets ?? []).length} array ports` : ""}${p.HostSeesLUN ? "" : ", HOST DOES NOT SEE IT"}`);
  }
  lines.push("", `${disks.length} disks. Problems:`);
  for (const p of problems) lines.push(`${p.n}. ${p.state === "crit" ? "Critical" : "Warning"}: ${p.title} ${p.text}`);
  if (problems.length === 0) lines.push("none");
  return lines.join("\n");
}

const badFirst = (a: DiagItem, b: DiagItem) => Number(a.Status === "ok" || a.Status === "nodata") - Number(b.Status === "ok" || b.Status === "nodata");

/** Under the diagnosis: the team's notes on this cause, and live checks of its storage group and slowest switch port. */
function DiagBrain({ d, host }: { d: DiagnosisData; host: string }) {
  const v = d.Verdict;
  const notable = d.Hops.filter((h) => h.Status === "cause" || h.Status === "suspect");
  const names = notable.flatMap((h) => (h.Items ?? []).filter((i) => i.Status === "bad" || i.Status === "warn").slice(0, 3).flatMap((i) => [i.Name, groupArray(i)]));
  const off = v.State === "cause" || notable.length > 0;
  // Matched on the cause and the objects: the case's own words ("na-throttle" -> "throttle"), where it is, the host
  // and the objects the steps blame. Not the verdict's sentence: its everyday words ("holds the LUN back") matched
  // "Runbook: remove a LUN" (add the device back). The server drops notes that share only generic words (LUN, volume, host).
  const q = off ? notesQuery([v.Case, v.Case?.replace(/-/g, " "), causeLabel(v.Layer), host, ...names]) : "";
  // The storage group on the path: the worst one the diagnosis lists.
  const g = [...(d.Hops.find((h) => h.Key === "group")?.Items ?? [])].sort(badFirst)[0];
  const ga = g ? groupArray(g) : "";
  // A switch port only when a fabric step is off: the worst port of it.
  const sp = notable.filter((h) => h.Key === "host-port" || h.Key === "array-port").flatMap((h) => [...(h.Items ?? [])].sort(badFirst))[0];
  const cut = sp ? sp.Name.lastIndexOf(" ") : -1;
  const items: LiveItem[] = [];
  if (g && ga) items.push({ key: "sg", kind: "sg", params: { Name: g.Name, Array: ga }, what: `storage group ${g.Name}` });
  if (sp && cut > 0) items.push({ key: "sp", kind: "switch_port", params: { Switch: sp.Name.slice(0, cut), Interface: sp.Name.slice(cut + 1) }, what: `switch port ${sp.Name}` });
  return (
    <>
      {q && <TeamNotes q={q} />}
      {off && items.length > 0 && <LiveChecks items={items} />}
    </>
  );
}

/** The array of a storage group item: its link is the group page /o/pmax-sg?array=<array>&sg=<group>
 * (or the LUN list's /luns?group=<array>/<group>). */
function groupArray(i: DiagItem): string {
  const p = /[?&]array=([^&]+)/.exec(i.Link ?? "");
  if (p && (i.Link ?? "").startsWith("/o/pmax-sg")) return decodeURIComponent(p[1]);
  const m = /[?&]group=([^/&]+)\//.exec(i.Link ?? "");
  return m ? decodeURIComponent(m[1]) : "";
}
