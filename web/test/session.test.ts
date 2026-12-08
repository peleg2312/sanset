// Sign-out, failed requests and paging after a failure: node --test (Node 22 strips the types).
import { test } from "node:test";
import assert from "node:assert/strict";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { endSession } from "../src/session.ts";
import { wantNextPage } from "../src/paging.ts";
import { ApiError, apiDown, errorText, notReached } from "../src/errors.ts";

test("endSession: the sign-in gate sees the sign-out at once, and no estate data stays", async () => {
  const qc = new QueryClient();
  const me = new QueryObserver(qc, { queryKey: ["me"], queryFn: async () => ({ auth: true, user: "gilad" }), staleTime: 60_000 });
  const seen: unknown[] = [];
  const stop = me.subscribe((r) => seen.push(r.data));
  await qc.fetchQuery({ queryKey: ["me"], queryFn: async () => ({ auth: true, user: "gilad" }) });
  qc.setQueryData(["vm", "vc01", "db01"], { Name: "db01" });
  qc.setQueryData(["estate"], { SlowTotal: 3 });
  endSession(qc);
  assert.equal(me.getCurrentResult().data, null, "the gate's observer reads null (qc.clear() left it on the old user)");
  assert.equal(seen.at(-1), null);
  assert.deepEqual(qc.getQueryCache().getAll().map((q) => q.queryKey[0]), ["me"]);
  stop();
  qc.clear();
});

test("wantNextPage: not again on its own after a failed page", () => {
  const ok = { hasNextPage: true, isFetchingNextPage: false, isFetchNextPageError: false };
  assert.equal(wantNextPage(true, ok), true);
  assert.equal(wantNextPage(false, ok), false);
  assert.equal(wantNextPage(true, { ...ok, isFetchingNextPage: true }), false);
  assert.equal(wantNextPage(true, { ...ok, hasNextPage: false }), false);
  assert.equal(wantNextPage(true, { ...ok, isFetchNextPageError: true }), false);
});

test("errorText and apiDown: plain words, proxy pages vs SANset's own errors", () => {
  const cases: [unknown, boolean, string][] = [
    [new TypeError("Failed to fetch"), true, "SANset cannot be reached: the network or the SANset service is down"],
    [new ApiError(502, "HTTP 502"), true, "The SANset service is not answering (HTTP 502). It may be restarting"],
    [new ApiError(503, "HTTP 503"), true, "The SANset service is not answering (HTTP 503). It may be restarting"],
    [new ApiError(504, "HTTP 504"), true, "SANset took too long to answer (HTTP 504)"],
    [new ApiError(401, "HTTP 401"), false, "Your session ended. Sign in again"],
    // The API answered: its own reason, each once.
    [new ApiError(502, "powermax: metrics database vm:8427 is not answering (connection refused)\npowermax: metrics database vm:8427 is not answering (connection refused); ontap: metrics database vm:8427 is not answering (connection refused)"), false,
      "powermax: metrics database vm:8427 is not answering (connection refused); ontap: metrics database vm:8427 is not answering (connection refused)"],
    [new ApiError(500, "query failed"), false, "query failed"],
    [new ApiError(500, "HTTP 500"), true, "The SANset service is not answering (HTTP 500). It may be restarting"],
  ];
  for (const [e, down, want] of cases) {
    assert.equal(apiDown(e), down, `apiDown(${String(e)})`);
    assert.equal(errorText(e), want);
  }
  assert.equal(notReached(new ApiError(502, "HTTP 502")), "SANset's API is not answering.");
  assert.equal(notReached(new ApiError(502, "metrics database vm:8427 is not answering (timed out)")), "Metrics are not reachable.");
});
