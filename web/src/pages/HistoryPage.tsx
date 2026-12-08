import "./storage.css";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, changeKinds, num, qs, type Change, type ChangePage } from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { ChangeList, when } from "../components/ChangeList";
import { LogEvents } from "../components/LogEvents";
import { Purpose } from "../components/Purpose";

const PAGE = 50;
const spans: [string, string, string][] = [["24h", "24h", "24 hours"], ["7d", "7d", "7 days"], ["30d", "30d", "30 days"], ["90d", "90d", "90 days"]];

function toCSV(rows: Change[]): string {
  const esc = (s: string | number) => `"${String(s).replace(/"/g, '""')}"`;
  return ["at,since,kind,action,object,detail", ...rows.map((r) => [r.At, r.Since, r.Kind, r.Action, r.Object, r.Detail].map(esc).join(","))].join("\n");
}

// What changed, and when: every difference between two topology builds
// (zoning, logins, masking, storage groups, moves), newest first.
export function HistoryPage() {
  const [{ since, kind, q, related, offset }, set] = useUrlState({ since: "7d", kind: "", q: "", related: "", offset: 0 });
  const [text, setText] = useState(q);
  useEffect(() => setText(q), [q]);
  useEffect(() => {
    const t = setTimeout(() => text !== q && set({ q: text, offset: 0 }), 300);
    return () => clearTimeout(t);
  }, [text]); // eslint-disable-line react-hooks/exhaustive-deps
  const params = { since, kind, q, related };
  const r = useQuery({
    queryKey: ["changes", params, offset],
    queryFn: ({ signal }) => api<ChangePage>(`/api/changes${qs({ ...params, offset, limit: PAGE })}`, signal),
    placeholderData: keepPreviousData,
  });
  if (r.isPending) return <Loading what="changes" />;
  if (r.isError) return <Failed error={r.error} />;
  const d = r.data;
  const rows = d.Rows ?? [];
  const exportCSV = async () => {
    let all: Change[] = [];
    for (let o = 0; o < Math.min(d.Total, 20000); o += 500) all = all.concat((await api<ChangePage>(`/api/changes${qs({ ...params, offset: o, limit: 500 })}`)).Rows ?? []);
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([toCSV(all)], { type: "text/csv" }));
    a.download = "sanset-changes.csv";
    a.click();
    URL.revokeObjectURL(a.href);
  };
  const kindsShown = changeKinds.filter(([k]) => d.Kinds[k] || kind === k);
  const sum = Object.values(d.Kinds).reduce((a, b) => a + b, 0);
  return (
    <>
      <div className="st-head chg-head">
        <div><h1>What changed</h1><Purpose /></div>
        <div className="seg sm" role="group" aria-label="How far back">
          {spans.map(([v, l, full]) => <button key={v} type="button" aria-pressed={since === v} aria-label={`Last ${full}`} onClick={() => set({ since: v, offset: 0 })}>{l}</button>)}
        </div>
        <div className="st-act">
          <input className="inp" type="search" placeholder="Name, WWPN, NAA, zone…" aria-label="Filter changes" value={text} onChange={(e) => setText(e.target.value)} />
          <button type="button" className="btn sm" onClick={exportCSV} disabled={!d.Total}>Export CSV</button>
        </div>
      </div>
      {related && (
        <div className="callout ok slim" role="status">
          <div><p>Only changes on the storage path of <b>{related.slice(related.indexOf(":") + 1)}</b>. <button type="button" className="linkish" onClick={() => set({ related: "", offset: 0 })}>Show all</button></p></div>
        </div>
      )}
      <section className="pn">
        <div className="chg-kinds chg-one" role="group" aria-label="Kind of change">
          <button type="button" className="tog" aria-pressed={!kind} onClick={() => set({ kind: "", offset: 0 })}>All<small>{num(sum)}</small></button>
          {kindsShown.map(([k, l]) => (
            <button key={k} type="button" className="tog" aria-pressed={kind === k} onClick={() => set({ kind: kind === k ? "" : k, offset: 0 })}>{l}<small>{num(d.Kinds[k] ?? 0)}</small></button>
          ))}
        </div>
        {rows.length === 0 ? (
          <div className="empty">No changes{kind || q ? " match" : ""} in the last {spans.find(([v]) => v === since)?.[2] ?? since}.{since !== "90d" && " Try a longer range."}</div>
        ) : (
          <div className="scroll"><ChangeList rows={rows} dim={r.isPlaceholderData} /></div>
        )}
        <div className="st-foot">
          <span>{d.Total > PAGE ? `${num(offset + 1)} to ${num(offset + rows.length)} of ${num(d.Total)} · ` : d.Total ? `${num(d.Total)} change${d.Total === 1 ? "" : "s"} · ` : ""}{d.From ? `history since ${when(d.From)}` : "history starts with the next build"}</span>
          {d.Total > PAGE && (
            <span style={{ display: "flex", gap: 6 }}>
              <button type="button" className="btn xs" disabled={offset === 0} onClick={() => set({ offset: Math.max(0, offset - PAGE) })}>Previous</button>
              <button type="button" className="btn xs" disabled={offset + PAGE >= d.Total} onClick={() => set({ offset: offset + PAGE })}>Next</button>
            </span>
          )}
        </div>
      </section>
      {!related && <LogEvents params={{ since: ["1h", "6h", "24h"].includes(since) ? since : "7d", kind: "zone-change,link-failure,credit-loss,pmon,port-down,path-dead,apd,pdl,lost-access" }} title="Logged by the switches and hosts" what="the estate" />}
      <details className="how" style={{ margin: "4px 2px" }}>
        <summary>How it's measured</summary>
        <p>
          SANset compares each map build with the one before: hourly, or when a source changes. So times are right to within that hour.
          A source that was down is skipped, so an outage never shows as removals.
        </p>
      </details>
    </>
  );
}
