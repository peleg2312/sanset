// The built UI must run in the site's browsers: Chrome/Edge 109 and Firefox ESR 115 (vite.config.ts build.target).
// The build lowers syntax but does not polyfill APIs or rewrite CSS features, so this scans web/dist for the ones
// those browsers lack. Run after `npm run build` (npm test does both checks when dist exists).
import { test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

const dir = join(import.meta.dirname, "..", "dist", "assets");
const files = existsSync(dir) ? readdirSync(dir) : [];
const read = (ext: string) => files.filter((f) => f.endsWith(ext)).map((f) => [f, readFileSync(join(dir, f), "utf8")] as const);

// JS APIs newer than Chrome 109 / Firefox 115, by the name the minifier keeps.
const js: [RegExp, string][] = [
  [/\.toSorted\(/, "Array.toSorted (Chrome 110, FF 115 ok): use [...a].sort()"],
  [/\.toReversed\(|\.toSpliced\(/, "Array.toReversed/toSpliced (Chrome 110)"],
  [/Object\.groupBy|Map\.groupBy/, "Object/Map.groupBy (Chrome 117, FF 119)"],
  [/Promise\.withResolvers/, "Promise.withResolvers (Chrome 119, FF 121)"],
  [/Array\.fromAsync/, "Array.fromAsync (Chrome 121)"],
  [/\.(isSubsetOf|isSupersetOf|isDisjointFrom|symmetricDifference)\(/, "Set methods (Chrome 122, FF 127)"],
  [/Intl\.Segmenter/, "Intl.Segmenter (FF 125)"],
  [/URL\.canParse|URL\.parse\(/, "URL.canParse/parse (Chrome 120/126)"],
  [/AbortSignal\.any/, "AbortSignal.any (Chrome 116, FF 124)"],
  [/crypto\.randomUUID/, "crypto.randomUUID (HTTPS only)"],
];
// CSS features newer than Chrome 109 / Firefox 115.
const css: [RegExp, string][] = [
  [/@starting-style/, "@starting-style (Chrome 117, FF 129)"],
  [/color-mix\(/, "color-mix() (Chrome 111, FF 113)"],
  [/@container|container-type/, "container queries (Chrome 105 ok, FF 110 ok, but keep out: untested)"],
  [/text-wrap\s*:\s*(balance|pretty)/, "text-wrap (Chrome 114, FF 121)"],
  [/@scope/, "@scope (Chrome 118, FF none)"],
  [/light-dark\(/, "light-dark() (Chrome 123)"],
  [/\{[^{}]*&[^{}]*\{/, "CSS nesting (Chrome 112, FF 117)"],
  [/(^|[;{])\s*(translate|scale|rotate)\s*:/, "individual transform properties ok, listed to keep in mind"],
];
// :has() is Firefox 121+. Only where losing it is harmless (a hover tint, a line break that happens anyway).
const hasOK = [".hm-rows li:has(", ".st-rep:has("];

test("built JS uses no API the site's browsers lack", { skip: files.length === 0 && "no web/dist: run npm run build" }, () => {
  for (const [f, src] of read(".js")) for (const [re, what] of js) assert.ok(!re.test(src), `${f}: ${what}`);
});

test("built CSS uses no feature the site's browsers lack", { skip: files.length === 0 && "no web/dist: run npm run build" }, () => {
  for (const [f, src] of read(".css")) {
    for (const [re, what] of css) if (!what.includes("ok, listed")) assert.ok(!re.test(src), `${f}: ${what}`);
    for (const m of src.matchAll(/[^{}]*:has\(/g)) {
      const sel = m[0].trim();
      assert.ok(hasOK.some((h) => sel.includes(h)), `${f}: ":has()" in "${sel}": Firefox ESR 115 ignores the whole rule; add a fallback and list it in hasOK`);
    }
    // field-sizing (Chrome 123, FF none) only inside @supports.
    for (const m of src.matchAll(/field-sizing/g)) {
      const before = src.slice(0, m.index);
      assert.ok(before.lastIndexOf("@supports") > before.lastIndexOf("}}"), `${f}: field-sizing outside @supports`);
    }
  }
});

// navigator.clipboard is missing when the UI is opened over plain HTTP: copy buttons go through copyText (format.ts).
test("only copyText touches navigator.clipboard", () => {
  const src = join(import.meta.dirname, "..", "src");
  const walk = (d: string): string[] => readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(join(d, e.name)) : [join(d, e.name)]));
  for (const f of walk(src)) {
    if (!/\.tsx?$/.test(f) || f.endsWith("format.ts")) continue;
    assert.ok(!readFileSync(f, "utf8").includes("navigator.clipboard"), `${f}: use copyText from format.ts`);
  }
});
