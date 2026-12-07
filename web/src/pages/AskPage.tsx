import { useEffect, useRef, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { useSearchParams } from "react-router-dom";
import { api, postJSON, type AIStatus, type AskAnswer, type ChatTurn } from "../api";

type Entry = { q: string; a?: AskAnswer; err?: string };

const toolName: Record<string, string> = {
  search: "search", estate_summary: "estate counts", slow_now: "what is slow now", insights: "off normal and filling up", vm: "VM path",
  diagnose_vm: "VM diagnosis", vm_latency: "VM latency history", list_vms: "VM list", host: "host", lun: "LUN", list_luns: "LUN list",
  impact: "maintenance impact", fabric_health: "fabric health", capacity: "pool capacity", capacity_by_owner: "capacity by owner",
  reclaim: "reclaim", check_change: "change plan check", openshift_volumes: "OpenShift volumes", sources: "sources",
};

/** Lines starting with "- " or "* " become a list; the rest stay paragraphs. */
function Answer({ text }: { text: string }) {
  const blocks: React.ReactNode[] = [];
  let list: string[] = [];
  const flush = () => {
    if (list.length) blocks.push(<ul key={blocks.length}>{list.map((l, i) => <li key={i}>{l}</li>)}</ul>);
    list = [];
  };
  for (const raw of text.split("\n")) {
    const line = raw.trim().replace(/\*\*/g, "");
    if (/^[-*•] /.test(line)) list.push(line.slice(2));
    else {
      flush();
      if (line) blocks.push(<p key={blocks.length}>{line.replace(/^#+ /, "")}</p>);
    }
  }
  flush();
  return <>{blocks}</>;
}

/** Ask SANset: questions in plain words, answered from SANset's own read-only data. */
export function AskPage() {
  const st = useQuery({ queryKey: ["ai"], queryFn: ({ signal }) => api<AIStatus>("/api/ai", signal), staleTime: Infinity });
  const [log, setLog] = useState<Entry[]>([]);
  const [q, setQ] = useState("");
  const end = useRef<HTMLDivElement>(null);
  const ask = useMutation({
    mutationFn: (question: string) => {
      const history: ChatTurn[] = log.filter((e) => e.a).flatMap((e) => [{ Role: "user", Text: e.q }, { Role: "assistant", Text: e.a!.Answer }] as ChatTurn[]);
      return postJSON<AskAnswer>("/api/ai/ask", { Question: question, History: history.slice(-8) });
    },
    onSuccess: (a, question) => setLog((l) => l.map((e) => (e.q === question && !e.a && !e.err ? { ...e, a } : e))),
    onError: (err, question) => setLog((l) => l.map((e) => (e.q === question && !e.a && !e.err ? { ...e, err: err.message } : e))),
  });
  // /ask?q=... (links from other pages) asks that question once on arrival, then clears it from the URL.
  const [sp, setSp] = useSearchParams();
  const asked = useRef(false);
  useEffect(() => {
    const pre = sp.get("q")?.trim();
    if (!pre || asked.current) return;
    asked.current = true;
    setSp({}, { replace: true });
    send(pre);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sp]);
  useEffect(() => {
    end.current?.scrollIntoView({ block: "end", behavior: "smooth" });
  }, [log]);
  const send = (text: string) => {
    const t = text.trim();
    if (!t || ask.isPending) return;
    setLog((l) => [...l, { q: t }]);
    setQ("");
    ask.mutate(t);
  };
  const model = st.data?.Model;
  const empty = log.length === 0;
  const form = (
    <form className="ask-form" onSubmit={(ev) => { ev.preventDefault(); send(q); }}>
      <label htmlFor="ask-input" className="sr-only">Your question</label>
      <input id="ask-input" value={q} onChange={(ev) => setQ(ev.target.value)} placeholder="e.g. Why is ora-prod-db71 slow?" maxLength={2000} autoComplete="off" autoFocus={empty} />
      <button type="submit" className="btn primary" disabled={ask.isPending}>Ask</button>
    </form>
  );
  return (
    <div className={`ask-wrap${empty ? " empty" : ""}`}>
      <div className="pagehead">
        <h1>Ask SANset<small title={model ? `Answers by ${model}` : "No AI model set up"}>{model ?? "basic answers"}</small></h1>
      </div>
      {empty ? (
        <>
          {form}
          <div className="ask-sugg">
            {(st.data?.Examples ?? []).map((e) => <button key={e} type="button" className="ask-chip" onClick={() => send(e)}>{e}</button>)}
          </div>
        </>
      ) : (
        <section className="pn ask">
          <div className="pb">
            <ol className="ask-log" aria-live="polite">
              {log.map((e, i) => (
                <li key={i}>
                  <div className="ask-q">{e.q}</div>
                  <div className="ask-a">
                    {e.err ? <p className="crit">Could not answer: {e.err}</p> : !e.a ? <p className="note" role="status">Looking it up…</p> : (
                      <>
                        <Answer text={e.a.Answer} />
                        {e.a.Note && <p className="note">{e.a.Note}</p>}
                        {e.a.Steps.length > 0 && (
                          <details className="ask-steps">
                            <summary>Looked at {[...new Set(e.a.Steps.map((s) => toolName[s.Tool] ?? s.Tool))].join(", ")}</summary>
                            <ul>{e.a.Steps.map((s, j) => <li key={j}><code>{s.Tool}</code> {s.Args ? JSON.stringify(s.Args) : ""} <span className="note">{s.Ms} ms{s.Error ? ", no answer" : ""}</span></li>)}</ul>
                          </details>
                        )}
                      </>
                    )}
                  </div>
                </li>
              ))}
            </ol>
            <div ref={end} />
            {form}
          </div>
        </section>
      )}
    </div>
  );
}
