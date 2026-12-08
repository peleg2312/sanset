// Links between pages (round 5 link hunt): old switch-page links still open the right tab, and no link in the UI or the API names a page or filter that does not exist.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { hubKeep, switchTab } from "../src/links.ts";

const tabs = ["ports", "connected", "isls", "optics", "congestion", "flows", "health", "log", "changes"];

test("switch page: old #config and ?cfg= links open the Changes tab", () => {
  const cases: [string, string, string, string][] = [
    ["ports", "", "", "ports"], // no tab in the URL
    ["ports", "", "#config", "changes"], // bookmark from before the tabs
    ["ports", "2026-12-07", "#config", "changes"],
    ["ports", "2026-12-07", "", "changes"],
    ["config", "", "", "changes"],
    ["optics", "", "", "optics"],
    ["optics", "2026-12-07", "", "optics"], // an explicit tab wins
    ["nonsense", "", "", "ports"],
  ];
  for (const [tab, cfg, hash, want] of cases) assert.equal(switchTab(tab, cfg, hash, tabs), want, `${tab} ${cfg} ${hash}`);
});

test("hub tabs carry the array, fabric and switch to the next page", () => {
  assert.equal(hubKeep(""), "");
  assert.equal(hubKeep("?array=000120000001&range=7d"), "?array=000120000001");
  assert.equal(hubKeep("?fabric=A&sw=mds-a01&kind=culprit"), "?fabric=A&sw=mds-a01");
  assert.equal(hubKeep("?q=x&sort=name"), "");
});

function files(dir: string, ext: RegExp): string[] {
  return readdirSync(dir).flatMap((n) => {
    const p = join(dir, n);
    return statSync(p).isDirectory() ? files(p, ext) : ext.test(n) ? [p] : [];
  });
}

test("no link names a page or filter that is not there", () => {
  const root = join(import.meta.dirname, "..", "..");
  const all = [...files(join(root, "web", "src"), /\.tsx?$/), ...files(join(root, "internal"), /(?<!_test)\.go$/)];
  const bad: [RegExp, string][] = [
    [/["`]\/fabric\/congestion["`]/, "/fabric/<name> is a switch: Congestion is /congestion"],
    [/\/fabric\/[^"`\s]*#config/, "the switch config is the Changes tab: ?tab=changes"],
    [/\/switch-health\?switch=/, "Switch health has no ?switch=: /fabric/<switch>?tab=health"],
    [/\/luns\?kind=(powerflex|netapp)/, "the LUN list has no such kind: it lists nothing"],
  ];
  const found: string[] = [];
  for (const f of all) {
    const s = readFileSync(f, "utf8");
    for (const [re, why] of bad) if (re.test(s)) found.push(`${f.slice(root.length + 1)}: ${why}`);
  }
  assert.deepEqual(found, []);
});
