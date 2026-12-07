import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { api, bytes, issueText, num, qs, refLink, shortNAA, type Reclaim, type ReclaimItem } from "../api";
import { Failed, Loading } from "../components/Status";

const kinds: [string, string][] = [["lun", "Unused LUNs"], ["datastore", "Empty datastores"], ["powerflex", "Unmapped PowerFlex volumes"], ["pv", "Unbound OpenShift PVs"]];
const kindName = Object.fromEntries(kinds);
const PAGE = 50;

function Obj({ it }: { it: ReclaimItem }) {
  const label = it.Kind === "lun" ? shortNAA(it.Name) : it.Name;
  return (
    <>
      <small className="muted" style={{ display: "block" }}>{kindName[it.Kind]}</small>
      {it.Ref ? <Link to={refLink("lun", it.Ref)} className={it.Kind === "lun" ? "mono" : ""}>{label}</Link> : <span>{label}</span>}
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
      <div style={{ display: "flex", flexWrap: "wrap", gap: 12, justifyContent: "space-between", alignItems: "center", marginBottom: 8 }}>
        <h1>Reclaim and risks</h1>
        <button type="button" className="btn" onClick={exportCSV}>Export cleanup list</button>
      </div>
      <p className="muted" style={{ margin: "0 0 14px" }}>
        {num(all.n)} candidates{all.b ? `, at least ${bytes(all.b)} where the size is known` : ""}. SANset is read-only; the export feeds your change process.
      </p>
      <div className="tiles" style={{ marginBottom: 16 }}>
        {kinds.map(([k, label]) => {
          const t = d.Totals?.[k];
          return (
            <button key={k} type="button" className="tile" aria-pressed={kind === k} onClick={() => pick(kind === k ? "" : k)} style={{ textAlign: "left", cursor: "pointer" }}>
              <b>{t ? num(t.Count) : 0}</b>
              <span>{label}{t?.Bytes ? `, ${bytes(t.Bytes)}` : ""}{t?.Safe ? `, ${num(t.Safe)} safe` : ""}</span>
            </button>
          );
        })}
      </div>
      <section className="pn">
        <div className="ph pb">
          <h2>Reclaim candidates and checks</h2>
          <div className="seg" role="group" aria-label="Verdict">
            {[["", "Safe and check"], ["1", "Safe only"], ["0", "Check only"]].map(([v, t]) => (
              <button key={v} type="button" aria-pressed={safe === v} onClick={() => { setSafe(v); setOffset(0); }}>{t}</button>
            ))}
          </div>
        </div>
        {d.Rows.length === 0 ? (
          <div className="empty">Nothing to reclaim{kind ? ` of this type` : ""}.</div>
        ) : (
          <div className="scroll">
            <table>
              <thead><tr><th>Object</th><th>Where</th><th className="n">Size</th><th>What SANset sees</th><th>Verdict</th></tr></thead>
              <tbody>
                {d.Rows.map((it, i) => (
                  <tr key={it.Kind + it.Where + it.Name + i}>
                    <td><Obj it={it} /></td>
                    <td>{it.Where || <span className="muted">n/a</span>}</td>
                    <td className="n">{it.SizeBytes ? bytes(it.SizeBytes) : <span className="muted">unknown</span>}</td>
                    <td>{it.Detail}</td>
                    <td><span className={`tag ${it.Safe ? "ok" : "warn"}`}>{it.Safe ? "Safe" : "Check"}</span> <span className="note">{it.Reason}</span></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <div className="ph pb">
          <span className="note">Showing {num(offset + 1)} to {num(offset + d.Rows.length)} of {num(d.Total)}. Safe only when every check SANset can make passes.</span>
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
