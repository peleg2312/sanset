// A fetch that gives up. Without it a request the network or an ingress holds open leaves the page on its
// loading skeleton for good: no error, no Retry. No imports: node --test loads this file as is.
/** How long a page waits for the API. The API's own slowest answers end at 60 s (docs/api.md). */
export const API_WAIT_MS = 100_000;

/**
 * fetch(url, init) that fails with tooLate() after ms (the caller builds the error: ApiError 504, the "took too long" wording). The caller's own
 * signal still cancels it, and then the plain AbortError reaches the caller as before.
 */
export async function fetchWithin(f: typeof fetch, url: string, tooLate: () => Error, init: RequestInit = {}, ms = API_WAIT_MS): Promise<Response> {
  const ctl = new AbortController();
  let late = false;
  const timer = setTimeout(() => {
    late = true;
    ctl.abort();
  }, ms);
  const outer = init.signal;
  const forward = () => ctl.abort();
  if (outer) {
    if (outer.aborted) ctl.abort();
    else outer.addEventListener("abort", forward, { once: true });
  }
  try {
    return await f(url, { ...init, signal: ctl.signal });
  } catch (e) {
    if (late && !outer?.aborted) throw tooLate();
    throw e;
  } finally {
    clearTimeout(timer);
    outer?.removeEventListener("abort", forward);
  }
}
