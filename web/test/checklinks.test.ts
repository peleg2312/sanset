// The Setup checks page opens a check from ?open=<id> (ChecksPage), or shows only some with ?ids=a,b (counts.go). Links that said ?check= landed on the
// page with nothing opened (incident signals, the incident "Check" element, the daily report).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

function files(dir: string, ext: RegExp): string[] {
  return readdirSync(dir).flatMap((n) => {
    const p = join(dir, n);
    return statSync(p).isDirectory() ? files(p, ext) : ext.test(n) ? [p] : [];
  });
}

test("links to Setup checks use ?open=", () => {
  const bad = [...files(join(import.meta.dirname, "..", "src"), /\.tsx?$/), ...files(join(import.meta.dirname, "..", "..", "internal", "api"), /(?<!_test)\.go$/)].filter((f) => /\/checks\?(?!open=|ids=)/.test(readFileSync(f, "utf8")));
  assert.deepEqual(bad, []);
});
