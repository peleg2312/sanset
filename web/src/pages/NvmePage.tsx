// NVMe-oF: the subsystems ESXi hosts connect to (by NQN), and their paths with the ANA state.
// GET /api/nvme/subsystems and /api/nvme/paths; docs/nvme-paths.md.
import "./storage.css";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, num, nvmeTransport, qs, type NVMeSubsystem } from "../api";
import { Purpose } from "../components/Purpose";
import { useUrlState } from "../components/urlState";
import { Chips } from "../components/Chips";
import { FilterInput } from "../components/FilterInput";
import { Failed, Loading } from "../components/Status";
import { NvmePaths, clipNQN } from "../components/NvmePaths";
import { Answer } from "../components/Answer";

const VENDOR: Record<string, string> = { netapp: "NetApp", powermax: "PowerMax", powerflex: "PowerFlex", vast: "VAST" };

export function NvmePage() {
  const [f, set] = useUrlState({ q: "", nqn: "", state: "", transport: "" });
  const subs = useQuery({
    queryKey: ["nvme-subs", f.q],
    queryFn: ({ signal }) => api<NVMeSubsystem[]>(`/api/nvme/subsystems${qs({ q: f.q })}`, signal),
    placeholderData: keepPreviousData,
  });
  if (subs.isError && !subs.data) return <Failed error={subs.error} onRetry={() => subs.refetch()} />;
  const all = subs.data ?? [];
  const down = all.reduce((s, x) => s + x.Down, 0);
  const tcp = all.filter((x) => (x.Transports ?? []).includes("tcp")).length;
  const params = { nqn: f.nqn, state: f.state, transport: f.transport };
  return (
    <div>
      <h1>NVMe paths<small>{subs.data ? `${num(all.length)} subsystem${all.length === 1 ? "" : "s"}` : "…"}</small></h1>
      <Purpose />
      {!subs.data ? <Loading what="NVMe subsystems" /> : !all.length && !f.q ? (
        <section className="pn"><p className="note">No ESXi host lists an NVMe-oF controller. SANset reads them from vCenter (nvmeTopology, vSphere 7 and later) and from the kuparashit esx exports.</p></section>
      ) : (
        <>
          {!f.q && (
            <Answer tone={down ? "warn" : "ok"} headline={down ? <><button type="button" className="linkish" onClick={() => set({ state: "inaccessible", nqn: "" })}>{num(down)} NVMe path{down === 1 ? " is" : "s are"} inaccessible</button>: the host lost that controller for the namespace.</> : <>Every NVMe path that has a state is usable.</>}
              lines={[{ label: "What this shows", body: <>Each subsystem ESXi hosts connect to, named by its NQN. {tcp ? `${num(tcp)} use NVMe/TCP: those paths have no HBA, FI or switch, so fabric failures do not cut them. ` : ""}NVMe/FC paths use the same HBAs and zoning as SCSI.</> }]} />
          )}
          <section className="pn">
            <div className="ph"><h2>Subsystems<span className="count">{num(all.length)}</span></h2>
              <FilterInput className="input sm" value={f.q} onCommit={(v) => set({ q: v })} placeholder="NQN, subsystem or array" aria-label="Filter subsystems" /></div>
            <div className="scroll">
              <table className="st-tbl">
                <thead><tr><th>Subsystem</th><th>Array</th><th>Transport</th><th className="n">Hosts</th><th className="n">Namespaces</th><th className="n">Paths</th><th>Path state</th></tr></thead>
                <tbody>
                  {all.map((s) => (
                    <tr key={s.NQN} className={f.nqn === s.NQN ? "sel" : undefined}>
                      <td title={s.NQN}><button type="button" className="linkish" onClick={() => set({ nqn: f.nqn === s.NQN ? "" : s.NQN })}>{s.ID || clipNQN(s.NQN)}</button><span className="sub mono">{clipNQN(s.NQN)}</span></td>
                      <td>{s.Array || <span className="muted">not linked</span>}<span className="sub">{VENDOR[s.Vendor] ?? (s.Vendor || "vendor not known")}</span></td>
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
          <section className="pn">
            <div className="ss-bar">
              <Chips label="State" value={f.state} onChange={(v) => set({ state: v })} options={[{ value: "problem", label: "Not optimized" }, { value: "inaccessible", label: "Inaccessible" }, { value: "optimized", label: "Optimized" }]} />
              <Chips label="Transport" value={f.transport} onChange={(v) => set({ transport: v })} options={[{ value: "tcp", label: "NVMe/TCP" }, { value: "fc", label: "NVMe/FC" }]} />
              {f.nqn && <button type="button" className="btn sm" onClick={() => set({ nqn: "" })}>Every subsystem</button>}
            </div>
          </section>
          <NvmePaths params={params} title={f.nqn ? "Paths to this subsystem" : "Paths"} empty="No path matches." />
        </>
      )}
    </div>
  );
}
