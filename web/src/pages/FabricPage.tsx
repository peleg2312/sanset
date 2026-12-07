import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, num, type FabricOverview, type SwitchDetail } from "../api";
import { Failed, Loading } from "../components/Status";

function when(iso: string): string {
  const d = new Date(iso);
  return isNaN(d.getTime()) || d.getFullYear() < 2000 ? "unknown" : d.toLocaleString();
}

function FabricTag({ f }: { f: string }) {
  return <span className={`tag ${f === "B" ? "lane-b" : "lane-a"}`}>fabric {f || "?"}</span>;
}

// FabricList shows every polled MDS switch, fabric A first.
export function FabricList() {
  const q = useQuery({ queryKey: ["fabric"], queryFn: ({ signal }) => api<FabricOverview>("/api/fabric", signal) });
  if (q.isPending) return <Loading what="switches" />;
  if (q.isError) return <Failed error={q.error} />;
  const sw = q.data.Switches ?? [];
  const fis = q.data.FIs ?? [];
  return (
    <>
      <h1 style={{ marginBottom: 12 }}>Fabrics and zones</h1>
      <section className="pn">
        <div className="ph"><h2>Switches</h2><span className="note">{num(sw.length)} polled</span></div>
        {sw.length === 0 ? <div className="pb muted">No MDS switch is configured yet (sources of type mds).</div> : (
          <table>
            <thead><tr><th>Switch</th><th>Fabric</th><th className="n">Ports up</th><th className="n">Logins</th><th className="n">ESXi HBAs</th><th>Zones read</th><th>Inventory from</th><th>Maintenance</th></tr></thead>
            <tbody>
              {sw.map((s) => (
                <tr key={s.Name}>
                  <td><Link to={`/fabric/${enc(s.Name)}`}>{s.Name}</Link></td>
                  <td><FabricTag f={s.Fabric} /></td>
                  <td className="n">{num(s.PortsUp)} / {num(s.Ports)}</td>
                  <td className="n">{num(s.Logins)}</td>
                  <td className="n">{num(s.HostHBAs)}</td>
                  <td>{s.ZonesRead ? "yes" : <span className="muted">no</span>}</td>
                  <td className="muted">{when(s.Collected)}</td>
                  <td><Link to={`/impact?kind=switch&value=${enc(s.Name)}`}>What breaks if it goes down</Link></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
      <section className="pn" style={{ marginTop: 16 }}>
        <div className="ph"><h2>Fabric interconnects</h2><span className="note">{num(fis.length)}</span></div>
        {fis.length === 0 ? <div className="pb muted">No UCS domain is configured yet (sources of type ucs).</div> : (
          <table>
            <thead><tr><th>Domain</th><th>FI</th><th className="n">vHBAs</th><th className="n">ESXi HBAs</th><th className="n">FC uplinks up</th><th>Maintenance</th></tr></thead>
            <tbody>
              {fis.map((f) => (
                <tr key={f.Domain + f.Side}>
                  <td>{f.Domain}</td>
                  <td>FI-{f.Side}</td>
                  <td className="n">{num(f.VHBAs)}</td>
                  <td className="n">{num(f.ESXiHBAs)}</td>
                  <td className="n">{f.UplinksUp < f.Uplinks ? <span className="tag warn">{num(f.UplinksUp)} / {num(f.Uplinks)}</span> : `${num(f.UplinksUp)} / ${num(f.Uplinks)}`}</td>
                  <td><Link to={`/impact?kind=fi&value=${enc(`${f.Domain}/${f.Side}`)}`}>What breaks if it reboots</Link></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
      {sw.length > 0 && (
        <p className="note" style={{ marginTop: 10 }}>
          Whole fabric: <Link to="/impact?kind=fabric&value=A">fabric A down</Link>, <Link to="/impact?kind=fabric&value=B">fabric B down</Link>.
        </p>
      )}
    </>
  );
}

// SwitchPage lists a switch's ports and who is logged in on each.
export function SwitchPage() {
  const { name = "" } = useParams();
  const q = useQuery({ queryKey: ["switch", name], queryFn: ({ signal }) => api<SwitchDetail>(`/api/fabric/${enc(name)}`, signal) });
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const ports = d.PortList ?? [];
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><Link to="/fabric">Fabrics and zones</Link> / <span>{d.Name}</span></nav>
      <section className="pn pb" style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div style={{ display: "flex", gap: 12, alignItems: "center" }}><h1>{d.Name}</h1><FabricTag f={d.Fabric} /></div>
        <div className="facts">
          <div><small>Ports up</small><b>{num(d.PortsUp)} / {num(d.Ports)}</b></div>
          <div><small>Logins</small><b>{num(d.Logins)}</b></div>
          <div><small>ESXi HBAs</small><b>{num(d.HostHBAs)}</b></div>
          <div><small>Inventory from</small><b>{when(d.Collected)}</b></div>
        </div>
        <div><Link className="btn" to={`/impact?kind=switch&value=${enc(d.Name)}`}>What breaks if this switch goes down</Link></div>
      </section>
      <section className="pn">
        <div className="ph"><h2>Ports</h2><span className="note">{num(ports.length)}</span></div>
        <table>
          <thead><tr><th>Port</th><th>State</th><th>Speed</th><th className="n">VSAN</th><th>Logged in</th><th /></tr></thead>
          <tbody>
            {ports.map((p) => (
              <tr key={p.Port}>
                <td className="mono">{p.Port}</td>
                <td>{["up", "trunking"].includes(p.State.toLowerCase()) ? p.State : <span className="muted">{p.State || "unknown"}</span>}</td>
                <td>{p.Speed}</td>
                <td className="n">{p.VSAN || ""}</td>
                <td>
                  {(p.Logins ?? []).length === 0 ? <span className="muted">none</span> : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
                      {(p.Logins ?? []).slice(0, 8).map((l) => (
                        <span key={l.WWPN}>
                          <span className="mono">{l.WWPN}</span>{" "}
                          {l.Host ? <Link to={`/hosts/${enc(l.VC)}/${enc(l.Host)}`}>{l.Host}</Link> : <span className="muted">not an ESXi HBA</span>}
                          {l.Zones === 0 && <span className="tag warn" style={{ marginLeft: 6 }}>no zone</span>}
                        </span>
                      ))}
                      {(p.Logins ?? []).length > 8 && <span className="muted">and {(p.Logins ?? []).length - 8} more</span>}
                    </div>
                  )}
                </td>
                <td>{(p.Logins ?? []).length > 0 && <Link to={`/impact?kind=port&value=${enc(`${d.Name}/${p.Port}`)}`}>Impact</Link>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </>
  );
}
