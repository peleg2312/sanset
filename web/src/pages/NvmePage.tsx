// NVMe-oF: the subsystems ESXi hosts connect to (by NQN), and their paths with the ANA state.
// GET /api/nvme/subsystems and /api/nvme/paths; docs/nvme-paths.md.
import "./storage.css";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { api, enc, num, nvmeTransport, qs, type NVMeSubsystem } from "../api";
import { ArrayLink } from "../components/ArrayLink";
import { Purpose } from "../components/Purpose";
import { useUrlState } from "../components/urlState";
import { Chips } from "../components/Chips";
import { FilterInput } from "../components/FilterInput";
import { Failed, Loading } from "../components/Status";
import { NvmePaths, clipNQN } from "../components/NvmePaths";
import { Answer } from "../components/Answer";

/** A host whose NVMe namespaces are on one usable controller or none (GET /api/nvme/hosts). */
type NVMeHost = { VC: string; Host: string; Cluster: string; Namespaces: number; OneCtrl: number; NoCtrl: number; Lost: number; LostTargets: string[] | null; Transports: string[] | null };

/** "4 of 4 namespaces on one controller", "2 of 6 with no controller". */
function hostLine(h: NVMeHost): string {
  const parts: string[] = [];
  if (h.NoCtrl) parts.push(`${num(h.NoCtrl)} of ${num(h.Namespaces)} namespace${h.Namespaces === 1 ? "" : "s"} with no usable controller`);
  if (h.OneCtrl) parts.push(`${num(h.OneCtrl)}${h.NoCtrl ? "" : ` of ${num(h.Namespaces)}`} namespace${(h.NoCtrl ? h.OneCtrl : h.Namespaces) === 1 ? "" : "s"} on one controller only`);
  return parts.join(", ");
}

/** Hosts with no NVMe redundancy, one line each: the impact, not the path count. */
function NoRedundancy({ hosts, total }: { hosts: NVMeHost[]; total: number }) {
  if (!total) return null;
  return (
    <section className="pn" aria-label="Hosts without NVMe redundancy">
      <div className="ph"><h2>Hosts without NVMe redundancy<span className="count">{num(total)}</span></h2>
        <span className="note">One more failure (a NIC, a target port, a controller) and these namespaces go offline on the host.</span></div>
      <div className="scroll">
        <table className="st-tbl">
          <thead><tr><th>Host</th><th>Namespaces</th><th>Why</th><th>Transport</th></tr></thead>
          <tbody>
            {hosts.map((h) => (
              <tr key={h.VC + "/" + h.Host} className="hot">
                <td><Link to={`/hosts/${enc(h.VC)}/${enc(h.Host)}`}>{h.Host}</Link><span className="sub">{h.Cluster || h.VC}</span></td>
                <td><b className={h.NoCtrl ? "crit" : "warn"}>{hostLine(h)}</b></td>
                <td>{h.Lost ? <>lost {(h.LostTargets ?? []).length ? <span className="mono">{(h.LostTargets ?? []).join(", ")}</span> : "a controller"}{" "}
                  <Link to={`/nvme${qs({ state: "inaccessible" })}`} className="note">see paths</Link></> : <span className="note">set up with one controller</span>}</td>
                <td>{(h.Transports ?? []).map(nvmeTransport).join(", ") || "–"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {total > hosts.length && <p className="note pb">The worst {num(hosts.length)} of {num(total)} shown.</p>}
    </section>
  );
}

const VENDOR: Record<string, string> = { netapp: "NetApp", powermax: "PowerMax", powerflex: "PowerFlex", vast: "VAST" };

export function NvmePage() {
  const [f, set] = useUrlState({ q: "", nqn: "", state: "", transport: "" });
  const subs = useQuery({
    queryKey: ["nvme-subs", f.q],
    queryFn: ({ signal }) => api<NVMeSubsystem[]>(`/api/nvme/subsystems${qs({ q: f.q })}`, signal),
    placeholderData: keepPreviousData,
  });
  const hostsQ = useQuery({
    queryKey: ["nvme-hosts"],
    queryFn: ({ signal }) => api<{ Rows: NVMeHost[]; Total: number }>(`/api/nvme/hosts${qs({ limit: 50 })}`, signal),
    staleTime: 60_000,
  });
  const weak = hostsQ.data?.Rows ?? [];
  const nWeak = hostsQ.data?.Total ?? 0;
  if (subs.isError && !subs.data) return <Failed error={subs.error} onRetry={() => subs.refetch()} />;
  const all = subs.data ?? [];
  const down = all.reduce((s, x) => s + x.Down, 0);
  const tcp = all.filter((x) => (x.Transports ?? []).includes("tcp")).length;
  const params = { nqn: f.nqn, state: f.state, transport: f.transport };
  const filtered = !!(f.nqn || f.state || f.transport);
  return (
    <div className="nv-page">
      <h1>NVMe paths<small>{subs.data ? `${num(all.length)} subsystem${all.length === 1 ? "" : "s"}` : "…"}</small></h1>
      <Purpose />
      {!subs.data ? <Loading what="NVMe subsystems" /> : !all.length && !f.q ? (
        <section className="pn"><p className="note">No ESXi host lists an NVMe-oF controller. SANset reads them from vCenter (nvmeTopology, vSphere 7 and later) and from the kuparashit esx exports.</p></section>
      ) : (
        <>
          {!f.q && (
            <Answer tone={nWeak ? "warn" : down ? "warn" : "ok"}
              headline={nWeak === 1 && weak[0]
                ? <><Link to={`/hosts/${enc(weak[0].VC)}/${enc(weak[0].Host)}`}>{weak[0].Host}</Link> has no NVMe redundancy: {hostLine(weak[0])}{(weak[0].LostTargets ?? []).length ? <> (lost {(weak[0].LostTargets ?? []).join(", ")})</> : null}.</>
                : nWeak ? <>{num(nWeak)} hosts have no NVMe redundancy: some namespaces are on one controller or none (list below).</>
                : down ? <><button type="button" className="linkish" onClick={() => set({ state: "inaccessible", nqn: "" })}>{num(down)} NVMe path{down === 1 ? " is" : "s are"} inaccessible</button>, but every namespace still has a second controller.</>
                : <>Every NVMe path that has a state is usable.</>}
              lines={[
                ...(down && nWeak ? [{ label: "Paths", body: <><button type="button" className="linkish" onClick={() => set({ state: "inaccessible", nqn: "" })}>{num(down)} NVMe path{down === 1 ? " is" : "s are"} inaccessible</button>: the host lost that controller for the namespace.</> }] : []),
                { label: "What this shows", body: <>Each subsystem ESXi hosts connect to, named by its NQN. {tcp ? `${num(tcp)} ${tcp === 1 ? "uses" : "use"} NVMe/TCP: those paths have no HBA, FI or switch, so fabric failures do not cut them. ` : ""}NVMe/FC paths use the same HBAs and zoning as SCSI.</> }]} />
          )}
          {!f.q && <NoRedundancy hosts={weak} total={nWeak} />}
          <section className="pn">
            <div className="ph"><h2>Subsystems<span className="count">{num(all.length)}</span></h2>
              <FilterInput className="inp search sm nv-q" value={f.q} onCommit={(v) => set({ q: v })} placeholder="NQN, subsystem or array" aria-label="Filter subsystems" /></div>
            <div className="scroll">
              <table className="st-tbl">
                <thead><tr><th>Subsystem</th><th>Array</th><th>Transport</th><th className="n">Hosts</th><th className="n">Namespaces</th><th className="n">Paths</th><th>Path state</th></tr></thead>
                <tbody>
                  {all.map((s) => (
                    <tr key={s.NQN} className={f.nqn === s.NQN ? "sel" : undefined}>
                      <td title={s.NQN}><button type="button" className="linkish" onClick={() => set({ nqn: f.nqn === s.NQN ? "" : s.NQN })}>{s.ID || clipNQN(s.NQN)}</button><span className="sub mono">{clipNQN(s.NQN)}</span></td>
                      <td>{s.Array ? <ArrayLink name={s.Array} platform={s.Vendor || undefined} /> : <span className="muted">not linked</span>}<span className="sub">{VENDOR[s.Vendor] ?? (s.Vendor || "vendor not known")}</span></td>
                      <td>{(s.Transports ?? []).map(nvmeTransport).join(", ") || "–"}</td>
                      <td className="n">{num(s.Hosts)}</td>
                      <td className="n">{num(s.Namespaces)}{s.Unlinked ? <span className="sub" title="No array source knows these devices">{num(s.Unlinked)} not linked</span> : null}</td>
                      <td className="n">{num(s.Paths)}</td>
                      <td>
                        {s.Down ? <span className="tag crit">{num(s.Down)} inaccessible</span> : null} {s.Optimized ? <span className="tag ok">{num(s.Optimized)} optimized</span> : null}{" "}
                        {s.NonOpt ? <span className="tag info">{num(s.NonOpt)} non-optimized</span> : null} {s.NoState ? <span className="tag info">{num(s.NoState)} not given</span> : null}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
          {filtered ? (
            <>
              <section className="pn">
                <div className="ss-bar">
                  <Chips label="State" value={f.state} onChange={(v) => set({ state: v })} options={[{ value: "problem", label: "Not optimized" }, { value: "inaccessible", label: "Inaccessible" }, { value: "optimized", label: "Optimized" }]} />
                  <Chips label="Transport" value={f.transport} onChange={(v) => set({ transport: v })} options={[{ value: "tcp", label: "NVMe/TCP" }, { value: "fc", label: "NVMe/FC" }]} />
                  {f.nqn && <button type="button" className="btn sm" onClick={() => set({ nqn: "" })}>Every subsystem</button>}
                </div>
              </section>
              <NvmePaths params={params} title={f.nqn ? "Paths to this subsystem" : "Paths"} empty="No path matches." />
            </>
          ) : (
            // Healthy paths are many and say little: folded until asked for (a filter opens them).
            <details className="pn nv-all">
              <summary className="ph"><h2>Every path<span className="count">{num(all.reduce((t, x) => t + x.Paths, 0))}</span></h2>
                <span className="note">Pick a subsystem, or <button type="button" className="linkish" onClick={(e) => { e.preventDefault(); set({ state: "problem" }); }}>only paths that are not optimized</button>.</span></summary>
              <section className="pn">
                <div className="ss-bar">
                  <Chips label="State" value={f.state} onChange={(v) => set({ state: v })} options={[{ value: "problem", label: "Not optimized" }, { value: "inaccessible", label: "Inaccessible" }, { value: "optimized", label: "Optimized" }]} />
                  <Chips label="Transport" value={f.transport} onChange={(v) => set({ transport: v })} options={[{ value: "tcp", label: "NVMe/TCP" }, { value: "fc", label: "NVMe/FC" }]} />
                </div>
              </section>
              <NvmePaths params={params} title="Paths" empty="No path matches." />
            </details>
          )}
        </>
      )}
    </div>
  );
}
