// Open incidents that count as problems of their own (web/src/openincidents.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { ownIncidents } from "../src/openincidents.ts";

test("an incident that holds a root cause is not counted again beside the cause's row", () => {
  const incs = [
    { ID: "a", Open: true, Sources: { rootcause: 1, check: 2 } }, // slow groups on an array (+2 signals)
    { ID: "b", Open: true, Sources: { rootcause: 1 } },
    { ID: "c", Open: true, Sources: { check: 68 } }, // zone members logged in nowhere: no cause stands for it
    { ID: "d", Open: true, Sources: { alert: 1, stale: 1 } },
    { ID: "e", Open: false, Sources: { check: 1 } },
    { ID: "f", Open: true, Sources: {} },
  ];
  assert.deepEqual(ownIncidents(incs, true).map((r) => r.ID), ["c", "d"]);
  // Root causes not known (latency not read): an incident with other signals stands for itself.
  assert.deepEqual(ownIncidents(incs, false).map((r) => r.ID), ["a", "c", "d"]);
});
