import "./storage.css";
import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, fmtDateTime, fmtTime, num, postJSON, type DefChangesResp, type DefMarker, type DefTakeover, type DefUpgrade } from "../api";
import { Purpose } from "../components/Purpose";
import { ErrLine, Failed, Loading } from "../components/Status";
import { objectHref } from "../links";

// "Definition changed" markers (docs/definition-changes.md): steps that came with a source
// upgrade changing how a number is computed, not with the workload. Listed under What changed.

const statusTag: Record<DefMarker["Status"], [string, string]> = {
  marked: ["warn", "Not real"], expected: ["info", "Expected"], real: ["ok", "Real change"], waiting: ["info", "Waiting"],
};
const platLabel: Record<string, string> = {
  powermax: "PowerMax", ontap: "NetApp", powerflex: "PowerFlex", mds: "MDS", esxi: "ESXi", unisphere: "Unisphere", vcenter: "vCenter", aria: "Aria", harvest: "Harvest",
};
const memberWord: Record<string, string> = { ontap: "node", esxi: "host" };

/** "Mixed versions Dec 9 01:20 – Dec 10 02:10" or "still mixed since ...": the system's rolling window. */
function mixed(x: { MixedFrom: string; MixedTo?: string; At: string; Scope: string; Platform: string }): string | null {
  if (!x.MixedFrom) return null;
  if (!x.MixedTo) return `still mixed versions since ${fmtDateTime(x.MixedFrom)}`;
  if (x.Scope === "system" && !memberWord[x.Platform]) return null; // one array or switch: no rolling window
  return `mixed versions ${fmtDateTime(x.MixedFrom)} – ${fmtDateTime(x.MixedTo)}`;
}

function who(x: { Platform: string; System: string; Object?: string; Scope: string }): string {
  if (x.Object) return `${memberWord[x.Platform] ?? "member"} ${x.Object}`;
  return x.Scope === "system" && memberWord[x.Platform] ? (x.Platform === "ontap" ? "whole cluster (last node done)" : "whole system") : "";
}

function objHref(m: DefMarker): string {
  switch (m.Platform) {
    case "powermax": return `/o/pmax-srp?array=${encodeURIComponent(m.System)}`;
    case "ontap": return objectHref("node", { cluster: m.System, node: m.Object }) || objectHref("array", { name: m.System, platform: "ontap" });
    case "powerflex": return `/o/pflex-system?system=${encodeURIComponent(m.System)}`;
    case "mds": return `/fabric/${encodeURIComponent(m.System)}`;
    case "esxi": return m.Object ? `/hosts/${encodeURIComponent(m.System)}/${encodeURIComponent(m.Object)}` : "/history";
  }
  return "/history";
}

function scopeWord(k: { vendor: string; scope?: string }): string {
  const s = k.scope === "node" || k.scope === "host" ? "object" : k.scope === "cluster" ? "system" : k.scope || (k.vendor === "esxi" ? "object" : "system");
  if (s === "object") return k.vendor === "ontap" ? "each node" : k.vendor === "esxi" ? "each host" : "each member";
  return k.vendor === "ontap" ? "cluster, at its last node" : "whole system";
}

const upShown = 100;

/** The upgrades looked at, newest first: each ONTAP node and ESXi host on its own, with the system's mixed-version window. */
function Upgrades({ ups }: { ups: DefUpgrade[] }) {
  const [open, setOpen] = useState(false);
  return (
    <section className="pn">
      <div className="ph">
        <h2>Upgrades seen<span className="count">{num(ups.length)}</span></h2>
        <button type="button" className="btn xs" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide" : "Show"}</button>
      </div>
      {open && (
        <div className="scroll">
          {ups.length === 0 ? <div className="pb"><p className="note">No version changed in the last 5 weeks.</p></div> : (
            <table className="st-tbl fixed">
              <colgroup><col style={{ width: "14%" }} /><col style={{ width: "22%" }} /><col style={{ width: "24%" }} /><col /></colgroup>
              <thead><tr><th>When</th><th>Object</th><th>Upgrade</th><th>Window</th></tr></thead>
              <tbody>
                {ups.slice(0, upShown).map((u) => (
                  <tr key={`${u.Platform}|${u.System}|${u.Object ?? ""}|${u.At}`}>
                    <td>{fmtDateTime(u.At)}</td>
                    <td>{u.System}<span className="sub">{[platLabel[u.Platform] ?? u.Platform, who(u), u.Group].filter(Boolean).join(" · ")}</span></td>
                    <td>{u.From} → {u.To}{(u.Members ?? []).length > 0 && <span className="sub">nodes in order: {u.Members!.join(", ")}</span>}</td>
                    <td>{mixed(u) ?? `last old sample ${fmtDateTime(u.Start)}`}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {ups.length > upShown && <div className="pb"><p className="note">Newest {upShown} of {num(ups.length)}.</p></div>}
        </div>
      )}
    </section>
  );
}

/** ONTAP takeovers: an upgrade's are part of it; one with the version unchanged is a failure or a halt, a real event, never marked. */
function Takeovers({ ts }: { ts: DefTakeover[] }) {
  const real = ts.filter((t) => !t.Upgrade);
  if (ts.length === 0) return null;
  return (
    <section className="pn">
      <div className="ph">
        <h2>Takeovers that are not upgrades<span className="count">{num(real.length)}</span></h2>
        <span className="note">A node failed or was halted, version unchanged: real, counted everywhere, never marked. {num(ts.length - real.length)} takeovers were part of an upgrade.</span>
      </div>
      {real.length > 0 && (
        <div className="scroll">
          <table className="st-tbl fixed">
            <colgroup><col style={{ width: "22%" }} /><col style={{ width: "18%" }} /><col /></colgroup>
            <thead><tr><th>When</th><th>Cluster</th><th>What happened</th></tr></thead>
            <tbody>
              {real.slice().reverse().slice(0, upShown).map((t) => (
                <tr key={`${t.System}|${t.Object}|${t.From}`}>
                  <td>{fmtDateTime(t.From)}{t.Active ? " – now" : ` – ${fmtTime(t.To)}`}</td>
                  <td><Link to={objectHref("array", { name: t.System, platform: "ontap" })}>{t.System}</Link>{objectHref("node", { cluster: t.System, node: t.Object }) && <> · <Link to={objectHref("node", { cluster: t.System, node: t.Object })}>{t.Object}</Link></>}</td>
                  <td>{t.Text}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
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
            referenced and unreferenced capacity. The chart then steps at the upgrade, but nothing really changed. SANset follows each upgrade the way the vendor does it:
            a NetApp cluster HA pair by HA pair (each node at its giveback, the takeover left out; cluster-wide changes when the last node is done),
            ESXi host by host, and a PowerMax array, PowerFlex system, MDS switch or the Unisphere, vCenter, Aria and Harvest servers as one.
            It compares the {d.Window} before and after.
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
                      <td>
                        {fmtDateTime(m.At)}
                        {mixed(m) && <span className="sub">{mixed(m)}</span>}
                        {m.QuietFrom && m.QuietTo && <span className="sub" title="Left out of the before/after comparison: takeover and giveback, reload or maintenance mode">left out {fmtTime(m.QuietFrom)}–{fmtTime(m.QuietTo)}</span>}
                      </td>
                      <td>
                        <Link to={objHref(m)}>{m.System}</Link>
                        <span className="sub">{[platLabel[m.Platform] ?? m.Platform, who(m), m.Group].filter(Boolean).join(" · ")}</span>
                        {(m.Covers ?? []).length > 0 && <span className="sub">numbers of {m.Covers!.map((c) => c.split("|")[1]).join(", ")}</span>}
                      </td>
                      <td>{m.Component} {m.From} → {m.To}</td>
                      <td>
                        {m.Metric}
                        {m.Before != null && m.After != null && <span className="sub">{val(m.Before, m.Unit)} → {val(m.After, m.Unit)}{m.ChangePct != null ? ` (${m.ChangePct > 0 ? "+" : ""}${m.ChangePct}%)` : ""}</span>}
                      </td>
                      <td>
                        <span className={`tag ${m.Dismissed ? "info" : tag}`}>{m.Dismissed ? "Dismissed: real" : label}</span> {m.Why}
                        {(m.Drivers ?? []).length > 0 && <span className="sub">{m.Drivers!.map((x) => `${x.Name} ${val(x.Before, "")} → ${val(x.After, "")}${x.Steady ? "" : " (moved)"}`).join(", ")}</span>}
                        {m.CountersReset && <span className="sub">Counters restarted at the upgrade (reload): the drop is not a step.</span>}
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
      <Upgrades ups={d.Upgrades} />
      <Takeovers ts={d.Takeovers ?? []} />
      <section className="pn">
        <div className="ph"><h2>Known changes<span className="count">{num(d.Known.length)}</span></h2><span className="note">Marked as expected at the upgrade, even before a step is seen. Add rows in api.defchange.known.</span></div>
        <div className="scroll">
          <table className="st-tbl fixed">
            <colgroup><col style={{ width: "12%" }} /><col style={{ width: "10%" }} /><col style={{ width: "10%" }} /><col style={{ width: "10%" }} /><col style={{ width: "20%" }} /><col /></colgroup>
            <thead><tr><th>Vendor</th><th>From version</th><th>Where</th><th>Kind</th><th>Number</th><th>Note</th></tr></thead>
            <tbody>
              {d.Known.map((k) => (
                <tr key={k.vendor + k.version + k.family + k.metric}>
                  <td>{platLabel[k.vendor] ?? k.vendor}</td>
                  <td>{k.version}</td>
                  <td>{scopeWord(k)}</td>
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
