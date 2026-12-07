import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { api, arrayLabel, bytes, issueText, num, qs, refLink, shortNAA, type Reclaim, type ReclaimItem } from "../api";
import { Failed, Loading } from "../components/Status";

const kinds: [string, string][] = [["lun", "Unused LUNs"], ["datastore", "Empty datastores"], ["powerflex", "Unmapped PowerFlex volumes"], ["pv", "Unbound OpenShift PVs"]];
const kindName = Object.fromEntries(kinds);
const PAGE = 15;

const objWord: Record<string, string> = { lun: "Device", datastore: "Datastore", powerflex: "Volume", pv: "PV" };

function Obj({ it }: { it: ReclaimItem }) {
  const isNAA = it.Name.startsWith("naa.");
  const label = isNAA ? shortNAA(it.Name) : it.Name;
  return (
    <>
      {objWord[it.Kind] ?? kindName[it.Kind]} {it.Ref ? <Link to={refLink("lun", it.Ref)} className={isNAA ? "mono" : ""}><b>{label}</b></Link> : <b>{label}</b>}
      {it.Ref && !isNAA && <small className="mono muted" style={{ display: "block" }}>{shortNAA(it.Ref)}</small>}
    </>
  );
}

function toCSV(rows: ReclaimItem[]): string {
  const esc = (s: string | number) => `"${String(s).replace(/"/g, '""')}"`;
  return ["type,object,device,where,size_bytes,detail,verdict,reason", ...rows.map((r) => [r.Kind, r.Name, r.Ref, r.Where, r.SizeBytes, r.Detail, r.Safe ? "safe" : "check", r.Reason].map(esc).join(","))].join("\n");
}

export function ReclaimPage() {
  const [kind, setKind] = useState("");
  const [safe, setSafe] = useState("");
  const [offset, setOffset] = useState(0);
  const q = useQuery({
    queryKey: ["reclaim", kind, safe, offset],
    queryFn: ({ signal }) => api<Reclaim>(`/api/reclaim${qs({ kind, safe, offset, limit: PAGE })}`, signal),
    placeholderData: keepPreviousData,
  });
  if (q.isPending) return <Loading what="reclaim candidates" />;
  if (q.isError) return <Failed error={q.error} />;
  const d = q.data;
  const all = Object.values(d.Totals ?? {}).reduce((a, t) => ({ n: a.n + t.Count, b: a.b + t.Bytes }), { n: 0, b: 0 });
  const exportCSV = async () => {
    const full = await api<Reclaim>(`/api/reclaim${qs({ kind, safe, limit: 500, offset: 0 })}`);
    let rows = full.Rows;
    for (let o = 500; o < full.Total; o += 500) rows = rows.concat((await api<Reclaim>(`/api/reclaim${qs({ kind, safe, limit: 500, offset: o })}`)).Rows);
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([toCSV(rows)], { type: "text/csv" }));
    a.download = "sanset-reclaim.csv";
    a.click();
    URL.revokeObjectURL(a.href);
  };
  const pick = (k: string) => { setKind(k); setOffset(0); };
  return (
    <>
      <nav className="crumbs" aria-label="Breadcrumb"><b>Reclaim and risks</b></nav>
      <div className="pagehead">
        <div>
          <h1>{all.b ? `${bytes(all.b)} reclaimable` : `${num(all.n)} reclaim candidates`}</h1>
          <p className="note" style={{ margin: "6px 0 0" }}>{num(all.n)} candidates. SANset is read-only; the export feeds your change process.</p>
        </div>
        <button type="button" className="btn primary" onClick={exportCSV}>Export cleanup list</button>
      </div>
      <div className="kpis">
        {kinds.map(([k, label]) => {
          const t = d.Totals?.[k];
          return (
            <button key={k} type="button" className={`kpi${k === "lun" && t?.Bytes ? " crit" : ""}`} aria-pressed={kind === k} onClick={() => pick(kind === k ? "" : k)} style={{ textAlign: "left", cursor: "pointer", font: "inherit", outline: kind === k ? "2px solid var(--ink)" : undefined }}>
              <b>{t?.Bytes ? bytes(t.Bytes) : num(t?.Count ?? 0)}</b>
              <span>{label}: {num(t?.Count ?? 0)}{t?.Safe ? `, ${num(t.Safe)} safe` : ""}</span>
            </button>
          );
        })}
      </div>
      <section className="pn filters" aria-label="Filters">
        <label className="fl">Type
          <select className="sel" value={kind} onChange={(e) => pick(e.target.value)}>
            <option value="">All {num(all.n)} items</option>
            {kinds.map(([k, l]) => <option key={k} value={k}>{l}</option>)}
          </select>
        </label>
        <label className="fl">Verdict
          <select className="sel" value={safe} onChange={(e) => { setSafe(e.target.value); setOffset(0); }}>
            <option value="">Safe and check</option><option value="1">Safe only</option><option value="0">Check only</option>
          </select>
        </label>
      </section>
      <section className="pn">
        <div className="ph"><h2>Reclaim candidates and checks</h2><span className="note">Safe only when every check SANset can make passes</span></div>
        {d.Rows.length === 0 ? (
          <div className="empty">Nothing to reclaim{kind ? ` of this type` : ""}.</div>
        ) : (
          <div className="scroll">
            <table>
              <thead><tr><th>Object</th><th>Array or system</th><th className="n">Size</th><th>What SANset sees</th><th>Verdict</th></tr></thead>
              <tbody>
                {d.Rows.map((it, i) => (
                  <tr key={it.Kind + it.Where + it.Name + i}>
                    <td><Obj it={it} /></td>
                    <td>{it.Where ? arrayLabel(it.Where) : <span className="muted">not polled</span>}</td>
                    <td className="n">{it.SizeBytes ? bytes(it.SizeBytes) : <span className="muted">unknown</span>}</td>
                    <td>{it.Detail}</td>
                    <td>{it.Safe ? <span className="status" style={{ background: "var(--ink)" }}>Safe</span> : <span className="tag warn">Check</span>}<span className="note" style={{ display: "block", marginTop: 4 }}>{it.Reason}</span></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="ph pb">
          <span className="note">Showing {num(offset + 1)} to {num(offset + d.Rows.length)} of {num(d.Total)}.</span>
          <span style={{ display: "flex", gap: 8 }}>
            <button type="button" className="btn" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - PAGE))}>Previous</button>
            <button type="button" className="btn" disabled={offset + PAGE >= d.Total} onClick={() => setOffset(offset + PAGE)}>Next</button>
          </span>
        </div>
      </section>
      <section className="pn" style={{ marginTop: 16 }}>
        <div className="ph pb"><h2>Topology risks</h2>{!d.FabricRead && <span className="note">No switch data yet, so single-fabric VMs are not checked.</span>}</div>
        {d.Risks.length === 0 ? (
          <div className="empty">No topology risks found.</div>
        ) : (
          <table>
            <thead><tr><th>Risk</th><th className="n">Count</th><th>Examples</th></tr></thead>
            <tbody>
              {d.Risks.map((r) => (
                <tr key={r.Kind}>
                  <td>{issueText[r.Kind] ?? r.Kind}</td>
                  <td className="n"><span className={`tag ${r.Count ? "warn" : "ok"}`}>{num(r.Count)}</span></td>
                  <td className="note">
                    {r.Kind === "single_fabric"
                      ? (r.Examples ?? []).map((e, i) => <span key={e}>{i > 0 && ", "}<Link to={refLink("vm", e)}>{e.split("/").slice(1).join("/")}</Link></span>)
                      : (r.Examples ?? []).join("; ")}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    </>
  );
}
