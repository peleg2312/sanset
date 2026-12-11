// Team views keep the page's filters without its paging; the API reference search matches every word.
import { test } from "node:test";
import assert from "node:assert/strict";
import { routeMatch, viewQuery } from "../src/components/teamviews.ts";

test("viewQuery drops paging, keeps filters and sort", () => {
  assert.equal(viewQuery("?slow=1&sort=-lat&offset=50"), "slow=1&sort=-lat");
  assert.equal(viewQuery("?page=3"), "");
  assert.equal(viewQuery(""), "");
  assert.equal(viewQuery("?q=db%2001&vc=vc01"), "q=db+01&vc=vc01");
});

test("routeMatch: every word, any order, case ignored", () => {
  const t = "GET /api/vms VMs with their latency q vc sort";
  assert.equal(routeMatch("", t), true);
  assert.equal(routeMatch("vms latency", t), true);
  assert.equal(routeMatch("LATENCY get", t), true);
  assert.equal(routeMatch("luns", t), false);
});
