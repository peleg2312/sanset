import { useMemo, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, arrayLabel, bytes, enc, issueText, latState, ms, refLink, type HopHealth, type VMDetail } from "../api";
import { Failed, Loading } from "../components/Status";
import { SanPath, devName, disksOf, groupState, pathProblems, type Disk, type PathMode, type Problem } from "../components/SanPath";
import { LatencyChart } from "../components/LatencyChart";
import { Diagnosis, causeLabel, useDiagnosis } from "../components/Diagnosis";

const ranges = ["1h", "6h", "24h", "168h"];
const rangeLabel: Record<string, string> = { "1h": "Last 1 hour", "6h": "Last 6 hours", "24h": "Last 24 hours", "168h": "Last 7 days" };

const Tri = () => (
  <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 1l7.5 13.5H.5z" fill="currentColor" /><path d="M8 6v3.5M8 11.8v.4" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" /></svg>
);
const Dia = () => (
  <svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M8 .8l7.2 7.2L8 15.2.8 8z" fill="currentColor" /><path d="M8 4.8v3.6M8 10.8v.4" stroke="#fff" strokeWidth="1.8" strokeLinecap="round" /></svg>
);
export function Sev({ s }: { s: "crit" | "warn" }) {
  return <span className={`sv ${s}`}>{s === "crit" ? <Tri /> : <Dia />}{s === "crit" ? "Critical" : "Warning"}</span>;
}

export function VmPage() {
  const { vc = "", name = "" } = useParams();
  const [sp, setSp] = useSearchParams();
  const [range, setRange] = useState("6h");
  const q = useQuery({ queryKey: ["vm", vc, name], queryFn: ({ signal }) => api<VMDetail>(`/api/vms/${enc(vc)}/${enc(name)}`, signal) });
  const hq = useQuery({ queryKey: ["hops", vc, name], queryFn: ({ signal }) => api<HopHealth>(`/api/vms/${enc(vc)}/${enc(name)}/hops`, signal), retry: false, refetchInterval: 60_000 });
  const dg = useDiagnosis(vc, name);
  const paths = useMemo(() => q.data?.Paths ?? [], [q.data]);
  const disks = useMemo(() => disksOf(paths), [paths]);
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const hops = hq.data;
  // Selected disk: ?disk=<naa>; default: every disk for a VM with several, else its only one.
  const want = sp.get("disk") ?? "";
  const selected = disks.some((x) => x.naa === want) ? want : disks.length === 1 ? disks[0].naa : "";
  const mode = (sp.get("paths") as PathMode) || "grouped";
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v);
    else n.delete(k);
    setSp(n, { replace: true });
  };
  const all = pathProblems(d, paths, disks, "", hops);
  const view = selected ? pathProblems(d, paths, disks, selected, hops) : all;
  const top = all.problems[0];
  const arrays = [...new Set(disks.map((x) => x.array).filter(Boolean))];
  const hbas = new Set(paths.map((p) => p.WWPN));
  const upHBAs = new Set(paths.filter((p) => p.HostSeesLUN && p.Switch).map((p) => p.WWPN));
  const vmSt = latState(hops?.Write.Now, hops?.Write.Normal, hops?.SlowMs, hops?.SlowRatio);
  const arrayCause = all.problems.find((p) => p.state === "crit" && p.at.startsWith("group:"));
  const fabricCause = all.problems.find((p) => p.state === "crit" && (p.at.startsWith("hba:") || p.at.startsWith("zone:")));
  const verdict = dg.data?.Verdict;
  const status = verdict?.State === "cause" && dg.data?.VM.Slow ? { cls: "", text: `Slow: ${causeLabel[verdict.Layer] ?? "see why below"}` }
    : vmSt === "crit" && arrayCause ? { cls: "", text: "Slow: latency starts on the array" }
    : vmSt === "crit" ? { cls: "", text: "Slow: not the array" }
      : fabricCause ? { cls: "", text: (d.Issues ?? []).some((i) => i.Kind === "single_fabric") ? "Storage on one fabric only" : "Path problem" }
        : all.problems.length ? { cls: "warn", text: `${all.problems.length} thing${all.problems.length > 1 ? "s" : ""} to look at` }
          : { cls: "ok", text: hops ? "Healthy" : "Paths healthy" };
  const rdms = disks.filter((x) => x.via === "rdm");
  const ds = disks.find((x) => x.via === "datastore");

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to="/vms">Hosts and VMs</Link> /
        {d.Cluster && <><Link to={`/vms?cluster=${enc(d.Cluster)}`}>Cluster {d.Cluster}</Link> /</>}
        {d.Host && <><Link to={`/hosts/${enc(vc)}/${enc(d.Host)}`}>{d.Host}</Link> /</>}
        <b>{d.Name}</b>
      </nav>

      <div className="pagehead">
        <div>
          <div style={{ display: "flex", flexWrap: "wrap", gap: 12, alignItems: "center" }}>
            <h1>{d.Name}</h1>
            <span className={`status ${status.cls}`}>{status.text}</span>
          </div>
          <div className="ents">
            <Link className="ent" to={`/vms?vc=${enc(vc)}`}><small>vCenter</small><b>{vc}</b></Link>
            {d.Cluster && <Link className="ent" to={`/vms?cluster=${enc(d.Cluster)}`}><small>Cluster</small><b>{d.Cluster}</b></Link>}
            {d.Host && <Link className="ent" to={`/hosts/${enc(vc)}/${enc(d.Host)}`}><small>Host</small><b>{d.Host}</b></Link>}
            {d.Datastore && (ds ? <Link className="ent" to={`/luns/${enc(ds.naa)}`} title={`Device behind ${d.Datastore}`}><small>Datastore</small><b>{d.Datastore}</b></Link>
              : <span className="ent static"><small>Datastore</small><b>{d.Datastore}</b></span>)}
            {rdms.length === 1 && <Link className="ent" to={`/luns/${enc(rdms[0].naa)}`}><small>RDM</small><b>{devName(rdms[0])}</b></Link>}
            {rdms.length > 1 && <a className="ent" href="#disks"><small>RDMs</small><b>{rdms.length}</b></a>}
            {arrays.slice(0, 2).map((a) => <Link key={a} className="ent" to={`/luns?q=`} title={a}><small>Array</small><b>{arrayLabel(a)}</b></Link>)}
            <span className="fact">{upHBAs.size} of {hbas.size} HBAs logged in{d.DatastoreSize > 0 ? `, datastore ${bytes(d.DatastoreSize)}` : ""}</span>
          </div>
        </div>
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
          {d.URL && <a className="btn" href={d.URL} rel="noreferrer">Open in vCenter</a>}
          <button className="btn" type="button" onClick={() => navigator.clipboard?.writeText(pathReport(d, disks, all.problems))}>Copy path report</button>
        </div>
      </div>

      {top && !(verdict?.State === "cause" && dg.data?.VM.Slow && (top.at.startsWith("group:") || top.at === "host")) && (
        <section className="callout" aria-labelledby="do-h">
          <div>
            <h2 id="do-h">Do this first: {headline(top)}</h2>
            <p>{doFirst(top, d.Host)}</p>
          </div>
          <div style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
            {top.link && <Link className="btn" to={top.link.to === "/hosts" ? `/hosts/${enc(vc)}/${enc(d.Host)}` : top.link.to}>{top.link.label}</Link>}
          </div>
        </section>
      )}

      <Diagnosis vc={vc} name={name} />

      <section className="pn" aria-labelledby="path-h">
        <div className="ph">
          <h2 id="path-h">SAN path, end to end</h2>
          <div style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
            <DiskPicker disks={disks} selected={selected} hops={hops} onSelect={(n) => set("disk", n)} />
            <label className="fl" style={{ flexDirection: "row", alignItems: "center", gap: 8 }}>
              Paths
              <select className="sel" style={{ height: 36, minWidth: 140 }} value={mode} onChange={(e) => set("paths", e.target.value === "grouped" ? "" : e.target.value)}>
                <option value="grouped">Grouped</option>
                <option value="all">Every path</option>
                <option value="problems">Problems only</option>
              </select>
            </label>
          </div>
        </div>
        <div className="pathsum">
          <span><b>{upHBAs.size} of {hbas.size} HBAs up</b>{selected ? ` for ${devName(disks.find((x) => x.naa === selected)!)}` : disks.length > 1 ? `, ${disks.length} disks` : ""}</span>
          {view.problems.length ? <span><b className="crit">{view.problems.length} problem{view.problems.length > 1 ? "s" : ""}</b>{whereText(view.problems)}</span> : <span><b>No problems</b> on this path</span>}
          {hq.isError && <span className="note">Hop health needs the metrics store; showing the topology only.</span>}
          {hq.isPending && <span className="note">Loading hop health…</span>}
        </div>
        <SanPath vm={d} paths={paths} disks={disks} selected={selected} hops={hops} mode={mode} problems={view.problems} onSelect={(n) => set("disk", n)} />
        <ol className="probs" aria-label="Problems on this path">
          {view.problems.map((p) => (
            <li key={p.n}>
              <span className={`pnum ${p.state}`}>{p.n}</span>
              <Sev s={p.state} />
              <span><b>{p.title}</b> {p.text}</span>
              {p.link ? <Link className="btn" to={p.link.to === "/hosts" ? `/hosts/${enc(vc)}/${enc(d.Host)}` : p.link.to}>{p.link.label}</Link> : <span />}
            </li>
          ))}
          {view.clean.length > 0 && (
            <li className="clean">
              <span className="pnum ok">✓</span>
              <span className="sv ok">Clean</span>
              <span>{cap(view.clean.join(", "))}.</span>
              <span />
            </li>
          )}
        </ol>
      </section>

      {disks.length > 1 && <DiskTable disks={disks} selected={selected} hops={hops} onSelect={(n) => set("disk", n)} />}

      <div className="cols">
        <LayerPanel hops={hops} disks={selected ? disks.filter((x) => x.naa === selected) : disks} />
        <section className="pn" aria-labelledby="lat-h">
          <div className="ph">
            <h2 id="lat-h">Latency</h2>
            <label className="fl" style={{ flexDirection: "row", alignItems: "center", gap: 8 }}>
              Range
              <select className="sel" style={{ height: 36, minWidth: 140 }} value={range} onChange={(e) => setRange(e.target.value)}>
                {ranges.map((r) => <option key={r} value={r}>{rangeLabel[r]}</option>)}
              </select>
            </label>
          </div>
          <div className="pb"><LatencyChart vc={vc} name={name} range={range} /></div>
        </section>
      </div>

      <div className="cols">
        <section className="pn" aria-labelledby="pl-h">
          <div className="ph"><h2 id="pl-h">Path list</h2><span className="note">{hbas.size} HBAs, from the inventory snapshot and the switches</span></div>
          <div className="scroll">
            <table>
              <thead><tr><th>HBA</th><th>Fabric</th><th>Through</th><th className="n">Devices seen</th></tr></thead>
              <tbody>
                {[...hbas].map((w) => {
                  const ps = paths.filter((p) => p.WWPN === w);
                  const p = ps.find((x) => x.Switch) ?? ps[0];
                  const seen = ps.filter((x) => x.HostSeesLUN).length;
                  const t = p.Targets ?? [];
                  return (
                    <tr key={w} className={!p.Switch || seen < ps.length ? "hot" : undefined}>
                      <td className="mono">{w}</td>
                      <td>{p.Fabric || p.FISide || "?"}</td>
                      <td>{[p.UCSDomain ? `${p.UCSDomain} FI-${p.FISide}` : p.FI, p.Switch ? `${p.Switch} ${p.SwitchPort}` : "not logged in", t.length ? `${t.length} array port${t.length > 1 ? "s" : ""}` : p.Switch ? "no zone" : ""].filter(Boolean).join(", ")}</td>
                      <td className={`n${seen < ps.length ? " crit" : ""}`}>{seen} of {ps.length}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <p className="note" style={{ padding: "8px 18px 12px", margin: 0 }}>Per-path I/O is not in Aria, so this list shows the paths, not the load on each.</p>
        </section>

        <section className="pn" aria-labelledby="sh-h">
          <div className="ph"><h2 id="sh-h">Shared storage</h2><span className="note">other VMs on the same datastore LUN</span></div>
          <div className="pb" style={{ display: "flex", flexDirection: "column", gap: 10, fontSize: 14 }}>
            <div>Datastore <b>{d.Datastore || "none"}</b>{d.DatastoreSize ? `, ${bytes(d.DatastoreSize)}` : ""}{d.DatastoreCluster ? `, in ${d.DatastoreCluster}` : ""}{ds?.group ? `, storage group ${ds.group}` : ""}</div>
            {(d.SharedDatastoreVMs ?? []).length === 0 ? <span className="muted">No other VM uses this datastore's LUN.</span> : (
              <div>
                {(d.SharedDatastoreVMs ?? []).length} other VM{(d.SharedDatastoreVMs ?? []).length > 1 ? "s" : ""} on the same LUN:{" "}
                {(d.SharedDatastoreVMs ?? []).slice(0, 24).map((r) => <Link key={r} className="chip" to={refLink("vm", r)}>{r.split("/")[1]}</Link>)}
                {(d.SharedDatastoreVMs ?? []).length > 24 && <span className="note"> and {(d.SharedDatastoreVMs ?? []).length - 24} more</span>}
              </div>
            )}
            {rdms.length > 0 && <div>{rdms.length} RDM{rdms.length > 1 ? "s" : ""} in {new Set(rdms.map((r) => r.group)).size} storage group{new Set(rdms.map((r) => r.group)).size > 1 ? "s" : ""}: see the disk list.</div>}
          </div>
        </section>
      </div>

      {(d.Issues ?? []).length > 0 && (
        <section className="pn" aria-labelledby="h-prob">
          <div className="ph"><h2 id="h-prob">Inventory findings</h2><span className="note">from the last topology build</span></div>
          <table><tbody>
            {(d.Issues ?? []).map((i, n) => (
              <tr key={n}><td><span className="tag crit">{issueText[i.Kind] ?? i.Kind}</span></td><td>{i.Detail}</td></tr>
            ))}
          </tbody></table>
        </section>
      )}
    </>
  );
}

function cap(s: string) {
  return s.charAt(0).toUpperCase() + s.slice(1);
}

function whereText(ps: Problem[]): string {
  const at = new Set(ps.map((p) => (p.at.startsWith("group:") || p.at.startsWith("dev:") ? "on the array" : p.at.startsWith("port:") ? "in the fabric" : p.at === "host" ? "on the host side" : "on the host's HBAs")));
  return `, ${[...at].join(" and ")}`;
}

function headline(p: Problem): string {
  if (p.at.startsWith("group:")) return `storage group ${p.title} is far off its normal`;
  if (p.at.startsWith("hba:")) return `bring ${p.title} back into its fabric`;
  if (p.at.startsWith("zone:")) return `zone ${p.title}`;
  if (p.at.startsWith("dev:")) return `${p.title} is not seen by the host`;
  if (p.at.startsWith("port:")) return `check ${p.title}`;
  return "look at the host queue and the fabric";
}

function doFirst(p: Problem, host: string): string {
  if (p.at.startsWith("group:")) return `${p.title} ${p.text} Every VM with a disk in this group is affected. Check the group on the latency heatmap and what changed on the array; the host and fabric hops are listed below.`;
  if (p.at.startsWith("hba:")) return `${p.title} ${p.text} Until it is back, ${host} has no redundancy for this VM's storage. Check the HBA, its link to the fabric interconnect and the switch port.`;
  if (p.at.startsWith("zone:")) return `${p.title} ${p.text} Add the HBA to the zone for this host's array ports on its fabric.`;
  if (p.at.startsWith("dev:")) return `${p.title} ${p.text} The host has lost or never had the device: check masking on the array and rescan the host.`;
  if (p.at.startsWith("port:")) return `${p.title}: ${p.text} Check the cable and optics on that port.`;
  return `${p.title}: ${p.text}`;
}

function DiskPicker({ disks, selected, hops, onSelect }: { disks: Disk[]; selected: string; hops?: HopHealth; onSelect: (n: string) => void }) {
  const groups = new Map((hops?.Groups ?? []).map((g) => [`${g.Array}/${g.Name}`, g]));
  const dot = (x: Disk) => {
    if (x.seen < x.paths) return "#cf3f1c";
    const s = groupState(groups.get(`${x.array}/${x.group}`), hops).state;
    return s === "crit" ? "#cf3f1c" : s === "warn" ? "#8a5a00" : "#463c55";
  };
  if (disks.length <= 1) return null;
  if (disks.length <= 3) {
    return (
      <div className="seg" role="group" aria-label="Disk">
        <button type="button" aria-pressed={!selected} onClick={() => onSelect("")}>All {disks.length} disks</button>
        {disks.map((x) => (
          <button key={x.naa} type="button" aria-pressed={selected === x.naa} onClick={() => onSelect(x.naa)}>
            <span className="dot" style={{ background: dot(x) }} />{x.via === "rdm" ? "RDM" : "Datastore"}, {devName(x)}
          </button>
        ))}
      </div>
    );
  }
  // Many disks: one select, devices grouped by storage group, problems marked.
  const byG = new Map<string, Disk[]>();
  for (const x of disks) {
    const k = x.via === "datastore" ? "Datastore" : `RDMs in ${x.group || "no storage group"}${x.array ? ` (${arrayLabel(x.array)})` : ""}`;
    byG.set(k, [...(byG.get(k) ?? []), x]);
  }
  return (
    <label className="fl" style={{ flexDirection: "row", alignItems: "center", gap: 8 }}>
      Disk
      <select className="sel" style={{ height: 36, minWidth: 260 }} value={selected} onChange={(e) => onSelect(e.target.value)}>
        <option value="">All {disks.length} disks ({disks.filter((x) => x.via === "rdm").length} RDMs)</option>
        {[...byG.entries()].map(([k, xs]) => (
          <optgroup key={k} label={k}>
            {xs.map((x) => <option key={x.naa} value={x.naa}>{`${devName(x)}${dot(x) === "#cf3f1c" ? "  (problem)" : dot(x) === "#8a5a00" ? "  (slow)" : ""}`}</option>)}
          </optgroup>
        ))}
      </select>
    </label>
  );
}

function DiskTable({ disks, selected, hops, onSelect }: { disks: Disk[]; selected: string; hops?: HopHealth; onSelect: (n: string) => void }) {
  const [more, setMore] = useState(false);
  const [filter, setFilter] = useState("");
  const groups = new Map((hops?.Groups ?? []).map((g) => [`${g.Array}/${g.Name}`, g]));
  const rank = (x: Disk) => (x.seen < x.paths ? 0 : ["crit", "warn", "unknown", "ok", "none"].indexOf(groupState(groups.get(`${x.array}/${x.group}`), hops).state) + 1);
  const sorted = [...disks].sort((a, b) => rank(a) - rank(b) || (a.via === b.via ? 0 : a.via === "datastore" ? -1 : 1) || devName(a).localeCompare(devName(b)));
  const f = filter.trim().toLowerCase();
  const list = f ? sorted.filter((x) => `${devName(x)} ${x.naa} ${x.group}`.toLowerCase().includes(f)) : sorted;
  const shown = more || f ? list : list.slice(0, 8);
  return (
    <section className="pn" aria-labelledby="disks-h" id="disks">
      <div className="ph">
        <h2 id="disks-h">Disks, {disks.length}</h2>
        <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
          <span className="note">Problems first. Select a disk to draw only its path.</span>
          <input className="inp" style={{ height: 36 }} placeholder="Filter device, NAA, group" aria-label="Filter disks" value={filter} onChange={(e) => setFilter(e.target.value)} />
        </div>
      </div>
      <div className="scroll">
        <table className="disklist">
          <thead><tr><th>Device</th><th>Kind</th><th>Array and storage group</th><th className="n">Group write latency</th><th className="n">Paths seen</th><th>Fabrics</th><th /></tr></thead>
          <tbody>
            {shown.map((x) => {
              const g = groups.get(`${x.array}/${x.group}`);
              const st = groupState(g, hops).state;
              return (
                <tr key={x.naa} aria-selected={selected === x.naa} className={x.seen < x.paths ? "hot" : undefined}>
                  <td><Link className="mono" to={`/luns/${enc(x.naa)}`}>{devName(x)}</Link><span className="sub mono">{x.naa}</span></td>
                  <td>{x.via === "rdm" ? "RDM" : "Datastore"}</td>
                  <td>{x.group || "unknown"}<span className="sub">{x.array ? arrayLabel(x.array) : "not in Unisphere"}</span></td>
                  <td className={`n${st === "crit" ? " crit" : st === "warn" ? " warn" : ""}`}>{g ? ms(g.Now) : "–"}</td>
                  <td className={`n${x.seen < x.paths ? " crit" : ""}`}>{x.seen} of {x.paths}</td>
                  <td>{x.fabrics.length === 2 ? "A + B" : x.fabrics.length === 1 ? <b className="warn">{x.fabrics[0]} only</b> : "?"}</td>
                  <td className="n"><button className="btn" type="button" style={{ minHeight: 32 }} aria-pressed={selected === x.naa} onClick={() => onSelect(selected === x.naa ? "" : x.naa)}>{selected === x.naa ? "Show all" : "Show path"}</button></td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {!f && list.length > 8 && (
        <div style={{ padding: "10px 18px" }}><button className="linkish" type="button" onClick={() => setMore(!more)}>{more ? "Show the first 8" : `Show all ${list.length} disks`}</button></div>
      )}
    </section>
  );
}

function LayerPanel({ hops, disks }: { hops?: HopHealth; disks: Disk[] }) {
  if (!hops) return <section className="pn"><div className="ph"><h2>Latency by layer</h2></div><div className="pb note">Needs the metrics store.</div></section>;
  const groups = (hops.Groups ?? []).filter((g) => disks.some((d) => d.array === g.Array && d.group === g.Name));
  const worstG = [...groups].sort((a, b) => (b.Now ?? 0) - (a.Now ?? 0))[0];
  const vmNow = hops.Write.Now, vmNorm = hops.Write.Normal;
  const arrNow = worstG?.Now ?? null, arrNorm = worstG?.Normal ?? null;
  const restNow = vmNow != null && arrNow != null ? Math.max(0, vmNow - arrNow) : null;
  const restNorm = vmNorm != null && arrNorm != null ? Math.max(0, vmNorm - arrNorm) : null;
  const scale = Math.max(vmNow ?? 0, vmNorm ?? 0, (arrNow ?? 0) + (restNow ?? 0), 1);
  const pct = (v: number | null) => `${((v ?? 0) / scale) * 100}%`;
  const hot = latState(arrNow, arrNorm, hops.SlowMs, hops.SlowRatio) === "crit";
  const arrColor = hot ? "#cf3f1c" : "#e8902a";
  return (
    <section className="pn" aria-labelledby="wf-h">
      <div className="ph"><h2 id="wf-h">Latency by layer{vmNow != null ? `, ${ms(vmNow)} total` : ""}</h2><span className="note">Now against the 4-week normal, same scale</span></div>
      <div className="pb" style={{ display: "flex", flexDirection: "column", gap: 12, fontSize: 14 }}>
        {[["Now", restNow, arrNow, vmNow], ["Normal", restNorm, arrNorm, vmNorm]].map(([label, r, a, t]) => (
          <div key={label as string} style={{ display: "grid", gridTemplateColumns: "4.5em minmax(0,1fr) 4.5em", gap: 10, alignItems: "center" }}>
            <span>{label as string}</span>
            <div className="bar"><span style={{ width: pct(r as number | null), background: "#1e1b2e" }} /><span style={{ width: pct(a as number | null), background: arrColor }} /></div>
            <b style={{ textAlign: "right" }}>{ms(t as number | null)}</b>
          </div>
        ))}
        <table>
          <thead><tr><th>Layer</th><th>Source</th><th className="n">Now</th><th className="n">Normal</th></tr></thead>
          <tbody>
            <tr><td><span className="sw" style={{ background: "#1e1b2e" }} />Guest, host queue and fabric</td><td>VM write latency minus the array</td><td className="n">{ms(restNow)}</td><td className="n">{ms(restNorm)}</td></tr>
            <tr><td><span className="sw" style={{ background: arrColor }} /><b>Array</b></td><td>{worstG ? `Storage group ${worstG.Name}` : "no storage group stats"}</td><td className={`n${hot ? " crit" : ""}`}>{ms(arrNow)}</td><td className="n">{ms(arrNorm)}</td></tr>
            <tr><td>Whole VM</td><td>Aria virtual disk write latency</td><td className="n"><b>{ms(vmNow)}</b></td><td className="n">{ms(vmNorm)}</td></tr>
          </tbody>
        </table>
        <p className="note" style={{ margin: 0 }}>Host kernel and fabric time (KAVG, DAVG) are not collected yet, so they show as one layer. Peak write latency now: {ms(hops.PeakNow)}; IOPS {hops.IOPSNow != null ? Math.round(hops.IOPSNow).toLocaleString("en-US") : "–"}.</p>
      </div>
    </section>
  );
}

function pathReport(d: VMDetail, disks: Disk[], problems: Problem[]): string {
  const lines = [`SAN path report: ${d.VC}/${d.Name}`, `Host ${d.Host} (cluster ${d.Cluster}), datastore ${d.Datastore}`, ""];
  for (const p of d.Paths ?? []) {
    lines.push(`${p.NAA} (${p.Via}${p.Device ? `, device ${p.Device}` : ""}${p.Array ? ` on ${p.Array}` : ""}) via HBA ${p.WWPN}, fabric ${p.Fabric || "?"}, ${p.Switch ? `${p.Switch} ${p.SwitchPort}` : "not logged in"}${(p.Targets ?? []).length ? `, ${(p.Targets ?? []).length} array ports` : ""}${p.HostSeesLUN ? "" : ", HOST DOES NOT SEE IT"}`);
  }
  lines.push("", `${disks.length} disks. Problems:`);
  for (const p of problems) lines.push(`${p.n}. ${p.state === "crit" ? "Critical" : "Warning"}: ${p.title} ${p.text}`);
  if (problems.length === 0) lines.push("none");
  return lines.join("\n");
}
