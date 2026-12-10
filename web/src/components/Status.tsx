import { Link, useLocation } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import "./status.css";
import type { ReactNode } from "react";
import { ApiError, api, errorText, hitLink, qs, type Hit } from "../api";
import { snapshotWait } from "../errors";

// Skeleton in the shape of a typical page: title, a row of number cards, two panels.
export function Loading({ what }: { what: string }) {
  return (
    <div className="skel-page" role="status" aria-busy="true" aria-live="polite">
      <span className="sr-only">Loading {what}…</span>
      <span className="skel skel-title" aria-hidden="true" />
      <div className="skel-row" aria-hidden="true">
        {[0, 1, 2, 3, 4].map((i) => <span key={i} className="skel" style={{ height: 72 }} />)}
      </div>
      <span className="skel skel-pn" aria-hidden="true" />
      <span className="skel skel-pn" aria-hidden="true" />
    </div>
  );
}

/** Skeleton rows for a list inside a panel: the shape of what replaces it, so nothing jumps when it lands. */
export function LoadingRows({ what, rows = 4 }: { what: string; rows?: number }) {
  return (
    <div className="skel-rows" role="status" aria-busy="true">
      <span className="sr-only">Loading {what}…</span>
      {Array.from({ length: rows }, (_, i) => (
        <span key={i} className="skel-li" aria-hidden="true">
          <span className="skel" style={{ width: `${[58, 44, 66, 50, 40, 62][i % 6]}%` }} />
          <span className="skel" />
        </span>
      ))}
    </div>
  );
}

export function Failed({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  const qc = useQueryClient();
  // Without a page's own retry: ask again every query on screen that failed (the page has no other way back but a reload).
  const again = onRetry ?? (() => void qc.refetchQueries({ type: "active", predicate: (q) => q.state.status === "error" }));
  const retry = <> <button type="button" className="btn xs" onClick={again}>Retry</button></>;
  // Not found never gets better by asking again: a neutral note, no Retry.
  if (error instanceof ApiError && error.status === 404) return <Gone />;
  if (error instanceof ApiError && error.status === 503 && /snapshot|schema/i.test(error.message)) return <div className="err">{snapshotWait(error.message)}{retry}</div>;
  return <div className="err">Could not load: {errorText(error)}.{retry}</div>;
}

/** One error line with a Retry button, for a part of a page (a panel, a form result, one source that did not answer).
 * Without onRetry there is no button: use that only where asking again cannot help (a validation message). */
export function ErrLine({ children, onRetry, className, inline }: { children: ReactNode; onRetry?: () => void; className?: string; inline?: boolean }) {
  const Tag = inline ? "span" : "div";
  return (
    <Tag className={`err st-line${inline ? " st-inline" : ""}${className ? ` ${className}` : ""}`} role="alert">
      {children}
      {onRetry && <button type="button" className="btn xs" onClick={onRetry}>Retry</button>}
    </Tag>
  );
}

// The object pages, by their first path part, and the search kind each one shows.
const objKind: Record<string, string> = { vms: "vm", hosts: "host", luns: "lun", fabric: "switch" };

/** An object page whose object is not in the topology (a bookmark or a shared link from before it was removed,
 * renamed or moved to another vCenter): say so, and list objects of that name elsewhere. */
function Gone() {
  const { pathname } = useLocation();
  const parts = pathname.split("/").filter(Boolean);
  const kind = objKind[parts[0]] ?? "";
  let name = "";
  try {
    name = kind ? decodeURIComponent(parts[parts.length - 1] ?? "") : "";
  } catch {
    name = "";
  }
  const where = parts.length > 2 ? decodeURIComponent(parts[1]) : "";
  const s = useQuery({
    queryKey: ["search", "gone", name],
    queryFn: ({ signal }) => api<{ Hits: Hit[] | null }>(`/api/search${qs({ q: name, limit: 20 })}`, signal),
    enabled: name.length >= 2,
    retry: false,
  });
  const same = (s.data?.Hits ?? []).filter((h) => h.Kind === kind && h.Name.toLowerCase() === name.toLowerCase() && hitLink(h) !== pathname);
  // Incidents and investigations are kept by SANset, not read from the topology: say so in their words.
  if (!kind && (parts[0] === "incidents" || parts[0] === "investigations")) return <div className="st-gone" role="status">Not found: this {parts[0] === "incidents" ? "incident" : "investigation"} is no longer kept, or the link is wrong.</div>;
  if (!kind || !name) return <div className="st-gone" role="status">Not found in the current topology snapshot.</div>;
  return (
    <div className="st-gone" role="status">
      <b>{name}</b>{where ? <> in {where}</> : null} is not in the current topology snapshot: removed, renamed or moved since this link was made.
      {same.length > 0 && (
        <p>Found with this name: {same.map((h, i) => <span key={`${h.Kind}|${h.Ref}|${h.Name}|${i}`}>{i > 0 && ", "}<Link to={hitLink(h)}>{h.Name}{h.Where ? ` in ${h.Where}` : ""}</Link></span>)}</p>
      )}
    </div>
  );
}
