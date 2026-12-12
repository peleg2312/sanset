import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, objLink, type VMStat } from "../api";
import { hostAriaQ } from "../queries";

// The ESXi host page's "VMs on this host": every VM, its datastore, RDMs, load and latency
// against its own normal, slowest first. Stats from GET /api/vmstats (Aria or vCenter),
// up to 200 VMs per call. CPU ready per VM from the host's aria-paths answer (the same
// cache as the Paths tab): high ready on one VM with the host not busy is that VM's own CPU limit.

type HostVM = { Name: string; Datastore: string; DatastoreNAA?: string; RDMs: number; FC?: boolean };
type Col = "name" | "ds" | "rdms" | "iops" | "iopsmax" | "mbps" | "ready" | "lat" | "x";

async function loadVMStats(vc: string, names: string[], signal?: AbortSignal): Promise<Record<string, VMStat>> {
  const out: Record<string, VMStat> = {};
  for (let i = 0; i < names.length; i += 200) {
    const part = names.slice(i, i + 200);
    const r = await api<Record<string, VMStat>>(`/api/vmstats?${part.map((n) => `vm=${enc(`${vc}/${n}`)}`).join("&")}`, signal);
    for (const n of part) {
      const s = r[`${vc}/${n}`];
      if (s) out[n] = s;
    }
  }
  return out;
}

const SLOW = 5;

/** MB/s from bytes per second: one decimal under 10 MB/s, thousands separated above. */
export function mbpsCell(bps: number): string {
  const mb = bps / 1e6;
  return mb < 10 ? mb.toFixed(1) : num(Math.round(mb));
}

export function HostVMs({ vc, host, vms }: { vc: string; host?: string; vms: HostVM[] }) {
  const names = useMemo(() => vms.map((v) => v.Name).sort(), [vms]);
  const st = useQuery({ queryKey: ["hostvmstats", vc, names], queryFn: ({ signal }) => loadVMStats(vc, names, signal), enabled: names.length > 0, staleTime: 60_000, retry: false });
  const aq = useQuery({ ...hostAriaQ(vc, host ?? ""), enabled: !!host && names.length > 0 });
  const ready = aq.data?.VMReady;
  const [sort, setSort] = useState<{ c: Col; desc: boolean }>({ c: "lat", desc: true });
  const [filter, setFilter] = useState("");
  const [more, setMore] = useState(30);
  const stat = (n: string) => st.data?.[n];
  const val = (v: HostVM, c: Col): number | string => {
    const s = stat(v.Name);
    switch (c) {
      case "name": return v.Name;
      case "ds": return v.Datastore;
      case "rdms": return v.RDMs;
      case "iops": return s?.IOPS ?? -1;
      case "iopsmax": return s?.IOPSMax ?? -1;
      case "mbps": return s?.Bps ?? -1;
      case "ready": return ready?.[v.Name] ?? -1;
      case "lat": return s?.Write ?? -1;
      case "x": return s?.Write != null && s?.WriteNormal ? s.Write / s.WriteNormal : -1;
    }
  };
  const rows = useMemo(() => {
    const f = filter.toLowerCase();
    const r = vms.filter((v) => !f || v.Name.toLowerCase().includes(f) || v.Datastore.toLowerCase().includes(f));
    return [...r].sort((a, b) => {
      const x = val(a, sort.c), y = val(b, sort.c);
      const d = typeof x === "number" && typeof y === "number" ? x - y : String(x).localeCompare(String(y));
      return sort.desc ? -d : d;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [vms, filter, sort, st.data, ready]);
  const slow = vms.filter((v) => (stat(v.Name)?.Write ?? 0) >= SLOW).length;
  const th = (c: Col, label: string, n = false, title?: string) => (
    <th className={n ? "n" : undefined} title={title} aria-sort={sort.c === c ? (sort.desc ? "descending" : "ascending") : undefined}>
      <button type="button" className="linkish" onClick={() => setSort({ c, desc: sort.c === c ? !sort.desc : n })}>{label}{sort.c === c ? (sort.desc ? " ▾" : " ▴") : ""}</button>
    </th>
  );
  return (
    <section className="pn" aria-labelledby="h-hvms">
      <div className="ph">
        <h2 id="h-hvms">VMs on this host <span className="count">{num(vms.length)}{st.data && slow ? `, ${num(slow)} slow now` : ""}</span></h2>
        <div className="tools">{vms.length > 10 && <input className="inp" placeholder="Filter VMs or datastores" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Filter VMs" />}</div>
      </div>
      <div className="scroll">
        <table>
          <thead><tr>
            {th("name", "VM")}{th("ds", "Datastore")}{th("rdms", "RDMs", true, "Raw device mappings: LUNs the VM uses directly")}
            {th("iops", "IOPS", true, "Read + write, 15-minute average (Aria or vCenter)")}{th("iopsmax", "IOPS max", true, "Read + write, the highest of the same 15 minutes (Aria's worst 20 s, else the highest 5-minute average)")}{th("mbps", "MB/s", true, "Read + write, 15-minute average")}
            {ready && th("ready", "CPU ready", true, "Time the VM waited for a physical CPU, 15-minute average (Aria). High on one VM with the host not busy: its own CPU limit")}
            {th("lat", "Write latency", true, "What the VM feels, 15-minute average")}{th("x", "vs its normal", true, "Write latency now divided by its 4-week normal")}
          </tr></thead>
          <tbody>
            {rows.slice(0, more).map((v) => {
              const s = stat(v.Name);
              const w = s?.Write;
              const x = w != null && s?.WriteNormal ? w / s.WriteNormal : null;
              const tone = w != null && w >= SLOW ? (x != null && x >= 2 ? "crit" : "warn") : undefined;
              return (
                <tr key={v.Name} className={tone === "crit" ? "hot" : undefined}>
                  <td><Link to={`/vms/${enc(vc)}/${enc(v.Name)}`}>{v.Name}</Link></td>
                  <td>{v.Datastore ? <Link to={objLink("datastore", { vc, name: v.Datastore })} title="Open the datastore">{v.Datastore}</Link> : <span className="muted">none</span>}</td>
                  <td className="n">{v.RDMs ? num(v.RDMs) : <span className="muted">0</span>}</td>
                  <td className="n">{s?.IOPS != null ? num(Math.round(s.IOPS)) : st.isPending ? "…" : <span className="muted">–</span>}</td>
                  <td className="n">{s?.IOPSMax != null ? num(Math.round(s.IOPSMax)) : st.isPending ? "…" : <span className="muted">–</span>}</td>
                  <td className="n">{s?.Bps != null ? mbpsCell(s.Bps) : st.isPending ? "…" : <span className="muted">–</span>}</td>
                  {ready && <td className="n">{ready[v.Name] != null ? <span className={ready[v.Name] >= 10 ? "crit" : ready[v.Name] >= 5 ? "warn" : undefined}>{ready[v.Name].toFixed(1)}%</span> : <span className="muted">–</span>}</td>}
                  <td className="n"><span className={tone}>{w != null ? `${w.toFixed(1)} ms` : st.isPending ? "…" : "–"}</span></td>
                  <td className="n">{x != null ? <span className={x >= 2 && tone ? "crit" : x >= 1.5 ? "warn" : "muted"} title={`Normal ${s?.WriteNormal?.toFixed(1)} ms`}>×{x.toFixed(1)}</span> : <span className="muted">–</span>}</td>
                </tr>
              );
            })}
            {!rows.length && <tr><td colSpan={ready ? 9 : 8} className="muted">{vms.length ? "No VM matches." : "No VMs on this host."}</td></tr>}
          </tbody>
        </table>
      </div>
      {rows.length > more && <div className="st-foot"><span>{num(more)} of {num(rows.length)}</span><button type="button" className="more" onClick={() => setMore(more + 100)}>Show more</button></div>}
    </section>
  );
}
