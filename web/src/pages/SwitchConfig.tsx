import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ErrLine, LoadingRows } from "../components/Status";
import { api, enc, fmtDateTime, fmtDayMonth, num, postJSON, qs, refLink, type AIStatus } from "../api";

type DiffRow = {
  Switch: string; Day: string; At: string; Since: string; PrevDay: string; Added: number; Removed: number;
  Summary: string; Items: string[] | null; Sections: string[] | null; Ports: string[] | null; Zones: string[] | null; Diff?: string;
};
type Login = { Port: string; WWPN: string; Host: string };
type Affected = { Ports: { Port: string; Logins: Login[] }[]; Zones: { Zone: string; Hosts: string[] }[]; Facts: string[] };
type Golden = { Rule: { name: string; match: string; fabric?: string }; State: "ok" | "off" | "none"; Ref: string; Agree: number; Of: number; Missing: string[] | null; Extra: string[] | null };
export type SwitchConfigResp = {
  Switch: string; Fabric: string; Available: boolean; Note: string;
  Copies: { Day: string; At: string; Lines: number }[]; Changes: DiffRow[]; Day: string; Diff: DiffRow | null;
  Affected: Affected | null; Twin: { Switch: string; Day: string; OnlyHere: string[]; OnlyTwin: string[] } | null; Golden: Golden[];
};

/** A backup day "2026-12-08" as "Dec 8", the date style of the change history (noon: no time-zone shift). */
const dayText = (day: string) => (day ? fmtDayMonth(`${day}T12:00:00`) : "");

/** A unified diff, one line per row: added in green, removed in red, hunk heads muted. */
function DiffText({ text }: { text: string }) {
  return (
    <pre className="cfg-diff" aria-label="Unified diff">
      {text.split("\n").map((l, i) => {
        const c = l.startsWith("+++") || l.startsWith("---") ? "h" : l.startsWith("@@") ? "at" : l.startsWith("+") ? "add" : l.startsWith("-") ? "del" : "";
        return <span key={i} className={c}>{l + "\n"}</span>;
      })}
    </pre>
  );
}

function Lines({ title, lines }: { title: string; lines: string[] | null }) {
  if (!lines?.length) return null;
  return (
    <div className="cfg-lines">
      <small>{title}</small>
      <pre>{lines.slice(0, 40).join("\n")}{lines.length > 40 ? `\n… ${num(lines.length - 40)} more` : ""}</pre>
    </div>
  );
}

/** Config changes on the switch page: the daily backup's day-to-day diffs, who they touch, the twin and golden compares. */
export function SwitchConfig({ name, day, pick }: { name: string; day: string; pick: (day: string) => void }) {
  const q = useQuery({
    queryKey: ["switchcfg", name, day],
    queryFn: ({ signal }) => api<SwitchConfigResp>(`/api/fabric/${enc(name)}/config${qs({ day })}`, signal),
    staleTime: 300_000,
  });
  const ai = useQuery({ queryKey: ["ai"], queryFn: ({ signal }) => api<AIStatus>("/api/ai", signal), staleTime: Infinity, retry: false });
  const [explain, setExplain] = useState<{ day: string; text?: string; err?: string; busy?: boolean }>({ day: "" });
  const d = q.data;
  const off = (d?.Golden ?? []).filter((g) => g.State === "off");
  const twinN = d?.Twin ? d.Twin.OnlyHere.length + d.Twin.OnlyTwin.length : 0;
  const ask = async () => {
    if (!d?.Diff) return;
    const at = d.Diff.Day;
    setExplain({ day: at, busy: true });
    try {
      const r = await postJSON<{ Text: string }>(`/api/fabric/${enc(name)}/config/explain${qs({ day: at })}`, {});
      setExplain({ day: at, text: r.Text });
    } catch (e) {
      setExplain({ day: at, err: (e as Error).message });
    }
  };
  return (
    <section className="pn" id="config" aria-labelledby="h-cfg">
      <div className="ph">
        <h2 id="h-cfg">Config changes<span className="count">{d?.Available ? num(d.Changes.length) : ""}</span></h2>
        <span className="note">
          {d?.Available ? `daily running-config backup, secrets masked; ${num(d.Copies.length)} copies, newest ${dayText(d.Copies[0]?.Day)}` : "daily running-config backup"}
          {d?.Available && <> · <Link to="/switch-config">All switches</Link></>}
        </span>
      </div>
      {q.isPending ? <LoadingRows what="config changes" rows={3} /> : q.isError ? <ErrLine onRetry={() => q.refetch()}>Config backups not available.</ErrLine> : !d!.Available ? (
        <div className="pb note">{d!.Note}</div>
      ) : (
        <div className="pb cfg">
          {d!.Changes.length === 0 ? <p className="note">No change in the kept copies ({num(d!.Copies.length)} days).</p> : (
            <table className="st-tbl cfg-days">
              <thead><tr><th>Day</th><th>Change</th><th className="r">Lines</th></tr></thead>
              <tbody>
                {d!.Changes.map((c) => (
                  <tr key={c.Day} className={c.Day === d!.Day ? "sel" : undefined} onClick={() => pick(c.Day)} style={{ cursor: "pointer" }}>
                    <td className="nw"><button type="button" className="lnk" aria-pressed={c.Day === d!.Day}>{dayText(c.Day)}</button></td>
                    <td>{c.Summary}</td>
                    <td className="r nw"><span className="cfg-add">+{num(c.Added)}</span> <span className="cfg-del">−{num(c.Removed)}</span></td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {d!.Diff && (
            <div className="cfg-sel">
              <h3>{dayText(d!.Diff.PrevDay)} → {dayText(d!.Diff.Day)} <small>read {fmtDateTime(d!.Diff.At)}</small></h3>
              <div className="cfg-items">{(d!.Diff.Items ?? []).map((it) => <span key={it} className="tag info">{it}</span>)}</div>
              {d!.Affected && d!.Affected.Facts.length > 0 && (
                <div className="cfg-facts">
                  <small>Touches (SANset's own facts)</small>
                  <ul>
                    {d!.Affected.Ports.map((p) => (
                      <li key={p.Port}>
                        <Link to={`/fabric/${enc(name)}?port=${enc(p.Port)}`}>{p.Port}</Link>:{" "}
                        {p.Logins.length === 0 ? "no login now" : p.Logins.map((l, i) => (
                          <span key={l.WWPN}>{i > 0 && ", "}{l.Host ? <Link to={refLink("host", l.Host)}>{l.Host.split("/").slice(1).join("/")}</Link> : <span className="mono">{l.WWPN}</span>}</span>
                        ))}
                      </li>
                    ))}
                    {d!.Affected.Zones.map((z) => (
                      <li key={z.Zone}>zone <span className="mono">{z.Zone}</span>: {z.Hosts.length ? z.Hosts.join(", ") : "no ESXi HBA in the active zoneset"}</li>
                    ))}
                    {d!.Affected.Facts.filter((f) => !/^(zone |\S+ (fc|port-channel|vfc))/.test(f) || !d!.Affected!.Ports.length && !d!.Affected!.Zones.length).map((f) => <li key={f}>{f}</li>)}
                  </ul>
                </div>
              )}
              {ai.data?.Model && (
                <div className="cfg-ai">
                  {explain.day === d!.Diff.Day && explain.text ? <div className="cfg-ai-text"><small>{ai.data.Model}, from the facts and diff above</small><p>{explain.text}</p></div>
                    : <button type="button" className="btn xs" onClick={ask} disabled={explain.busy}>{explain.busy ? "Explaining…" : "Explain this change"}</button>}
                  {explain.day === d!.Diff.Day && explain.err && <span className="note">{explain.err}</span>}
                </div>
              )}
              <DiffText text={d!.Diff.Diff ?? ""} />
            </div>
          )}
          <details className="cfg-cmp" open={off.length > 0}>
            <summary>Golden rules: {off.length ? <b className="cfg-del">{num(off.length)} not met</b> : "all met"}</summary>
            <ul>
              {d!.Golden.map((g) => (
                <li key={g.Rule.name}>
                  <span className={`tag ${g.State === "off" ? "warn" : g.State === "ok" ? "ok" : "info"}`}>{g.State === "off" ? "differs" : g.State === "ok" ? "same" : "n/a"}</span>{" "}
                  {g.Rule.name} <span className="note">({g.Rule.fabric ? `fabric ${g.Rule.fabric}` : "both fabrics"}, lines under “{g.Rule.match.trim()}”; {num(g.Agree)} of {num(g.Of)} switches alike, as {g.Ref})</span>
                  {g.State === "off" && <div className="cfg-two"><Lines title={`Missing (${g.Ref} has)`} lines={g.Missing} /><Lines title="Extra here" lines={g.Extra} /></div>}
                </li>
              ))}
            </ul>
          </details>
          {d!.Twin && (
            <details className="cfg-cmp">
              <summary>Twin in the other fabric: <Link to={`/fabric/${enc(d!.Twin.Switch)}?tab=changes`}>{d!.Twin.Switch}</Link>, {twinN ? `${num(twinN)} lines differ` : "alike"} <span className="note">(names, WWNs, VSAN ids, addresses and zoning left out)</span></summary>
              <div className="cfg-two"><Lines title={`Only on ${name}`} lines={d!.Twin.OnlyHere} /><Lines title={`Only on ${d!.Twin.Switch}`} lines={d!.Twin.OnlyTwin} /></div>
            </details>
          )}
        </div>
      )}
    </section>
  );
}
