// Settings sections in groups; old ?tab= and #anchor links still open the section they meant (pages/settingsnav.ts).
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolveSettingsTab, settingsTabOf, SETTINGS_GROUPS, SETTINGS_TABS, sourceEditLink, sourceStatusLink } from "../src/pages/settingsnav.ts";

test("every section is in exactly one group, and groups are few", () => {
  const ids = SETTINGS_TABS.map((t) => t.id);
  assert.equal(new Set(ids).size, ids.length);
  assert.ok(SETTINGS_GROUPS.length <= 6, `${SETTINGS_GROUPS.length} groups`);
  for (const g of SETTINGS_GROUPS) assert.ok(g.tabs.length > 0 && g.tabs.length <= 5, g.label);
});

test("every section the page draws is in the list, and nothing else", () => {
  const src = readFileSync(new URL("../src/pages/SettingsPage.tsx", import.meta.url), "utf8");
  const drawn = new Set([...src.matchAll(/\{tab === "(\w+)" &&/g)].map((m) => m[1]));
  assert.deepEqual([...drawn].sort(), SETTINGS_TABS.map((t) => t.id).sort());
});

test("old links map to their section", () => {
  const cases: [string, string, string][] = [
    ["", "", "sources"],
    ["sources", "", "sources"],
    ["auth", "", "signin"],
    ["expiries", "", "dates"],
    ["netapp_exclude", "", "netapp"],
    ["game_lab", "", "gamelab"],
    ["upgrade", "", "system"],
    ["AI-gateway", "", "ai"],
    ["aiactivity", "", "aiactivity"],
    ["brain", "#thresholds", "brain"], // ?tab= wins
    ["", "#thresholds", "thresholds"],
    ["mcp", "", "mcp"],
    ["MCP-server", "", "mcp"],
    ["plugin", "", "mcp"],
    ["", "#golden-rules", "golden"],
    ["", "#sign-in", "signin"],
    ["nonsense", "#nonsense", "sources"],
    ["", "#%E0%A4%A", "sources"], // a broken escape is no section
    ["nonsense", "#owners", "owners"],
  ];
  for (const [tab, hash, want] of cases) assert.equal(resolveSettingsTab(tab, hash), want, `${tab} ${hash}`);
  assert.equal(settingsTabOf("constructor"), "");
});

test("links between the two source lists", () => {
  assert.equal(sourceStatusLink("unis 01", "unisphere"), "/sources?open=unisphere&src=unis%2001");
  assert.equal(sourceEditLink("mds-a/1"), "/settings?tab=sources&edit=mds-a%2F1");
});
