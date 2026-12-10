// Settings > Sources: a source (MDS "nxapi http port") may use http://.
import { test } from "node:test";
import assert from "node:assert/strict";
import { urlScheme, withScheme } from "../src/pages/sourceurl.ts";

test("http or https on a source URL", () => {
  assert.equal(urlScheme("http://mds-a-1"), "http");
  assert.equal(urlScheme("HTTP://mds-a-1:8080"), "http");
  assert.equal(urlScheme("https://mds-a-1"), "https");
  assert.equal(urlScheme("mds-a-1"), "https");
  assert.equal(withScheme("https://mds-a-1:443", "http", "mds"), "http://mds-a-1");
  assert.equal(withScheme("http://mds-a-1:80", "https", "mds"), "https://mds-a-1");
  assert.equal(withScheme("https://mds-a-1:8443", "http", "mds"), "http://mds-a-1:8443");
  assert.equal(withScheme("https://unis:8443", "http"), "http://unis:8443");
});
