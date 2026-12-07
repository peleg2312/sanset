import { Link, useSearchParams } from "react-router-dom";
import { useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { api, enc, num, qs, type Impact, type ImpactVM } from "../api";
import { Failed, Loading } from "../components/Status";

const what: Record<string, string> = { switch: "MDS switch", port: "switch port", fi: "fabric interconnect", fabric: "fabric", host: "ESXi host" };
const placeholder: Record<string, string> = { switch: "mds-a-01", port: "mds-a-01 fc1/5", fi: "ucs-dc1/A", fabric: "A or B", host: "vcenter/host, e.g. vcsa-prod-01/esx-r07-15" };

function VMs({ rows, total, unit, offset, limit, onPage }: { rows: ImpactVM[]; total: number; unit: string; offset: number; limit: number; onPage: (o: number) => void }) {
  if (total === 0) return <div className="pb muted">None.</div>;
  return (
    <>
      <table>
        <thead><tr><th>VM</th><th>Cluster</th><th>Host</th><th className="n">{unit}</th></tr></thead>
        <tbody>
          {rows.map((v) => (
            <tr key={v.VC + v.Name}>
              <td><Link to={`/vms/${enc(v.VC)}/${enc(v.Name)}`}>{v.Name}</Link> <span className="muted">{v.VC}</span></td>
              <td>{v.Cluster || <span className="muted">none</span>}</td>
              <td><Link to={`/hosts/${enc(v.VC)}/${enc(v.Host)}`}>{v.Host}</Link></td>
              <td className="n">{num(v.Devices)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {total > limit && (
        <div className="pb" style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <span className="note">Showing {num(offset + 1)} to {num(offset + rows.length)} of {num(total)}.</span>
          <button type="button" className="btn" disabled={offset === 0} onClick={() => onPage(Math.max(0, offset - limit))}>Previous</button>
          <button type="button" className="btn" disabled={offset + limit >= total} onClick={() => onPage(offset + limit)}>Next</button>
        </div>
      )}
    </>
  );
}

// ImpactPage answers "what breaks if I take this down".
export function ImpactPage() {
  const [sp, setSp] = useSearchParams();
  const kind = sp.get("kind") ?? "";
  const value = sp.get("value") ?? "";
  const cluster = sp.get("cluster") ?? "";
  const [aOff, setAOff] = useState(0);
  const [rOff, setROff] = useState(0);
  const [allCl, setAllCl] = useState(false);
  const [draftKind, setDraftKind] = useState(kind || "switch");
  const [draft, setDraft] = useState(value);
  const go = () => {
    setAOff(0);
    setROff(0);
    setSp(new URLSearchParams({ kind: draftKind, value: draft.trim() }));
  };
  const q = useQuery({
    queryKey: ["impact", kind, value, cluster, aOff, rOff],
    queryFn: ({ signal }) => api<Impact>(`/api/impact${qs({ kind, value, cluster, access_offset: aOff, redundancy_offset: rOff, limit: 15 })}`, signal),
    enabled: kind !== "" && value !== "",
    placeholderData: keepPreviousData,
  });
  const pickCluster = (c: string) => {
    setAOff(0);
    setROff(0);
    const n = new URLSearchParams(sp);
    if (c) n.set("cluster", c);
    else n.delete("cluster");
    setSp(n);
  };
  const picker = (
    <section className="pn filters" aria-label="Pick a component">
      <div className="fl" style={{ flex: "1 1 100%" }}>
        What to take down
        <div className="seg" role="group" aria-label="Component type">
          {Object.entries(what).map(([k, l]) => (
            <button key={k} type="button" aria-pressed={draftKind === k} onClick={() => setDraftKind(k)}>{l[0].toUpperCase() + l.slice(1)}</button>
          ))}
        </div>
      </div>
      <label className="fl" style={{ flex: "1 1 320px" }}>Component
        <input className="inp" value={draft} onChange={(e) => setDraft(e.target.value)} placeholder={placeholder[draftKind] ?? ""} onKeyDown={(e) => e.key === "Enter" && go()} />
      </label>
      <button type="button" className="btn primary" style={{ alignSelf: "end" }} disabled={!draft.trim()} onClick={go}>Check impact</button>
    </section>
  );
  if (!kind || !value) {
    return (
      <>
        <nav className="crumbs" aria-label="Breadcrumb"><b>Maintenance impact</b></nav>
        <div className="pagehead"><h1>What breaks if I take this down?</h1></div>
        {picker}
        <p className="note">Or start from <Link to="/fabric">Fabrics and zones</Link>, a whole fabric (<Link to="/impact?kind=fabric&value=A">A</Link>, <Link to="/impact?kind=fabric&value=B">B</Link>), or an ESXi host's page.</p>
      </>
    );
  }
  if (q.isPending) return <Loading what={`impact of ${value}`} />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const safe = d.LoseAccessCount === 0;
  const clusters = d.Clusters ?? [];
  const hit = clusters.filter((c) => c.LoseAccess > 0);
  const shownCl = allCl ? clusters : clusters.slice(0, 8);
  const label = kind === "fabric" ? `fabric ${value}` : value;
  const losers = d.LoseAccess ?? [];
  const hosts = [...new Set(losers.map((v) => v.Host))];
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><Link to="/impact">Maintenance impact</Link> / <b>{what[kind] ?? kind} {value}</b></nav>
      <div className="pagehead"><h1>Impact of taking down {label}</h1></div>
      {picker}
      <section className={`callout ${safe ? (d.LoseRedundancyCount ? "" : "ok") : "crit"}`} aria-label="Verdict">
        <div>
          <h2>{safe ? (d.LoseRedundancyCount ? `Safe: no VM loses storage. ${num(d.LoseRedundancyCount)} VMs run on fewer paths until it is back.` : "Safe: no VM has a path through it.") : `Not safe yet: ${num(d.LoseAccessCount)} VMs would lose storage${hosts.length ? ` on ${hosts.length > 3 ? `${hosts.length} hosts` : hosts.join(", ")}` : ""}.`}</h2>
          <p>
            {safe ? "Every VM keeps at least one working path through the other side." : `Fix ${hit.length > 1 ? `the problems in ${hit.length} clusters` : "the hosts below"} first; everything else keeps a path.`}
            {d.Unknown > 0 && ` ${num(d.Unknown)} lanes are on HBAs ${kind === "fi" ? "no polled UCS domain reports" : "not seen on a polled switch"} and are not judged.`}
            {kind === "host" && " A host going down stops its VMs unless they are moved first."}
          </p>
        </div>
      </section>
      <div className="kpis">
        <div className={`kpi ${d.LoseAccessCount ? "crit" : ""}`}><b>{num(d.LoseAccessCount)}</b><span>VMs lose storage</span></div>
        <div className={`kpi ${hosts.length ? "crit" : ""}`}><b>{num(hosts.length)}</b><span>hosts whose VMs lose storage{d.LoseAccessTotal > losers.length ? " (first page)" : ""}</span></div>
        <div className="kpi"><b>{num(d.LoseRedundancyCount)}</b><span>VMs drop to fewer paths</span></div>
        <div className="kpi"><b>{num(clusters.length)}</b><span>clusters touched</span></div>
      </div>
      {!safe && (
        <section className="pn" aria-labelledby="h-lose">
          <div className="ph"><h2 id="h-lose">VMs losing every path{cluster && ` in ${cluster}`}</h2><span className="note">Fix before the change window</span></div>
          <VMs rows={losers} total={d.LoseAccessTotal} unit="Devices lost" offset={d.AccessOffset} limit={d.Limit} onPage={setAOff} />
        </section>
      )}
      <div className="cols">
        {clusters.length > 1 && (
          <section className="pn" aria-labelledby="h-cl">
            <div className="ph"><h2 id="h-cl">By cluster</h2><span className="note">{num(clusters.length)} clusters, worst first</span>
              {cluster && <button type="button" className="linkish" onClick={() => pickCluster("")}>Every cluster</button>}</div>
            <table>
              <thead><tr><th>Cluster</th><th className="n">Lose storage</th><th className="n">Fewer paths</th></tr></thead>
              <tbody>
                {shownCl.map((c) => (
                  <tr key={c.Cluster} aria-selected={c.Cluster === cluster} className={c.LoseAccess ? "hot" : undefined}>
                    <td><button type="button" className="linkish" onClick={() => pickCluster(c.Cluster)}>{c.Cluster || "no cluster"}</button></td>
                    <td className="n">{c.LoseAccess ? <b className="crit">{num(c.LoseAccess)}</b> : 0}</td>
                    <td className="n">{num(c.LoseRedundancy)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {clusters.length > 8 && <div className="pb"><button type="button" className="linkish" onClick={() => setAllCl(!allCl)}>{allCl ? "Show fewer" : `Show all ${clusters.length} clusters`}</button></div>}
          </section>
        )}
        <section className="pn" aria-labelledby="h-before">
          <div className="ph"><h2 id="h-before">Before you start</h2></div>
          <ol className="pb" style={{ margin: 0, paddingLeft: 38, lineHeight: 1.7 }}>
            {!safe && <li>Fix the {num(d.LoseAccessCount)} VMs above (a logged-out HBA, a missing zone or masking), then run the check again.</li>}
            {kind !== "host" && <li>Confirm the other side is clean: no CRC or slow-drain ports on <Link to="/fabric">the fabric page</Link>.</li>}
            {kind !== "host" && <li>Check the <Link to="/vms?slow=1">slow VMs</Link> list is empty, so a latency problem is not mistaken for the change.</li>}
            {kind === "host" && <li>Move the host's VMs off with vMotion first; RDM VMs need a target host that sees the same devices.</li>}
            <li>After the change, open this page again: every VM back on all its paths.</li>
          </ol>
        </section>
      </div>
      <section className="pn" aria-labelledby="h-red">
        <div className="ph"><h2 id="h-red">Drop to fewer paths{cluster && ` in ${cluster}`}</h2><span className="note">{num(d.LoseRedundancyTotal)}, keep working on the other side</span></div>
        <VMs rows={d.LoseRedundancy ?? []} total={d.LoseRedundancyTotal} unit="Devices on fewer paths" offset={d.RedundancyOffset} limit={d.Limit} onPage={setROff} />
      </section>
    </>
  );
}
