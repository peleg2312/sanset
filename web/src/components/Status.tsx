import { ApiError } from "../api";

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
  const retry = onRetry ? <> <button type="button" className="btn xs" onClick={onRetry}>Retry</button></> : null;
  if (error instanceof ApiError && error.status === 404) return <div className="err">Not found in the current topology snapshot.{retry}</div>;
  if (error instanceof ApiError && error.status === 503) return <div className="err">{error.message}. The API is waiting for the collector's first topology snapshot.{retry}</div>;
  return <div className="err">Could not load: {error instanceof Error ? error.message : String(error)}{retry}</div>;
}
