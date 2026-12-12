import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, num } from "../api";
import { FilterInput } from "../components/FilterInput";
import { Purpose } from "../components/Purpose";
import { Failed, Loading } from "../components/Status";
import { routeMatch } from "../components/teamviews";
import { useUrlState } from "../components/urlState";
import "./apidocs.css";

// The API reference (docs/api.md): /api/openapi.json as a plain searchable list. No swagger-ui.

type Schema = { type?: string; $ref?: string; properties?: Record<string, Schema>; items?: Schema; additionalProperties?: Schema; format?: string };
type Param = { name: string; in: string; description?: string };
type Op = { summary: string; tags?: string[]; parameters?: Param[]; requestBody?: { content: Record<string, { schema: Schema }> }; responses: Record<string, { content?: Record<string, { schema?: Schema; example?: unknown }> }> };
type Doc = { info: { version: string }; paths: Record<string, Record<string, Op>>; components: { schemas: Record<string, Schema> } };
type Row = { method: string; path: string; op: Op; tag: string };

const refName = (r: string) => r.replace("#/components/schemas/", "");

/** A schema in one short line: object {A, B, …}, array of X, string. */
function brief(s: Schema | undefined, comps: Record<string, Schema>, depth = 0): string {
  if (!s) return "any";
  if (s.$ref) {
    const n = refName(s.$ref);
    return depth > 0 ? n : `${n} ${brief(comps[n], comps, depth + 1)}`;
  }
  if (s.type === "array") return `array of ${brief(s.items, comps, depth + 1)}`;
  if (s.type === "object" && s.properties) {
    const k = Object.keys(s.properties);
    return depth > 1 ? "object" : `{${k.slice(0, 12).join(", ")}${k.length > 12 ? `, … ${k.length - 12} more` : ""}}`;
  }
  if (s.type === "object" && s.additionalProperties) return `map of ${brief(s.additionalProperties, comps, depth + 1)}`;
  return s.format ?? s.type ?? "any";
}

/** The fields of a schema, one per line, with their type. */
function Fields({ s, comps }: { s: Schema | undefined; comps: Record<string, Schema> }) {
  let o = s;
  if (o?.$ref) o = comps[refName(o.$ref)];
  if (o?.type === "array") {
    o = o.items;
    if (o?.$ref) o = comps[refName(o.$ref)];
  }
  const props = o?.properties;
  if (!props || !Object.keys(props).length) return <code>{brief(s, comps)}</code>;
  return (
    <ul className="ad-fields">
      {Object.entries(props).sort(([a], [b]) => a.localeCompare(b)).map(([k, v]) => <li key={k}><code>{k}</code> <small>{brief(v, comps, 1)}</small></li>)}
    </ul>
  );
}

function Detail({ r, comps }: { r: Row; comps: Record<string, Schema> }) {
  const ok = r.op.responses["200"]?.content?.["application/json"];
  const body = r.op.requestBody?.content["application/json"]?.schema;
  return (
    <div className="ad-detail">
      {r.op.parameters?.length ? (
        <>
          <h4>Parameters</h4>
          <ul className="ad-fields">
            {r.op.parameters.map((p) => <li key={p.in + p.name}><code>{p.name}</code> <small>{p.in}{p.description ? `, ${p.description}` : ""}</small></li>)}
          </ul>
        </>
      ) : null}
      {body && <><h4>Body</h4><Fields s={body} comps={comps} /></>}
      <h4>Answer</h4>
      {ok?.schema ? <Fields s={ok.schema} comps={comps} /> : <p className="note">Not JSON, or not described.</p>}
      {ok?.example !== undefined && (
        <details>
          <summary>Example from the demo estate</summary>
          <pre className="ad-ex">{JSON.stringify(ok.example, null, 2)}</pre>
        </details>
      )}
      <p className="note">Try it: <code>curl -b cookies.txt {location.origin}{r.path}</code></p>
    </div>
  );
}

export function ApiDocsPage() {
  const [{ q, open }, set] = useUrlState({ q: "", open: "" });
  const doc = useQuery({ queryKey: ["openapi"], queryFn: ({ signal }) => api<Doc>("/api/openapi.json", signal), staleTime: Infinity, retry: false });
  const rows = useMemo(() => {
    const out: Row[] = [];
    for (const [path, ops] of Object.entries(doc.data?.paths ?? {})) {
      for (const [method, op] of Object.entries(ops)) out.push({ method: method.toUpperCase(), path, op, tag: op.tags?.[0] ?? "" });
    }
    return out.sort((a, b) => a.path.localeCompare(b.path) || a.method.localeCompare(b.method));
  }, [doc.data]);
  const shown = useMemo(() => {
    return rows.filter((r) => routeMatch(q, `${r.method} ${r.path} ${r.op.summary} ${(r.op.parameters ?? []).map((p) => p.name).join(" ")}`));
  }, [rows, q]);
  const comps = doc.data?.components.schemas ?? {};
  return (
    <>
      <div className="st-head">
        <div><h1>API reference{doc.data && <small>{num(rows.length)} routes · version {doc.data.info.version}</small>}</h1><Purpose /></div>
        <div className="st-act"><a className="btn xs" href="/api/openapi.json" download="sanset-openapi.json">Download OpenAPI</a></div>
      </div>
      <div className="ss-bar solo" role="search">
        <FilterInput className="inp search sm" value={q} placeholder="Search routes" aria-label="Search routes" onCommit={(v) => set({ q: v })} />
        {q && <button type="button" className="linkish ss-clear" onClick={() => set({ q: "" })}>Clear</button>}
        <span className="note ss-count">{num(shown.length)} shown</span>
      </div>
      {doc.isPending ? <Loading what="the API reference" /> : doc.isError ? <Failed error={doc.error} onRetry={() => doc.refetch()} /> : (
        <section className="pn">
          <ul className="ad-list">
            {shown.map((r) => {
              const key = `${r.method} ${r.path}`;
              const isOpen = open === key;
              return (
                <li key={key}>
                  <button type="button" className="ad-row" aria-expanded={isOpen} onClick={() => set({ open: isOpen ? "" : key })}>
                    <span className={`ad-m ad-${r.method.toLowerCase()}`}>{r.method}</span>
                    <code className="ad-p">{r.path}</code>
                    <span className="ad-s">{r.op.summary}</span>
                  </button>
                  {isOpen && <Detail r={r} comps={comps} />}
                </li>
              );
            })}
          </ul>
          {!shown.length && <p className="note ad-none">No route matches. <button type="button" className="linkish" onClick={() => set({ q: "" })}>Clear the search</button></p>}
        </section>
      )}
    </>
  );
}
