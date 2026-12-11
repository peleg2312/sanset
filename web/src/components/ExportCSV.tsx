import { useState } from "react";
import { withSite } from "../site";
import { practiceHeaders } from "../practice";
import { num } from "../api";

// One "Export CSV" button for the main lists (docs/export.md, "List CSV"). The server writes the file with
// the page's own filters and sort and every matching row, not only the rows on screen
// (internal/api/listcsv.go): `path` is the list's API path with the page's query, without offset and limit.
// Fetched, then saved, so it also works in the browser demo and sends the sign-in cookie as the page does.
export function ExportCSV({ path: src, total, what = "rows", className }: { path: string | ((offset: number, limit: number) => string); total?: number; what?: string; className?: string }) {
  const path = listPath(src);
  const [st, setSt] = useState<{ busy?: boolean; err?: string }>({});
  const run = async () => {
    setSt({ busy: true });
    try {
      const u = withSite(path + (path.includes("?") ? "&" : "?") + "format=csv");
      const r = await fetch(u, { headers: practiceHeaders(u) });
      if (!r.ok) throw new Error((await r.json().catch(() => null))?.Error ?? `HTTP ${r.status}`);
      const name = /filename="([^"]+)"/.exec(r.headers.get("Content-Disposition") ?? "")?.[1] ?? "sanset.csv";
      const a = document.createElement("a");
      a.href = URL.createObjectURL(await r.blob());
      a.download = name;
      a.style.display = "none";
      document.body.appendChild(a);
      a.click();
      // Firefox drops a download whose blob URL is freed at once.
      setTimeout(() => { URL.revokeObjectURL(a.href); a.remove(); }, 10_000);
      setSt({});
    } catch (e) {
      setSt({ err: e instanceof Error ? e.message : String(e) });
    }
  };
  const tip = st.err ? `Export failed: ${st.err}` : `CSV of ${total != null ? `all ${num(total)} ` : "all "}${what} that match the filters, in this order (for Excel)`;
  return (
    <button type="button" className={`btn sm exp-csv${className ? ` ${className}` : ""}`} onClick={run} disabled={st.busy || total === 0} title={tip}>
      {st.busy ? "Exporting…" : st.err ? "Export failed, retry" : "Export CSV"}
    </button>
  );
}

/** A PagedTable url function, or a path, as the list's path with its filters and sort but no paging. */
export function listPath(src: string | ((offset: number, limit: number) => string)): string {
  const p = typeof src === "string" ? src : src(0, 1);
  const i = p.indexOf("?");
  if (i < 0) return p;
  const q = new URLSearchParams(p.slice(i + 1));
  q.delete("offset");
  q.delete("limit");
  const s = q.toString();
  return s ? `${p.slice(0, i)}?${s}` : p.slice(0, i);
}
