import "./storage.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, fmtDateTime, num, postJSON, type DefChangesResp, type DefMarker } from "../api";
import { Purpose } from "../components/Purpose";
import { ErrLine, Failed, Loading } from "../components/Status";

// "Definition changed" markers (docs/definition-changes.md): steps that came with a source
// upgrade changing how a number is computed, not with the workload. Listed under What changed.

const statusTag: Record<DefMarker["Status"], [string, string]> = {
  marked: ["warn", "Not real"], expected: ["info", "Expected"], real: ["ok", "Real change"], waiting: ["info", "Waiting"],
};
const platLabel: Record<string, string> = { powermax: "PowerMax", ontap: "NetApp", powerflex: "PowerFlex", mds: "MDS" };

function objHref(m: DefMarker): string {
  switch (m.Platform) {
    case "powermax": return `/o/pmax-srp?array=${encodeURIComponent(m.System)}`;
    case "ontap": return `/capacity`;
    case "powerflex": return `/o/pflex-system?system=${encodeURIComponent(m.System)}`;
    case "mds": return `/fabric/${encodeURIComponent(m.System)}`;
  }
  return "/history";
}

function val(v: number | undefined, unit: string): string {
  if (v == null) return "–";
  if (unit === "bytes") {
    const u = ["B", "KB", "MB", "GB", "TB", "PB"];
    let i = 0;
    while (Math.abs(v) >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return `${v >= 100 ? Math.round(v) : v.toFixed(1)} ${u[i]}`;
  }
  return `${v < 10 ? v.toFixed(2) : num(Math.round(v))}${unit ? ` ${unit}` : ""}`;
}

function Dismiss({ m, canEdit, why }: { m: DefMarker; canEdit: boolean; why?: string }) {
  const qc = useQueryClient();
  const [note, setNote] = useState("");
  const act = useMutation({
    mutationFn: (undo: boolean) => postJSON<DefChangesResp>("/api/defchanges/dismiss", { ID: m.ID, Note: note, Undo: undo }),
    onSuccess: () => { setNote(""); qc.invalidateQueries({ queryKey: ["defchanges"] }); },
  });
  if (m.Status !== "marked" && m.Status !== "expected") return null;
  if (!canEdit) return <span className="note" title={why}>{m.Dismissed ? "Dismissed" : ""}</span>;
  return (
    <span className="dc-act">
      {m.Dismissed ? (
        <button type="button" className="btn xs" disabled={act.isPending} onClick={() => act.mutate(true)}>Mark again</button>
      ) : (
        <>
          <input className="inp" aria-label="Note (optional)" placeholder="Note (optional)" value={note} maxLength={300} onChange={(e) => setNote(e.target.value)} />
          <button type="button" className="btn xs" disabled={act.isPending} onClick={() => act.mutate(false)} title="The step was real: baselines stop ignoring it">It was real</button>
        </>
      )}
      {act.isError && <ErrLine inline onRetry={() => act.mutate(act.variables!)}>Could not save: {act.error.message}</ErrLine>}
    </span>
  );
}

/** Definition changes: steps at a source upgrade that are not real, and the known-changes table. */
export function DefChangesPage() {
  const [all, setAll] = useState(false);
  const q = useQuery({ queryKey: ["defchanges", all], queryFn: ({ signal }) => api<DefChangesResp>(`/api/defchanges${all ? "?all=1" : ""}`, signal), refetchInterval: 300_000 });
  if (q.isPending) return <Loading what="definition changes" />;
  if (q.isError) return <Failed error={q.error} onRetry={() => q.refetch()} />;
  const d = q.data;
  return (
    <>
      <div className="st-head"><div><h1>Definition changes<small>{num(d.Upgrades.length)} upgrades since {fmtDateTime(d.From)}</small></h1><Purpose /></div></div>
      <section className="pn">
        <div className="pb">
          <p className="note">
            Some upgrades change how a source computes a number. ONTAP 9.18.1, for example, changed how volume show-space counts logical
            referenced and unreferenced capacity. The chart then steps at the upgrade, but nothing really changed. For every upgrade SANset sees
            in the version history (PowerMax arrays, NetApp clusters, PowerFlex systems, MDS switches), it compares the {d.Window} before and after.
            When latency or used space stepped while IOPS and MB/s stayed steady, the step is marked <b>not real</b>. The normals, Insights,
            Slowly getting worse, capacity surge, full-date trend and alert drafts then start again from the change, so it raises no alarm.
            If the step was real, say so: the baselines stop ignoring it.
          </p>
          {d.Disabled && <p className="note">Turned off (api.defchange.disabled).</p>}
          {(d.Errors ?? []).map((e) => <p key={e} className="note warn">{e}</p>)}
          <label className="note"><input type="checkbox" checked={all} onChange={(e) => setAll(e.target.checked)} /> Also show real changes and upgrades still being judged</label>
        </div>
      </section>
      <section className="pn">
        <div className="ph"><h2>Markers<span className="count">{num(d.Markers.length)}</span></h2><span className="note">{num(d.Active)} ignored by the baselines now</span></div>
        {d.Markers.length === 0 ? (
          <div className="pb"><p className="note">No upgrade changed a number's definition in the last 5 weeks.</p></div>
        ) : (
          <div className="scroll">
            <table className="st-tbl fixed">
              <colgroup><col style={{ width: "13%" }} /><col style={{ width: "14%" }} /><col style={{ width: "15%" }} /><col style={{ width: "16%" }} /><col /><col style={{ width: "18%" }} /></colgroup>
              <thead><tr><th>When</th><th>Object</th><th>Upgrade</th><th>Number</th><th>Why</th><th /></tr></thead>
              <tbody>
                {d.Markers.map((m) => {
                  const [tag, label] = statusTag[m.Status] ?? ["", m.Status];
                  return (
                    <tr key={m.ID + m.At}>
                      <td>{fmtDateTime(m.At)}</td>
                      <td><Link to={objHref(m)}>{m.System}</Link><span className="sub">{platLabel[m.Platform] ?? m.Platform}</span></td>
                      <td>{m.Component} {m.From} → {m.To}</td>
                      <td>
                        {m.Metric}
                        {m.Before != null && m.After != null && <span className="sub">{val(m.Before, m.Unit)} → {val(m.After, m.Unit)}{m.ChangePct != null ? ` (${m.ChangePct > 0 ? "+" : ""}${m.ChangePct}%)` : ""}</span>}
                      </td>
                      <td>
                        <span className={`tag ${m.Dismissed ? "info" : tag}`}>{m.Dismissed ? "Dismissed: real" : label}</span> {m.Why}
                        {(m.Drivers ?? []).length > 0 && <span className="sub">{m.Drivers!.map((x) => `${x.Name} ${val(x.Before, "")} → ${val(x.After, "")}${x.Steady ? "" : " (moved)"}`).join(", ")}</span>}
                        {m.Known && <span className="sub">Known change: {m.Known.note}{m.Known.link ? <> ({m.Known.link})</> : null}</span>}
                        {m.Dismissed && <span className="sub">by {m.DismissedBy ?? "someone"}{m.DismissedAt ? ` on ${fmtDateTime(m.DismissedAt)}` : ""}{m.Note ? `: ${m.Note}` : ""}</span>}
                      </td>
                      <td><Dismiss m={m} canEdit={d.CanEdit} why={d.Why} /></td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
      <section className="pn">
        <div className="ph"><h2>Known changes<span className="count">{num(d.Known.length)}</span></h2><span className="note">Marked as expected at the upgrade, even before a step is seen. Add rows in api.defchange.known.</span></div>
        <div className="scroll">
          <table className="st-tbl fixed">
            <colgroup><col style={{ width: "12%" }} /><col style={{ width: "10%" }} /><col style={{ width: "10%" }} /><col style={{ width: "22%" }} /><col /></colgroup>
            <thead><tr><th>Vendor</th><th>From version</th><th>Kind</th><th>Number</th><th>Note</th></tr></thead>
            <tbody>
              {d.Known.map((k) => (
                <tr key={k.vendor + k.version + k.family + k.metric}>
                  <td>{platLabel[k.vendor] ?? k.vendor}</td>
                  <td>{k.version}</td>
                  <td>{k.family}</td>
                  <td>{k.metric}</td>
                  <td>{k.note}{k.link && <span className="sub">{k.link}</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </>
  );
}
