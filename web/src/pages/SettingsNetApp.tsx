// Settings > NetApp (docs/netapp-exclude.md): every NetApp cluster and SVM
// any NetApp source reports, which source feeds what; untick one to leave it out of SANset. Harvest itself is
// never changed. Mirrors internal/api/settings_netapp.go.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, num } from "../api";
import { useUnsaved } from "./useUnsaved";

export type NetAppExclude = { cluster: string; svm?: string };
type SVM = { name: string; volumes: number; luns: number; excluded: boolean; missing?: boolean };
type Cluster = { name: string; datacenter?: string; volumes: number; luns: number; excluded: boolean; missing?: boolean; svms: SVM[] };
type Feed = { cluster: string; kind: string; source: string; why: string };
type AddrCluster = { cluster: string; state: string; why: string };
type Address = { source: string; kind: string; version?: string; clusters: AddrCluster[] };
type Found = { clusters: Cluster[]; feeds?: Feed[]; addresses?: Address[]; error?: string };

const KINDS: { id: string; label: string }[] = [
  { id: "inventory", label: "Volumes, LUNs, space" }, { id: "paths", label: "LUN maps, FC LIFs" },
  { id: "perf", label: "Latency, IOPS" }, { id: "events", label: "Events" },
];
const FEED: Record<string, string> = { "ontap-rest": "ONTAP direct", aiqum: "Unified Manager", harvest: "Harvest", console: "NetApp Console" };
const ADDR: Record<string, string> = { ontap: "ONTAP cluster", aiqum: "Active IQ Unified Manager", console: "NetApp Console agent", harvest: "Harvest exporter", "": "not found yet" };
const STATE: Record<string, string> = { read: "read", read_directly: "read by its own source", excluded: "left out", no_gateway: "no API gateway", failed: "failed" };

/** Which reader feeds each kind of each cluster's data, and what each NetApp address turned out to be. */
function Feeds({ feeds, addresses }: { feeds: Feed[]; addresses: Address[] }) {
  const byCluster = new Map<string, Map<string, Feed>>();
  for (const f of feeds) {
    if (!byCluster.has(f.cluster)) byCluster.set(f.cluster, new Map());
    byCluster.get(f.cluster)!.set(f.kind, f);
  }
  if (byCluster.size === 0 && addresses.length === 0) return null;
  return (
    <section className="pn">
      <div className="ph"><h2>Where each cluster's data comes from</h2></div>
      <p className="note pad">SANset finds out what each NetApp address is and, per cluster and kind of data, reads the best source that has it. Nothing is counted twice. Clusters not listed come from Harvest.</p>
      {addresses.length > 0 && (
        <table className="set-own set-na">
          <thead><tr><th>Source</th><th>Address is</th><th>Clusters behind it</th></tr></thead>
          <tbody>
            {addresses.map((a) => (
              <tr key={a.source}>
                <td className="mono">{a.source}</td>
                <td>{ADDR[a.kind] ?? a.kind}{a.version ? <span className="note"> {a.version}</span> : null}</td>
                <td>{a.clusters.length === 0 ? <span className="note">none yet</span> : a.clusters.map((c) => (
                  <div key={c.cluster} title={c.why}><span className="mono">{c.cluster}</span> <span className={"note" + (c.state === "failed" || c.state === "no_gateway" ? " warn" : "")}>{STATE[c.state] ?? c.state}: {c.why}</span></div>
                ))}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {byCluster.size > 0 && (
        <table className="set-own set-na">
          <thead><tr><th>Cluster</th>{KINDS.map((k) => <th key={k.id}>{k.label}</th>)}</tr></thead>
          <tbody>
            {[...byCluster.keys()].sort().map((c) => (
              <tr key={c}>
                <td className="mono">{c}</td>
                {KINDS.map((k) => {
                  const f = byCluster.get(c)!.get(k.id);
                  return <td key={k.id} title={f?.why}>{f ? (f.source ? FEED[f.source] ?? f.source : <span className="note">none</span>) : <span className="note">none</span>}{f?.why && <div className="note">{f.why}</div>}</td>;
                })}
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

const k = (c: string, s = "") => c + "\u0000" + s;
const toSet = (l: NetAppExclude[]) => new Set(l.map((e) => k(e.cluster, e.svm ?? "")));
function toList(set: Set<string>): NetAppExclude[] {
  const out: NetAppExclude[] = [];
  for (const x of set) {
    const [cluster, svm] = x.split("\u0000");
    if (svm && set.has(k(cluster))) continue; // the whole cluster is out already
    out.push(svm ? { cluster, svm } : { cluster });
  }
  return out.sort((a, b) => a.cluster.localeCompare(b.cluster) || (a.svm ?? "").localeCompare(b.svm ?? ""));
}

export function NetAppTab({ exclude, ro, save, reset, Bar }: {
  exclude: NetAppExclude[]; ro: boolean; save: (v: NetAppExclude[]) => Promise<boolean>; reset: ReactNode;
  Bar: (p: { dirty: boolean; busy: boolean; onSave: () => void; onDiscard: () => void; what: string }) => ReactNode;
}) {
  const found = useQuery({ queryKey: ["netapp-found"], queryFn: ({ signal }) => api<Found>("/api/settings/netapp", signal), staleTime: 60_000 });
  const server = useMemo(() => toList(toSet(exclude)), [exclude]);
  const [d, setD] = useState<Set<string>>(() => toSet(server));
  const [busy, setBusy] = useState(false);
  const [q, setQ] = useState("");
  const [open, setOpen] = useState<Set<string>>(new Set());
  useEffect(() => setD(toSet(server)), [server]);
  const draft = toList(d);
  const dirty = JSON.stringify(draft) !== JSON.stringify(server);
  useUnsaved("netapp", dirty);

  const clusters = found.data?.clusters ?? [];
  const ql = q.trim().toLowerCase();
  const hit = (c: Cluster) => !ql || c.name.toLowerCase().includes(ql) || (c.datacenter ?? "").toLowerCase().includes(ql) || c.svms.some((s) => s.name.toLowerCase().includes(ql));
  const shown = clusters.filter(hit);
  const toggle = (key: string, on: boolean) => {
    const n = new Set(d);
    if (on) n.delete(key); else n.add(key);
    setD(n);
  };
  const outC = draft.filter((e) => !e.svm).length, outS = draft.length - outC;

  return (
    <>
      <Feeds feeds={found.data?.feeds ?? []} addresses={found.data?.addresses ?? []} />
      <section className="pn">
        <div className="ph">
          <h2>NetApp clusters {!found.isPending && <span className="count">{num(clusters.length)} cluster{clusters.length === 1 ? "" : "s"}</span>}{draft.length > 0 && <span className="count warn">{outC} cluster{outC === 1 ? "" : "s"}, {outS} SVM{outS === 1 ? "" : "s"} left out</span>}</h2>
          <div className="tools">
            {reset}
            <input className="inp sm" type="search" placeholder="Find cluster or SVM" aria-label="Find cluster or SVM" value={q} onChange={(e) => setQ(e.target.value)} />
          </div>
        </div>
        <p className="note pad">Untick a cluster or SVM to leave it out: no paths, numbers, diagnosis or capacity for it, from any source (Harvest, the cluster itself, Unified Manager, Console). SANset stops asking the cluster, Unified Manager and Console for it; Harvest is not changed.</p>
        {found.isPending ? <span className="skel" style={{ height: 120 }} />
          : found.isError ? <p className="empty">Could not read the list: {(found.error as Error).message}</p>
          : clusters.length === 0 ? <p className="empty">{found.data?.error ?? "Harvest reports no NetApp clusters."}</p> : (
            <>
              {found.data?.error && <p className="note pad warn">{found.data.error}</p>}
              <table className="set-own set-na">
                <thead><tr><th>Watch</th><th>Cluster / SVM</th><th>Harvest datacenter</th><th className="n">SVMs</th><th className="n">Volumes</th><th className="n">LUNs</th></tr></thead>
                <tbody>
                  {shown.map((c) => {
                    const cOn = !d.has(k(c.name));
                    const isOpen = open.has(c.name) || (ql !== "" && !c.name.toLowerCase().includes(ql));
                    const svmsOut = c.svms.filter((s) => d.has(k(c.name, s.name))).length;
                    return [
                      <tr key={c.name} className={cOn ? "" : "off"}>
                        <td><input type="checkbox" checked={cOn} disabled={ro} aria-label={`Watch cluster ${c.name}`} onChange={(e) => toggle(k(c.name), e.target.checked)} /></td>
                        <td>
                          <button type="button" className="linkish" aria-expanded={isOpen} onClick={() => { const n = new Set(open); if (n.has(c.name)) n.delete(c.name); else n.add(c.name); setOpen(n); }}>
                            {isOpen ? "▾" : "▸"} <b className="mono">{c.name}</b>
                          </button>
                          {c.missing && <span className="note"> not in Harvest now</span>}
                          {cOn && svmsOut > 0 && <span className="note"> {svmsOut} SVM{svmsOut === 1 ? "" : "s"} left out</span>}
                        </td>
                        <td className="muted">{c.datacenter || "–"}</td>
                        <td className="n">{num(c.svms.length)}</td>
                        <td className="n">{num(c.volumes)}</td>
                        <td className="n">{num(c.luns)}</td>
                      </tr>,
                      ...(isOpen ? c.svms.filter((s) => !ql || c.name.toLowerCase().includes(ql) || s.name.toLowerCase().includes(ql)).map((s) => {
                        const sOn = cOn && !d.has(k(c.name, s.name));
                        return (
                          <tr key={c.name + "/" + s.name} className={`sub${sOn ? "" : " off"}`}>
                            <td><input type="checkbox" checked={sOn} disabled={ro || !cOn} aria-label={`Watch SVM ${s.name} on ${c.name}`} onChange={(e) => toggle(k(c.name, s.name), e.target.checked)} /></td>
                            <td className="mono">{s.name}{s.missing && <span className="note"> not in Harvest now</span>}</td>
                            <td />
                            <td />
                            <td className="n">{num(s.volumes)}</td>
                            <td className="n">{num(s.luns)}</td>
                          </tr>
                        );
                      }) : []),
                    ];
                  })}
                </tbody>
              </table>
              {shown.length === 0 && <p className="empty">Nothing matches “{q}”.</p>}
            </>
          )}
      </section>
      <Bar dirty={dirty} busy={busy} what={`${outC} cluster${outC === 1 ? "" : "s"} and ${outS} SVM${outS === 1 ? "" : "s"} left out`}
        onDiscard={() => setD(toSet(server))}
        onSave={async () => { setBusy(true); await save(draft); setBusy(false); }} />
    </>
  );
}
