// Takes the guide's screenshots from a running SANset (demo estate).
// node docs/guide/build/shots.cjs [BASE_URL] [OUT_DIR]   (NODE_PATH=$(npm root -g) for playwright)
// Default: http://127.0.0.1:8081 -> docs/guide/shots. JPEG, 1440 wide, top of each page.
// Only the shots the guide (web/src/guide/content.ts shot:) and the deck (crops.py) use.
const { chromium } = require("playwright");
const { mkdirSync } = require("node:fs");
const path = require("node:path");

const base = process.argv[2] ?? "http://127.0.0.1:8081";
const out = process.argv[3] ?? path.join(__dirname, "..", "shots");
mkdirSync(out, { recursive: true });
const only = process.env.ONLY ? new Set(process.env.ONLY.split(",")) : null;

// key, path, height (viewport), wait ms after network idle
const shots = [
  ["home", "/", 1100],
  ["ask", "/ask?q=" + encodeURIComponent("What is slow right now?"), 1000, 6000],
  ["report", "/report", 1100],
  ["vms", "/vms"],
  ["vm", "/vms/vcsa-prod-01/ora-prod-db71", 1300, 4000],
  ["host", "/hosts/vcsa-prod-01/esx-r07-15", 1100],
  ["lun", "/luns/naa.6000097000079004125330000000000d", 1200, 4000],
  ["array", "/arrays/000197900412", 1100],
  ["heatmap", "/heatmap"],
  ["fabric", "/fabric", 1100],
  ["switch", "/fabric/mds-a-01", 1100],
  ["fi", "/fabric/fi/ucs-dc1/A", 1100, 3500],
  ["fabric-map", "/fabric-map", 1000, 3500],
  ["checks", "/checks"],
  ["capacity", "/capacity", 1100],
  ["reclaim", "/reclaim", 1100],
  ["history", "/history"],
  ["change", "/change"],
  ["impact", "/impact?kind=switch&value=mds-a-01", 1100, 4000],
  ["alerts", "/alerts"],
  ["sources", "/sources"],
  ["settings", "/settings"],
  ["settings-sites", "/settings?tab=sites"],
  ["settings-system", "/settings?tab=system"],
  ["gameday", "/gameday", 1000, 3000],
  ["guide", "/guide", 1000, 1500],
];

(async () => {
const browser = await chromium.launch();
const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 });
const page = await ctx.newPage();
for (const [key, url, h = 900, wait = 2500] of shots) {
  if (only && !only.has(key)) continue;
  await page.setViewportSize({ width: 1440, height: h });
  const t = Date.now();
  try {
    await page.goto(base + url, { waitUntil: "networkidle", timeout: 90000 });
  } catch (e) { console.error(key, "goto:", e.message.split("\n")[0]); }
  await page.waitForTimeout(wait);
  // wait out loading skeletons (max 30 s)
  for (let i = 0; i < 30 && (await page.locator(".skel, .loading").count()) > 0; i++) await page.waitForTimeout(1000);
  await page.screenshot({ path: `${out}/${key}.jpg`, type: "jpeg", quality: 80 });
  console.log(key, url, `${Date.now() - t} ms`);
}
await browser.close();
})();
