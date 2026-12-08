// Crawl a running SANset UI and report what a user would hit: console errors and warnings, failed or
// 4xx/5xx API calls, uncaught exceptions, CSP violations, empty pages, stray "NaN"/"undefined"/"null"/
// "[object Object]"/"Infinity" text, and load time. Not part of CI (needs a live stack and a browser).
//
//   node web/test/crawl.mjs [url] [--max 600] [--per 3] [--sizes 1440x900,1280x720]
//                                                    [--settle 1200] [--par 2] [--slowapi 3000] [--no-tabs] [--json out.json]
//
// Starts at every route in web/src/main.tsx (parsed at run time) plus the nav, then follows every
// internal link found, deduped by route pattern + query keys with a few samples of each.
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";
import { execSync } from "node:child_process";

// Playwright is not a web/ dependency: take it from node_modules, NODE_PATH or the global npm root.
const require = createRequire(import.meta.url);
const { chromium } = (() => {
  for (const dir of [...(process.env.NODE_PATH ?? "").split(":").filter(Boolean), null]) {
    try { return require(dir ? join(dir, "playwright") : "playwright"); } catch { /* next */ }
  }
  return require(join(execSync("npm root -g").toString().trim(), "playwright"));
})();

const args = process.argv.slice(2);
const opt = (name, def) => {
  const i = args.indexOf(`--${name}`);
  return i >= 0 ? args[i + 1] : def;
};
const base = new URL(args.find((a) => /^https?:/.test(a)) ?? "http://127.0.0.1:18105").origin;
const MAX = +opt("max", 600);
const PER = +opt("per", 3);
const SETTLE = +opt("settle", 1200);
const PAR = +opt("par", 2);
const SLOWAPI = +opt("slowapi", 3000);
const TABS = !args.includes("--no-tabs");
const sizes = opt("sizes", "1440x900,1280x720").split(",").map((s) => s.split("x").map(Number));
const jsonOut = opt("json", "");

// Route patterns from main.tsx; a hard-coded fallback keeps the script usable on its own.
let routes = ["", "vms", "luns", "arrays", "fabric", "settings"];
try {
  const src = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "../src/main.tsx"), "utf8");
  routes = ["", ...[...src.matchAll(/<Route path="([^"*]+)"/g)].map((m) => m[1])];
} catch { /* not in the repo: use the fallback */ }
const patterns = routes.map((r) => ({
  route: "/" + r,
  re: new RegExp("^/" + r.split("/").map((s) => (s.startsWith(":") ? "[^/]+" : s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))).join("/") + "/?$"),
}));
const patternOf = (u) => {
  const p = patterns.find((x) => x.re.test(decodeURIComponent(u.pathname)));
  const keys = [...new Set(u.searchParams.keys())].sort().join(",");
  return (p ? p.route : "UNMATCHED " + u.pathname) + (keys ? "?" + keys : "");
};

const BAD = /\bNaN\b|\bundefined\b|\bnull\b|\[object Object\]|\bInfinity\b/g;
// "1 LUNs match": a count of one with a plural noun.
const ONE = /(^|[^\d.,:])1 (LUNs|VMs|ESXi hosts|hosts|volumes|storage groups|groups|switches|ports|paths|arrays|items|owners|datastores|changes|incidents|days|hours|minutes|matches)\b/;
// Static seeds: routes without params.
const seeds = patterns.filter((p) => !p.route.includes(":")).map((p) => base + p.route);

async function crawl(browser, [w, h]) {
  const ctx = await browser.newContext({ viewport: { width: w, height: h } });
  await ctx.addInitScript(() => {
    window.__csp = [];
    document.addEventListener("securitypolicyviolation", (e) =>
      window.__csp.push(`${e.violatedDirective} ${e.blockedURI}`));
  });
  const queue = [...seeds];
  const seen = new Set(queue);
  const perPattern = new Map();
  const results = [];
  const want = (href) => {
    let u;
    try { u = new URL(href, base); } catch { return; }
    if (u.origin !== base || u.pathname.startsWith("/api/") || /\.\w{2,4}$/.test(u.pathname)) return;
    u.hash = "";
    const key = u.pathname + u.search;
    if (seen.has(key) || seen.has(u.href)) return;
    const pat = patternOf(u);
    const n = perPattern.get(pat) ?? 0;
    if (n >= PER) return;
    perPattern.set(pat, n + 1);
    seen.add(key);
    queue.push(u.href);
  };
  for (const s of seeds) perPattern.set(patternOf(new URL(s)), 1);

  async function visit(page, url) {
    const r = { url, pattern: patternOf(new URL(url)), console: [], api: [], exceptions: [], csp: [], bad: [], slowApi: [], empty: false };
    const onConsole = (m) => {
      if (m.type() !== "error" && m.type() !== "warning") return;
      const t = m.text();
      (/Content Security Policy/i.test(t) ? r.csp : r.console).push(`${m.type()}: ${t.slice(0, 300)}`);
    };
    const onErr = (e) => r.exceptions.push(String(e.stack ?? e).slice(0, 400));
    const sent = new Map();
    const onReq = (req) => sent.set(req, Date.now());
    const onResp = (res) => {
      if (res.status() >= 400) r.api.push(`${res.status()} ${res.request().method()} ${res.url().replace(base, "")}`);
    };
    // Slow API answers (headers after SLOWAPI ms) name the call behind a slow page.
    const onDone = (req) => {
      const ms = Date.now() - (sent.get(req) ?? Date.now());
      if (ms >= SLOWAPI && req.url().includes("/api/")) r.slowApi.push(`${ms}ms ${req.url().replace(base, "").slice(0, 120)}`);
    };
    const onFail = (req) => {
      const f = req.failure()?.errorText ?? "";
      if (!/ERR_ABORTED|NS_BINDING_ABORTED/.test(f)) r.api.push(`FAILED ${req.method()} ${req.url().replace(base, "")} ${f}`);
    };
    page.on("console", onConsole); page.on("pageerror", onErr); page.on("response", onResp); page.on("request", onReq); page.on("requestfinished", onDone); page.on("requestfailed", onFail);
    const t0 = Date.now();
    try {
      await page.goto(url, { waitUntil: "domcontentloaded", timeout: 30000 });
      await page.waitForLoadState("networkidle", { timeout: 20000 }).catch(() => (r.noIdle = true));
      r.loadMs = Date.now() - t0;
      await page.waitForTimeout(SETTLE);
      const read = () => page.evaluate(() => {
        const main = document.querySelector("main") ?? document.body;
        const links = [...document.querySelectorAll("a[href]")].map((a) => a.getAttribute("href"));
        // Stray values also hide in the header, tooltips, labels and chart text, so those are read too.
        const extra = [document.title, document.body.innerText.replace(main.innerText, ""),
          ...[...document.querySelectorAll("[title],[aria-label]")].map((e) => `${e.getAttribute("title") ?? ""} ${e.getAttribute("aria-label") ?? ""}`),
          ...[...document.querySelectorAll("svg text")].map((t) => t.textContent ?? "")].join("\n");
        return { text: main.innerText, extra, links, csp: window.__csp ?? [], title: document.title };
      });
      let info = await read();
      // A page still swapping in its lazy chunk reads empty for a moment: look once more before calling it empty.
      if (info.text.trim().length < 20) { await page.waitForTimeout(3000); info = await read(); }
      r.title = info.title;
      r.csp.push(...info.csp);
      r.empty = info.text.trim().length < 20;
      for (const line of (info.text + "\n" + info.extra).split("\n")) {
        if (BAD.test(line) || ONE.test(line)) r.bad.push(line.trim().slice(0, 160));
        BAD.lastIndex = 0;
      }
      for (const l of info.links) want(l);
      // Tabs that are buttons, not links: open each (at most 8) so their content is checked too.
      if (TABS) {
        const n = Math.min(8, await page.locator('[role="tab"]:not(a)').count());
        for (let i = 0; i < n; i++) {
          const tab = page.locator('[role="tab"]:not(a)').nth(i);
          if (!(await tab.isVisible().catch(() => false))) continue;
          const name = (await tab.innerText().catch(() => "")).trim().slice(0, 30);
          await tab.click({ timeout: 3000 }).catch(() => {});
          await page.waitForLoadState("networkidle", { timeout: 8000 }).catch(() => {});
          await page.waitForTimeout(600);
          const t = await read().catch(() => null);
          if (!t) continue;
          for (const line of (t.text + "\n" + t.extra).split("\n")) if (line.match(BAD) || ONE.test(line)) r.bad.push(`[tab ${name}] ${line.trim().slice(0, 160)}`);
          if (t.text.trim().length < 20) r.bad.push(`[tab ${name}] empty`);
          for (const l of t.links) want(l);
        }
      }
    } catch (e) {
      r.exceptions.push("navigation: " + String(e.message ?? e).split("\n")[0]);
      r.loadMs = Date.now() - t0;
    }
    page.off("console", onConsole); page.off("pageerror", onErr); page.off("response", onResp); page.off("request", onReq); page.off("requestfinished", onDone); page.off("requestfailed", onFail);
    r.bad = [...new Set(r.bad)];
    return r;
  }

  const crashes = [];
  await Promise.all(Array.from({ length: PAR }, async () => {
    let page = await ctx.newPage();
    let crashed = false;
    const watch = (p) => p.on("crash", () => (crashed = true));
    watch(page);
    while (queue.length && results.length < MAX) {
      const url = queue.shift();
      let r = await visit(page, url);
      // A crashed tab (out of memory, or the machine short of RAM) stays dead: note it, open a new tab and
      // load the page once more there, so one crash does not fail every page after it.
      if (crashed) {
        crashes.push(url);
        await page.close().catch(() => {});
        page = await ctx.newPage();
        crashed = false;
        watch(page);
        r = await visit(page, url);
        r.exceptions.unshift(`tab crashed on the first load${crashed ? " and again on reload" : " (fine on reload)"}`);
        if (crashed) { await page.close().catch(() => {}); page = await ctx.newPage(); crashed = false; watch(page); }
      }
      results.push(r);
      const flags = [r.console.length && `console:${r.console.length}`, r.api.length && `http:${r.api.length}`,
        r.exceptions.length && `exc:${r.exceptions.length}`, r.csp.length && `csp:${r.csp.length}`,
        r.bad.length && `text:${r.bad.length}`, r.empty && "EMPTY"].filter(Boolean).join(" ");
      process.stderr.write(`[${w}] ${results.length} ${r.loadMs}ms ${url.replace(base, "")} ${flags}\n`);
    }
  }));
  await ctx.close();
  return results;
}

const browser = await chromium.launch();
const report = {};
for (const size of sizes) report[size.join("x")] = await crawl(browser, size);
await browser.close();

let problems = 0;
for (const [size, rs] of Object.entries(report)) {
  const bad = rs.filter((r) => r.console.length || r.api.length || r.exceptions.length || r.csp.length || r.bad.length || r.empty);
  problems += bad.length;
  const times = rs.map((r) => r.loadMs).sort((a, b) => a - b);
  const q = (p) => times[Math.min(times.length - 1, Math.floor(p * times.length))];
  console.log(`\n== ${size}: ${rs.length} pages, ${bad.length} with problems, load p50 ${q(0.5)} ms p95 ${q(0.95)} ms max ${q(1)} ms`);
  for (const r of rs.filter((r) => r.loadMs > 5000)) console.log(`  SLOW ${r.loadMs}ms ${r.url.replace(base, "")}${r.slowApi.length ? "  <- " + r.slowApi.join(", ") : ""}`);
  for (const r of bad) {
    console.log(`- ${r.url.replace(base, "")}  [${r.pattern}]`);
    for (const k of ["exceptions", "console", "api", "csp", "bad"]) for (const x of r[k]) console.log(`    ${k}: ${x}`);
    if (r.empty) console.log("    EMPTY main content");
  }
}
if (jsonOut) writeFileSync(jsonOut, JSON.stringify(report, null, 1));
process.exitCode = problems ? 1 : 0;
