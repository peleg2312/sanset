import "./storage.css";
import { useQuery, keepPreviousData } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, arrayLabel, changeKinds, num, qs, type Change, type ChangePage } from "../api";
import { useUrlState } from "../components/urlState";
import { Failed, Loading } from "../components/Status";
import { ChangeList, historyStart, when } from "../components/ChangeList";
import { LogEvents } from "../components/LogEvents";
import { Purpose } from "../components/Purpose";
import { csvName, csvTime, download, toCSV } from "../csv";

const PAGE = 50;
const spans: [string, string, string][] = [["24h", "24h", "24 hours"], ["7d", "7d", "7 days"], ["30d", "30d", "30 days"], ["90d", "90d", "90 days"]];

const CSV_MAX = 20000;

function changesCSV(rows: Change[]): string {
  return toCSV(["at (local time)", "since (local time)", "kind", "action", "object", "detail"], rows.map((r) => [csvTime(r.At), csvTime(r.Since), r.Kind, r.Action, r.Object, r.Detail]));
}

// What changed, and when: every difference between two topology builds
// (zoning, logins, masking, storage groups, moves), newest first.
export function HistoryPage() {
  const [{ since, kind, q, related, offset }, set] = useUrlState({ since: "7d", kind: "", q: "", related: "", offset: 0 });
  const [text, setText] = useState(q);
  const [exp, setExp] = useState("");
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
    setExp("Exporting…");
    try {
      let all: Change[] = [];
      for (let o = 0; o < Math.min(d.Total, CSV_MAX); o += 500) all = all.concat((await api<ChangePage>(`/api/changes${qs({ ...params, offset: o, limit: 500 })}`)).Rows ?? []);
      download(csvName("sanset-changes"), changesCSV(all));
      setExp(d.Total > CSV_MAX ? `Exported the newest ${num(CSV_MAX)} of ${num(d.Total)}. Pick fewer days or a kind for the rest.` : "");
    } catch (e) {
      setExp(`Export failed: ${e instanceof Error ? e.message : String(e)}`);
    }
  };
  const kindsShown = changeKinds.filter(([k]) => d.Kinds[k] || kind === k);
  const sum = Object.values(d.Kinds).reduce((a, b) => a + b, 0);
  // The window in plain local time ("Dec 8 01:02 to now"), and whether history itself starts inside it.
  const spanMs = since.endsWith("d") ? Number(since.slice(0, -1)) * 864e5 : Number(since.slice(0, -1)) * 36e5;
  const started = historyStart(d.From, spanMs);
  const winFrom = started || new Date(Date.now() - spanMs).toISOString();
  return (
    <>
      <div className="st-head chg-head">
        <div><h1>What changed<small>{num(d.Total)}</small></h1><Purpose /></div>
        <div className="seg sm" role="group" aria-label="How far back">
          {spans.map(([v, l, full]) => <button key={v} type="button" aria-pressed={since === v} aria-label={`Last ${full}`} onClick={() => set({ since: v, offset: 0 })}>{l}</button>)}
        </div>
        <div className="st-act">
          <input className="inp search" type="search" placeholder="Name, WWPN, zone…" title="Filter by any name, WWPN, NAA, zone or version in the change" aria-label="Filter changes" value={text} onChange={(e) => setText(e.target.value)} />
          <button type="button" className="btn sm" onClick={exportCSV} disabled={!d.Total || exp === "Exporting…"} title={d.Total > CSV_MAX ? `CSV of the newest ${num(CSV_MAX)} of ${num(d.Total)}` : "CSV of this list"}>Export CSV</button>
          {exp && <span className="note" role="status">{exp}</span>}
        </div>
      </div>
      {related && (
        <div className="callout ok slim" role="status">
          <div><p>Only changes {/^(vm|host|lun):/.test(related) ? "on the storage path of" : "on"} <b>{related.startsWith("array:") ? arrayLabel(related.slice(6)) : related.slice(related.indexOf(":") + 1)}</b>. <button type="button" className="linkish" onClick={() => set({ related: "", offset: 0 })}>Show all</button></p></div>
        </div>
      )}
      <section className="pn">
        <div className="chg-kinds chg-one" role="group" aria-label="Kind of change">
          <button type="button" className="tog" aria-pressed={!kind} onClick={() => set({ kind: "", offset: 0 })}>All<small>{num(sum)}</small></button>
          {kindsShown.map(([k, l]) => (
            <button key={k} type="button" className="tog" aria-pressed={kind === k} onClick={() => set({ kind: kind === k ? "" : k, offset: 0 })}>{l}<small>{num(d.Kinds[k] ?? 0)}</small></button>
          ))}
          <span className="note chg-win" title={started ? "Change history starts with SANset's first map build" : "24-hour local time"}>{when(winFrom)} to now{started ? " (history starts then)" : ""}</span>
        </div>
        {rows.length === 0 ? (
          <div className="empty">No changes{kind || q ? " match" : ""} {started && !(kind || q) ? `since ${when(started)}, when change history starts. Changes show after the next map build.` : `${started ? "since " + when(started) : "in the last " + (spans.find(([v]) => v === since)?.[2] ?? since)}.`}{since !== "90d" && !started && " Try a longer range."}{(kind || q) && <> <button type="button" className="linkish" onClick={() => { setText(""); set({ kind: "", q: "", offset: 0 }); }}>Clear filters</button></>}</div>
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
        <p>
          What changed is the difference between two map builds (a zone, a masking view, a login that is there or gone).
          Events, below and on the Events page, are what the switches and hosts logged as it happened (a zone activation, a dead path, a port-monitor trip).
          So one zone change can show in both: in Events at the minute it was logged, here after the next build. An event that left nothing different (a link that flapped and came back) shows only in Events.
        </p>
      </details>
    </>
  );
}
