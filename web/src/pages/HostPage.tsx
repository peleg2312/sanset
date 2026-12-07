import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { api, enc, issueText, num, type HBAHop, type HostDetail } from "../api";
import { Failed, Loading } from "../components/Status";

type HBAState = { hop: HBAHop; ok: boolean; why: string };

function hbaState(hop: HBAHop): HBAState {
  if (!hop.Switch) return { hop, ok: false, why: "Not logged in to any polled switch" };
  if (hop.Zones === 0) return { hop, ok: false, why: "Logged in, but in no active zone" };
  return { hop, ok: true, why: "Yes" };
}

export function HostPage() {
  const { vc = "", name = "" } = useParams();
  const [allVMs, setAllVMs] = useState(false);
  const q = useQuery({ queryKey: ["host", vc, name], queryFn: ({ signal }) => api<HostDetail>(`/api/hosts/${enc(vc)}/${enc(name)}`, signal) });
  if (q.isPending) return <Loading what={name} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  // A logged-out HBA has no switch to tell its fabric; its UCS fabric interconnect side does.
  const hops = (d.WWPNs ?? [])
    .map((w) => (d.Fabric ?? []).find((f) => f.WWPN === w) ?? { WWPN: w, Fabric: "", Switch: "", Port: "", Zones: 0, UCSDomain: "", FISide: "", Profile: "" })
    .map((h) => (h.Fabric ? h : { ...h, Fabric: h.FISide }));
  const states = hops.map(hbaState);
  const working = states.filter((s) => s.ok);
  const fabrics = new Set(working.map((s) => s.hop.Fabric).filter(Boolean));
  const knownFabric = hops.some((h) => h.Switch);
  const blind = d.UsedLUNs - d.SeenLUNs;
  const broken = states.filter((s) => !s.ok);
  const ready = knownFabric && fabrics.size >= 2 && blind === 0 && working.length >= 2;
  const lost = ["A", "B"].filter((f) => !fabrics.has(f));
  const vms = d.VMList ?? [];
  const byDs = new Map<string, string[]>();
  for (const v of vms) byDs.set(v.Datastore || "no datastore", [...(byDs.get(v.Datastore || "no datastore") ?? []), v.Name]);
  const rdmVMs = vms.filter((v) => v.RDMs > 0);
  const profile = hops.find((h) => h.Profile)?.Profile;

  let headline = "";
  let text = "";
  if (!knownFabric) {
    headline = "Fabric state unknown.";
    text = "None of this host's HBAs log in to a polled switch, so SANset cannot tell whether a reboot keeps a path. Check that both fabrics are polled.";
  } else if (fabrics.size < 2) {
    headline = `Storage runs on fabric ${[...fabrics].join("") || "none"} only.`;
    text = `${broken.map((s) => s.hop.WWPN).join(", ")}: ${broken.map((s) => s.why.toLowerCase()).join("; ")}. Fabric ${lost.join(" and ")} has no working path, so one more failure stops storage for ${num(vms.length)} VMs. Fix the link first, then put the host into maintenance.`;
  } else if (blind > 0) {
    headline = `The host does not see ${num(blind)} device${blind > 1 ? "s" : ""} its VMs use.`;
    text = "Those VMs reach their disks through another host only, or not at all. Check masking on the array for this host's initiators before maintenance.";
  } else if (broken.length) {
    headline = `${broken.length} HBA${broken.length > 1 ? "s" : ""} down, both fabrics still up.`;
    text = "Storage survives a single failure, but redundancy is reduced. Fix it when you can.";
  }

  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb">
        <Link to="/vms?view=hosts">Hosts and VMs</Link> / <Link to={`/vms?view=hosts&cluster=${enc(d.Cluster)}`}>Cluster {d.Cluster}</Link> / <b>{d.Name}</b>
      </nav>
      <div className="pagehead">
        <div>
          <h1>{d.Name} is {ready ? "ready" : "not ready"} for maintenance</h1>
          <div className="ents" style={{ marginTop: 8 }}>
            <Link className="ent" to={`/vms?view=hosts&cluster=${enc(d.Cluster)}`}><small>Cluster</small><b>{d.Cluster}</b></Link>
            <Link className="ent" to={`/vms?view=hosts&vc=${enc(vc)}`}><small>vCenter</small><b>{d.VC}</b></Link>
            {d.FI && <span className="ent static"><small>UCS</small><b>{d.FI}</b></span>}
            {profile && <span className="ent static"><small>Service profile</small><b>{profile}</b></span>}
            <span className="fact">{num(d.LUNs)} LUNs seen, {num(vms.length)} VMs</span>
          </div>
        </div>
        <span className={`status ${ready ? "ok" : fabrics.size < 2 || blind ? "" : "warn"}`}>{ready ? "Both fabrics up" : fabrics.size < 2 ? "One fabric only" : "Check first"}</span>
      </div>
      <div style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
        <Link className="btn" to={`/impact?kind=host&value=${enc(`${d.VC}/${d.Name}`)}`}>Check impact of taking it down</Link>
        {broken[0]?.hop.Switch && <Link className="btn" to={`/fabric/${enc(broken[0].hop.Switch)}`}>Open {broken[0].hop.Switch}</Link>}
        {d.URL && <a className="btn" href={d.URL} rel="noreferrer">Open in vCenter</a>}
      </div>

      {headline && (
        <section className={`callout ${fabrics.size < 2 || blind ? "crit" : ""}`} aria-label="Readiness">
          <div><h2>{headline}</h2><p>{text}</p></div>
        </section>
      )}

      <div className="cols">
        <section className="pn" aria-labelledby="h-hba">
          <div className="ph"><h2 id="h-hba">Storage paths by fabric</h2><span className="note">Expected: an HBA on each fabric, logged in and zoned</span></div>
          <div className="scroll">
            <table>
              <thead><tr><th>Initiator</th><th>Fabric</th><th>Logged in</th><th>Through</th><th className="n">Paths</th></tr></thead>
              <tbody>
                {states.map(({ hop, ok, why }) => (
                  <tr key={hop.WWPN} className={ok ? undefined : "hot"}>
                    <td className="mono">{hop.WWPN}</td>
                    <td>{hop.Fabric ? <span className={`tag ${hop.Fabric === "B" ? "lane-b" : "lane-a"}`}>{hop.Fabric}</span> : "?"}</td>
                    <td>{ok ? "Yes" : <b className="crit">{why}</b>}</td>
                    <td>
                      {hop.UCSDomain ? <Link to={`/impact?kind=fi&value=${enc(`${hop.UCSDomain}/${hop.FISide}`)}`}>{hop.UCSDomain} FI-{hop.FISide}</Link> : null}
                      {hop.UCSDomain && hop.Switch ? ", " : ""}
                      {hop.Switch ? <><Link to={`/fabric/${enc(hop.Switch)}`}>{hop.Switch}</Link> {hop.Port}</> : null}
                      {!hop.UCSDomain && !hop.Switch && <span className="muted">unknown</span>}
                    </td>
                    <td className={`n ${ok ? "" : "crit"}`}><b>{num(ok ? d.SeenLUNs : 0)} of {num(d.UsedLUNs)}</b></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="pb note" style={{ margin: 0 }}>
            Paths count the {num(d.UsedLUNs)} devices this host's VMs use.
            {fabrics.size === 1 && ` Each of them has a path on fabric ${[...fabrics][0]} only.`}
            {blind > 0 && ` The host does not see ${num(blind)} of them.`}
          </p>
        </section>
        <section className="pn" aria-labelledby="h-vms">
          <div className="ph"><h2 id="h-vms">Running on this host</h2><span className="note">{num(vms.length)} VMs, {num(byDs.size)} datastores{rdmVMs.length ? `, ${rdmVMs.length} with RDMs` : ""}</span></div>
          <ul className="rows">
            {[...byDs].slice(0, allVMs ? undefined : 8).map(([ds, names]) => (
              <li key={ds}>
                <span>{names.slice(0, 6).map((n, i) => <span key={n}>{i ? ", " : ""}<Link to={`/vms/${enc(vc)}/${enc(n)}`}>{n}</Link></span>)}{names.length > 6 ? ` and ${names.length - 6} more` : ""}</span>
                <span className="note">{ds}</span>
              </li>
            ))}
            {!vms.length && <li><span className="muted">No VMs.</span><span /></li>}
          </ul>
          {byDs.size > 8 && <div className="pb" style={{ paddingTop: 0 }}><button type="button" className="linkish" onClick={() => setAllVMs(!allVMs)}>{allVMs ? "Show fewer" : `Show all ${byDs.size} datastores`}</button></div>}
        </section>
      </div>

      <section className="pn" aria-labelledby="h-before">
        <div className="ph"><h2 id="h-before">Before maintenance</h2></div>
        <ol className="pb" style={{ margin: 0, paddingLeft: 38, lineHeight: 1.7 }}>
          {fabrics.size < 2 && knownFabric && <li><b>Bring fabric {lost.join(" and ")} back.</b> {broken.map((s) => `${s.hop.WWPN}: ${s.why.toLowerCase()}`).join("; ")}. Done when every HBA shows {num(d.SeenLUNs)} of {num(d.UsedLUNs)} paths.</li>}
          {blind > 0 && <li><b>Fix masking.</b> Add this host's initiators to the masking view of the {num(blind)} device{blind > 1 ? "s" : ""} it does not see.</li>}
          <li><b>Move the {num(vms.length)} VMs off.</b> {rdmVMs.length ? `${rdmVMs.length} of them have RDMs (${rdmVMs.slice(0, 3).map((v) => v.Name).join(", ")}${rdmVMs.length > 3 ? "…" : ""}); check the target hosts see those devices too.` : "Every target host in the cluster should see the same datastores."}</li>
          <li><b>After the reboot, verify.</b> Open this page again: every HBA logged in and zoned, both fabrics up.</li>
        </ol>
      </section>

      {(d.Issues ?? []).length > 0 && (
        <section className="pn" aria-labelledby="h-prob">
          <div className="ph"><h2 id="h-prob">Problems on this host and its VMs</h2></div>
          <ul className="rows">
            {[...groupBy(d.Issues ?? [], (i) => i.Kind)].map(([kind, list]) => (
              <li key={kind}>
                <span>
                  <span className="tag crit">{issueText[kind] ?? kind}</span>{" "}
                  {list.length === 1 ? list[0].Detail : <>{list.slice(0, 8).map((i, n) => <span key={i.Object}>{n ? ", " : ""}{i.Object === d.Name ? i.Object : <Link to={`/vms/${enc(i.VC)}/${enc(i.Object)}`}>{i.Object}</Link>}</span>)}{list.length > 8 ? ` and ${list.length - 8} more` : ""}<span className="note" style={{ display: "block", marginTop: 4 }}>{list[0].Detail}</span></>}
                </span>
                <b>{num(list.length)}</b>
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

function groupBy<T>(v: T[], key: (x: T) => string): Map<string, T[]> {
  const m = new Map<string, T[]>();
  for (const x of v) m.set(key(x), [...(m.get(key(x)) ?? []), x]);
  return m;
}
