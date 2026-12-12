// Rules of hooks, the part that broke the VM page (React #310, 2026-12-12): no hook call after an early
// return in a component's body. A static check over src: in each top-level function, once a line at the
// body's own indent returns (`  if (...) return ...;` or `  return ...`), no later line at that indent may
// call a hook (`use...(`).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

function files(dir: string): string[] {
  return readdirSync(dir).flatMap((f) => {
    const p = join(dir, f);
    return statSync(p).isDirectory() ? files(p) : p.endsWith(".tsx") || p.endsWith(".ts") ? [p] : [];
  });
}

const fnStart = /^(?:export )?(?:default )?function ([A-Za-z0-9_]+)\s*[(<]/;
const earlyReturn = /^ {2}(?:if \(.*\)\s*return\b|return\b)/;
const hookCall = /^ {2}(?!\s).*\buse[A-Z][A-Za-z0-9]*\(/;

test("no hook after an early return", () => {
  const bad: string[] = [];
  for (const f of files(new URL("../src", import.meta.url).pathname)) {
    const lines = readFileSync(f, "utf8").split("\n");
    let fn = "", returned = 0;
    lines.forEach((l, i) => {
      const m = fnStart.exec(l);
      if (m) { fn = m[1]; returned = 0; return; }
      if (l.startsWith("}")) { fn = ""; return; }
      if (!fn || !/^[A-Zu]/.test(fn)) return; // components and hooks only
      if (returned && hookCall.test(l)) bad.push(`${f.split("/src/")[1]}:${i + 1} ${fn}: hook after the return on line ${returned}`);
      if (earlyReturn.test(l)) returned = returned || i + 1;
    });
  }
  assert.deepEqual(bad, []);
});
