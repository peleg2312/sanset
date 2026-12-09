// Failed requests in plain words. No imports: node --test loads this file as is (test/errors.test.ts).

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** True when SANset's own API did not answer: no network, or a proxy/ingress error page instead of SANset's JSON
 *  (the API's own errors carry a message). Not true for a metrics database that is down behind a working API. */
export function apiDown(e: unknown): boolean {
  if (e instanceof TypeError) return true; // fetch: no network, connection refused, reset
  return e instanceof ApiError && e.status >= 500 && /^HTTP \d+$/.test(e.message);
}

/** The empty-state line of a panel whose metric answer did not come. */
export const notReached = (e: unknown) => (apiDown(e) ? "SANset's API is not answering." : "Metrics are not reachable.");

/** Plain words for a failed request, for the page that could not load. */
export function errorText(e: unknown): string {
  if (e instanceof TypeError) return "SANset cannot be reached: the network or the SANset service is down";
  if (e instanceof ApiError) {
    if (e.status === 401) return "Your session ended. Sign in again";
    if (apiDown(e)) {
      if (e.status === 504) return "SANset took too long to answer (HTTP 504)";
      return `The SANset service is not answering (HTTP ${e.status}). It may be restarting`;
    }
  }
  const msg = e instanceof Error ? e.message : String(e);
  // The same reason once, though several queries failed with it.
  return [...new Set(msg.split(/\n|; /).map((l) => l.trim()).filter(Boolean))].join("; ");
}

/** No topology yet: the server's reason (another collector version, collector down) when it gives one, else "waiting". */
export function snapshotWait(msg: string): string {
  const m = msg.replace(/\.$/, "");
  return /^no topology snapshot loaded yet$/i.test(m) ? `${m}. The API is waiting for the collector's first topology snapshot.` : `${m.replace(/^no topology snapshot loaded yet: /i, "No topology yet: ")}.`;
}
