// Click through the VM page's disk chart on a running SANset UI: Latency, IOPS, Throughput and back, with the
// "Array, at its own pace" overlay on and off, on VMs whose Aria keeps peaks and ones that do not. Fails on any
// uncaught page error or the page's "hit an error" panel (site crash 2026-12-10: Latency -> IOPS -> Latency).
// Not part of CI (needs a live stack and a browser), like crawl.mjs.
//
//   node web/test/charttoggle.mjs [url] [--vms vc01/db00001,vc03/db00033] [--n 4]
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

const b = await chromium.launch();
const page = await b.newPage({ viewport: { width: 1440, height: 1000 } });
const errors = [];
page.on("pageerror", (e) => errors.push(e.message));

let vms = opt("vms", "").split(",").filter(Boolean);
if (!vms.length) {
  // The slowest VMs (latency, so peaks and array numbers are likely) and a few plain ones.
  const n = Number(opt("n", "4"));
  const get = async (q) => (await (await page.request.get(`${base}/api/vms?limit=${n}&${q}`)).json()).Rows ?? [];
  vms = [...await get("sort=-latency"), ...await get("sort=name")].map((r) => `${r.VC}/${r.Name}`);
}

const seqs = [
  ["Latency", "IOPS", "Latency"],
  ["Latency", "Throughput", "Latency"],
  ["IOPS", "Throughput", "IOPS", "Latency", "Throughput", "Latency"],
];
let fail = 0;
for (const vm of vms) {
  for (const arrayOn of [false, true]) {
    for (const seq of seqs) {
      errors.length = 0;
      await page.goto(`${base}/vms/${vm}`, { waitUntil: "networkidle" }).catch(() => {});
      const seg = page.getByRole("group", { name: "What to chart" });
      if (!(await seg.count())) { console.log(`${vm}: no disk chart`); break; }
      const peaks = await page.locator(".lat-legend").innerText().then((t) => /worst 20 s/.test(t)).catch(() => false);
      if (arrayOn) { await page.getByRole("button", { name: "Array, at its own pace" }).click({ timeout: 5000 }).catch(() => {}); await page.waitForTimeout(800); }
      for (const v of seq) {
        // A crash replaces the page with the error panel: the buttons are gone.
        if (!(await seg.getByRole("button", { name: v, exact: true }).click({ timeout: 5000 }).then(() => true, () => false))) break;
        await page.waitForTimeout(400);
        // Hover the plot too: the legend reads the hovered column.
        await page.locator(".lat-plot").hover({ position: { x: 200, y: 60 } }).catch(() => {});
        if (v === "Latency" && arrayOn) {
          const tog = page.getByRole("button", { name: "Array, at its own pace" });
          if ((await tog.getAttribute("aria-pressed", { timeout: 5000 }).catch(() => "gone")) === "false") { await tog.click(); await page.waitForTimeout(600); }
        }
      }
      const crashed = await page.getByText(/hit an error/i).count();
      const ok = !crashed && errors.length === 0;
      if (!ok) fail++;
      console.log(`${ok ? "ok  " : "FAIL"} ${vm} peaks=${peaks} array=${arrayOn} ${seq.join(">")}${ok ? "" : `: ${errors[0] ?? "error panel"}`}`);
    }
  }
}
await b.close();
console.log(fail ? `${fail} failed` : "all passed");
process.exit(fail ? 1 : 0);
