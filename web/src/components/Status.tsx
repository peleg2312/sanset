import { ApiError } from "../api";

export function Loading({ what }: { what: string }) {
  return <div className="empty" role="status">Loading {what}…</div>;
}

export function Failed({ error }: { error: unknown }) {
  if (error instanceof ApiError && error.status === 404) return <div className="err">Not found in the current topology snapshot.</div>;
  if (error instanceof ApiError && error.status === 503) return <div className="err">{error.message}. The API is waiting for the collector's first topology snapshot.</div>;
  return <div className="err">Could not load: {error instanceof Error ? error.message : String(error)}</div>;
}
