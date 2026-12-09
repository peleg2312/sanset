// Takes the guide's screenshots from a running SANset (demo estate).
// node docs/guide/build/shots.cjs [BASE_URL] [OUT_DIR]   (NODE_PATH=$(npm root -g) for playwright)
// Default: http://127.0.0.1:8081 -> docs/guide/shots. JPEG, 1440 wide, top of each page.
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
  ["incidents", "/incidents"],
  ["investigations", "/investigations"],
  ["ask", "/ask?q=" + encodeURIComponent("What is slow right now?"), 1000, 6000],
  ["report", "/report", 1100],
  ["vms", "/vms"],
  ["vm", "/vms/vcsa-prod-01/ora-prod-db71", 1300, 4000],
  ["vm-healthy", "/vms/vcsa-prod-01/vdi-a-0014", 1100],
  ["host", "/hosts/vcsa-prod-01/esx-r07-15", 1100],
  ["luns", "/luns"],
  ["lun", "/luns/naa.6000097000079004125330000000000d", 1200, 4000],
  ["arrays", "/arrays"],
  ["array", "/arrays/000197900412", 1100],
  ["ocp", "/ocp"],
  ["heatmap", "/heatmap"],
  ["health", "/health"],
  ["neighbours", "/neighbours"],
  ["replication", "/replication"],
  ["ransomware", "/ransomware"],
  ["fabric", "/fabric", 1100],
  ["switch", "/fabric/mds-a-01", 1100],
  ["fi", "/fabric/fi/ucs-dc1/A", 1100, 3500],
  ["fabric-map", "/fabric-map", 1000, 3500],
  ["zones", "/zones"],
  ["devices", "/devices"],
  ["top-ports", "/top-ports"],
  ["switch-inventory", "/switch-inventory"],
  ["congestion", "/congestion"],
  ["flows", "/flows"],
  ["optics", "/optics"],
  ["switch-health", "/switch-health"],
  ["switch-config", "/switch-config"],
  ["checks", "/checks"],
  ["capacity", "/capacity", 1100],
  ["reclaim", "/reclaim", 1100],
  ["history", "/history"],
  ["events", "/events"],
  ["rollouts", "/rollouts"],
  ["change", "/change"],
  ["whatif", "/whatif"],
  ["advisories", "/advisories"],
  ["impact", "/impact?kind=switch&value=mds-a-01", 1100, 4000],
  ["impact-host", "/impact?kind=host&value=vcsa-prod-01%2Fesx-r07-15", 1100, 4000],
  ["alerts", "/alerts"],
  ["sources", "/sources"],
  ["settings", "/settings"],
  ["settings-sites", "/settings?tab=sites"],
  ["settings-system", "/settings?tab=system"],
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
