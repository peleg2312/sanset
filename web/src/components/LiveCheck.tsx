import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { api, postJSON } from "../api";

// Check live: one read of one object through the team brain's read-only MCP servers.
// Only on click: each call spends the brain server's budget (30/min SANset-wide).
// The answer is shown raw, as the array or switch gave it.

export type LiveKind = "sg" | "array_port" | "switch_port" | "wwpn";
export type LiveParams = Partial<Record<"Name" | "Array" | "Director" | "Port" | "Switch" | "Interface" | "WWPN", string>>;
type LiveResult = { Server: string; Tool: string; Args?: Record<string, unknown>; At: string; Ms: number; Text?: string; Error?: string };

const CAP = 4000;

/** Which live checks work now ({sg: "powermax get_storage_group"}). One request for the whole app, every 5 minutes at most. */
export function useLiveKinds() {
  return useQuery({
    queryKey: ["brain-live-kinds"], staleTime: 300_000, retry: false,
    queryFn: ({ signal }) => api<{ Kinds: Partial<Record<LiveKind, string>> | null }>("/api/brain/live", signal),
  });
}

function timeOf(at: string): string {
  const t = new Date(at);
  return Number.isNaN(t.getTime()) ? "" : t.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function scalar(v: unknown): boolean {
  return v === null || ["string", "number", "boolean"].includes(typeof v);
}

function Answer({ text }: { text: string }) {
  const [all, setAll] = useState(false);
  let parsed: unknown;
  try { parsed = JSON.parse(text); } catch { parsed = undefined; }
  if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
    const entries = Object.entries(parsed as Record<string, unknown>);
    if (entries.length > 0 && entries.length <= 60 && entries.every(([, v]) => scalar(v))) {
      return (
        <dl className="lc-kv">
          {entries.map(([k, v]) => <div key={k}><dt>{k}</dt><dd className="mono">{v === null ? "null" : String(v)}</dd></div>)}
        </dl>
      );
    }
  }
  const body = parsed !== undefined ? JSON.stringify(parsed, null, 2) : text;
  const long = body.length > CAP;
  return (
    <>
      <pre className="lc-pre">{all || !long ? body : `${body.slice(0, CAP)}\n…`}</pre>
      {long && <button type="button" className="more" onClick={() => setAll(!all)}>{all ? "Show less" : `Show all (${Math.round(body.length / 1000)}k characters)`}</button>}
    </>
  );
}

/** A "Check live on <server>" button and its raw answer. Draws nothing when no brain server offers this kind. */
export function LiveCheck({ kind, params, label = "Check live", what }: { kind: LiveKind; params: LiveParams; label?: string; what?: string }) {
  const kinds = useLiveKinds();
  const run = useMutation({ mutationFn: () => postJSON<LiveResult>("/api/brain/live", { Kind: kind, ...params }) });
  const offer = kinds.data?.Kinds?.[kind];
  if (!offer) return null;
  // The brain server's id ("powermax") in the product's own spelling.
  const sid = offer.split(" ")[0];
  const server = ({ powermax: "PowerMax", powerflex: "PowerFlex", ontap: "NetApp", netapp: "NetApp", mds: "MDS", unisphere: "Unisphere" } as Record<string, string>)[sid.toLowerCase()] ?? sid;
  const r = run.data;
  return (
    <div className="lc">
      <div className="lc-row">
        <button type="button" className="btn xs" disabled={run.isPending} onClick={() => run.mutate()} title={`One read through ${offer}. Counts against the brain server's budget.`}>
          {run.isPending ? "Reading…" : `${label} on ${server}`}
        </button>
        {what && <span className="note">{what}</span>}
        {r && <span className="note">{r.Server} {r.Tool}, read {timeOf(r.At)} ({r.Ms} ms)</span>}
      </div>
      {run.isError && <p className="lc-err crit" role="alert">{(run.error as Error).message}</p>}
      {r?.Error && <p className="lc-err crit" role="alert">{r.Error}</p>}
      {r && !r.Error && (r.Text ? <Answer text={r.Text} /> : <p className="note">The server answered with no text.</p>)}
    </div>
  );
}

export type LiveItem = { key: string; kind: LiveKind; params: LiveParams; what?: string };

/** A quiet panel of live checks; nothing when no brain server offers any of them. */
export function LiveChecks({ items, title = "Check live" }: { items: LiveItem[]; title?: string }) {
  const kinds = useLiveKinds();
  const shown = items.filter((i) => kinds.data?.Kinds?.[i.kind]);
  if (shown.length === 0) return null;
  return (
    <section className="pn" aria-label={title}>
      <div className="ph"><h2>{title}</h2><span className="note">one read on click, the raw answer from the array or switch</span></div>
      <div className="lc-bar" style={{ borderTop: 0 }}>
        {shown.map((i) => <LiveCheck key={i.key} kind={i.kind} params={i.params} what={i.what} />)}
      </div>
    </section>
  );
}
