// Settings and Sources at a phone (375 px) and a desktop (1440 px): every Settings section and the Sources page
// must fit the window with no sideways scroll, and old Settings links (?tab=auth, #thresholds) must open the
// section they meant. Saves a screenshot of each to --out. Fails on any element wider than the window (outside
// a scroll box), a page error, or a wrong section. Not part of CI (needs a live stack and a browser), like crawl.mjs.
//
//   node web/test/settingswidth.mjs [url] [--out /tmp/settingswidth] [--sizes 375x812,1440x900]
import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { createRequire } from "node:module";
import { execSync } from "node:child_process";

const require = createRequire(import.meta.url);
const { chromium } = (() => {
  for (const dir of [...(process.env.NODE_PATH ?? "").split(":").filter(Boolean), null]) {
    try { return require(dir ? join(dir, "playwright") : "playwright"); } catch { /* next */ }
  }
  return require(join(execSync("npm root -g").toString().trim(), "playwright"));
})();

const args = process.argv.slice(2);
const opt = (name, def) => { const i = args.indexOf(`--${name}`); return i >= 0 ? args[i + 1] : def; };
const base = new URL(args.find((a) => /^https?:/.test(a)) ?? "http://127.0.0.1:18100").origin;
const out = opt("out", "/tmp/settingswidth");
const sizes = opt("sizes", "375x812,1440x900").split(",").map((s) => s.split("x").map(Number));
mkdirSync(out, { recursive: true });

// Section ids from settingsnav.ts, read at run time so a new section is checked too.
const nav = readFileSync(new URL("../src/pages/settingsnav.ts", import.meta.url), "utf8");
const ids = [...nav.matchAll(/\{ id: "(\w+)", label: "([^"]+)"/g)].map((m) => ({ id: m[1], label: m[2] }));
const label = Object.fromEntries(ids.map((x) => [x.id, x.label]));
// [path, the section it must open (or "" for a page that is not Settings)]
const pages = [
  ...ids.map((x) => [`/settings?tab=${x.id}`, x.id]),
  ["/settings?tab=auth", "signin"], ["/settings?tab=expiries", "dates"], ["/settings#thresholds", "thresholds"],
  ["/settings?tab=upgrade", "system"], ["/settings", "sources"],
  ["/sources", ""], ["/sources?open=unisphere", ""],
];

const wide = () => {
  const vw = document.documentElement.clientWidth;
  const clip = (el) => {
    for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
      const ox = getComputedStyle(p).overflowX;
      if (ox !== "visible") return p.getBoundingClientRect().right <= vw + 1;
    }
    return false;
  };
  const bad = [];
  for (const el of document.querySelectorAll("main *")) {
    const r = el.getBoundingClientRect();
    if (r.width === 0 || r.right <= vw + 1 || clip(el)) continue;
    bad.push(`${el.tagName.toLowerCase()}${el.className && typeof el.className === "string" ? "." + el.className.trim().split(/\s+/).join(".") : ""} right=${Math.round(r.right)}`);
  }
  return { vw, sw: document.documentElement.scrollWidth, bad: bad.slice(0, 8), n: bad.length };
};

const b = await chromium.launch();
let fail = 0;
for (const [w, h] of sizes) {
  const page = await b.newPage({ viewport: { width: w, height: h } });
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  for (const [path, want] of pages) {
    errors.length = 0;
    await page.goto(base + path, { waitUntil: "networkidle" }).catch(() => {});
    await page.waitForTimeout(500);
    const r = await page.evaluate(wide);
    const probs = [];
    if (r.sw > r.vw + 1) probs.push(`page ${r.sw} px wide`);
    if (r.n) probs.push(`${r.n} elements past the edge: ${r.bad.join(", ")}`);
    if (errors.length) probs.push(`errors: ${errors.join("; ")}`);
    if (want) {
      // The open section: the select on a phone, the marked list entry on a desktop.
      const got = w < 1400
        ? await page.locator(".set-pick select").inputValue().catch(() => "")
        : await page.locator('.set-nav [aria-current="page"]').innerText().then((t) => ids.find((x) => x.label === t.trim())?.id ?? t).catch(() => "");
      if (got !== want) probs.push(`opened ${got || "nothing"}, want ${want} (${label[want]})`);
    }
    const shot = join(out, `${w}-${path.replace(/[^a-z0-9]+/gi, "_").replace(/^_|_$/g, "") || "root"}.png`);
    await page.screenshot({ path: shot, fullPage: true });
    console.log(`${probs.length ? "FAIL" : "ok  "} ${w} ${path}${probs.length ? ": " + probs.join("; ") : ""}`);
    if (probs.length) fail++;
  }
  await page.close();
}
await b.close();
console.log(fail ? `${fail} failed; screenshots in ${out}` : `all fit; screenshots in ${out}`);
process.exit(fail ? 1 : 0);
