import test from "node:test";
import assert from "node:assert/strict";
import { fetchWithin } from "../src/timeout.ts";
import { ApiError, errorText } from "../src/errors.ts";

const late = () => new ApiError(504, "HTTP 504");

// A fetch that never answers but honours its signal, like the browser's.
const hang: typeof fetch = (_u, init) =>
  new Promise((_res, rej) => init?.signal?.addEventListener("abort", () => rej(new DOMException("aborted", "AbortError"))));

test("fetchWithin: a request nobody answers fails as a 504 'took too long'", async () => {
  await assert.rejects(fetchWithin(hang, "/api/x", late, {}, 30), (e) => e instanceof ApiError && e.status === 504 && /took too long/.test(errorText(e)));
});

test("fetchWithin: the caller's own abort stays an AbortError", async () => {
  const c = new AbortController();
  const p = fetchWithin(hang, "/api/x", late, { signal: c.signal }, 5000);
  c.abort();
  await assert.rejects(p, (e) => e instanceof DOMException && e.name === "AbortError");
});

test("fetchWithin: an answer in time passes through, and a failed fetch is not rewritten", async () => {
  const ok: typeof fetch = async () => new Response("{}");
  assert.equal((await fetchWithin(ok, "/api/x", late, {}, 1000)).status, 200);
  const down: typeof fetch = async () => { throw new TypeError("Failed to fetch"); };
  await assert.rejects(fetchWithin(down, "/api/x", late, {}, 1000), TypeError);
});
