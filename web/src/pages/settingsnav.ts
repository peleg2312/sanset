// Settings navigation: the sections in a few groups, and old links mapped to them. No value imports:
// node --test loads it (test/settingsnav.test.ts).

export type SettingsTab = { id: string; label: string; purpose: string };
export type SettingsGroup = { label: string; tabs: SettingsTab[] };

// Each section's line under the page title says what it is for.
export const SETTINGS_GROUPS: SettingsGroup[] = [
  {
    label: "Sources",
    tabs: [
      { id: "sources", label: "Sources", purpose: "Which vCenters, arrays and switches SANset reads, and how often. Their status is on the Sources page." },
      { id: "sites", label: "Sites", purpose: "Your data centers: their names, which vCenters, arrays and switches are at each, and each source's site." },
      { id: "netapp", label: "NetApp", purpose: "Which NetApp clusters and SVMs from Harvest SANset watches, and which it leaves out." },
      { id: "metrics", label: "Metrics", purpose: "Built-in or external VictoriaMetrics, and where Harvest comes from. Applies live." },
    ],
  },
  {
    label: "Rules and thresholds",
    tabs: [
      { id: "thresholds", label: "Thresholds", purpose: "When SANset calls a VM, port or director slow or busy." },
      { id: "golden", label: "Golden rules", purpose: "Switch config sections that every MDS switch (or every switch of one fabric) must have alike." },
      { id: "dates", label: "End dates", purpose: "Licences and support contracts to warn about before they end." },
    ],
  },
  {
    label: "People and owners",
    tabs: [
      { id: "owners", label: "Owners", purpose: "Who owns each storage group or pool on the Capacity page." },
      { id: "tickets", label: "Tickets", purpose: "How \"Copy as ticket\" words a ticket, so it fits your ticket system." },
      { id: "signin", label: "Sign-in", purpose: "Who may sign in with Active Directory, and who may change settings." },
    ],
  },
  {
    label: "AI",
    tabs: [
      { id: "ai", label: "AI gateway", purpose: "The on-site model behind Ask SANset and Check a change, and which features may use it." },
      { id: "aiactivity", label: "AI activity", purpose: "Every model call: who asked, tokens, tools, and values not found in the data." },
      { id: "brain", label: "Brain", purpose: "The storage team's Claude Code brain in GitLab: skills, notes and MCP servers for Ask SANset." },
      { id: "mcp", label: "MCP server", purpose: "SANset's own read-only MCP server for Claude Code: turn it on, make tokens, download the plugin with skills." },
    ],
  },
  {
    label: "System",
    tabs: [
      { id: "system", label: "Version and upgrades", purpose: "The installed version and its upgrades, and what is set at install in config.yaml." },
      { id: "gamelab", label: "Game lab", purpose: "Whether lab game days may change lab systems themselves, and when they undo." },
      { id: "history", label: "History", purpose: "The last 30 changes made on this screen, and by whom." },
    ],
  },
];

export const SETTINGS_TABS: SettingsTab[] = SETTINGS_GROUPS.flatMap((g) => g.tabs);

// Other names a link may use for a section: the API section names (settings.go), the old tab labels
// and #anchors. Lower case, spaces and dashes as "_".
const ALIAS: Record<string, string> = {
  source: "sources", collectors: "sources",
  site: "sites",
  netapp_exclude: "netapp", harvest: "metrics", metrics_db: "metrics", victoriametrics: "metrics",
  threshold: "thresholds", golden_rules: "golden",
  expiries: "dates", end_dates: "dates", licences: "dates", licenses: "dates",
  owner: "owners", capacity_owners: "owners",
  ticket: "tickets",
  auth: "signin", sign_in: "signin", ldap: "signin",
  mcp_server: "mcp", plugin: "mcp", tokens: "mcp",
  ai_gateway: "ai", ai_activity: "aiactivity", activity: "aiactivity",
  upgrade: "system", upgrades: "system", version: "system",
  game_lab: "gamelab", lab: "gamelab",
  changes: "history",
};

const ids = new Set(SETTINGS_TABS.map((t) => t.id));
const norm = (s: string) => decodeURIComponent(s).trim().toLowerCase().replace(/^#/, "").replace(/[\s-]+/g, "_");

/** The section a ?tab= value or #anchor names, or "" when it names none. */
export function settingsTabOf(name: string): string {
  if (!name) return "";
  let k = "";
  try { k = norm(name); } catch { return ""; }
  if (ids.has(k)) return k;
  return Object.hasOwn(ALIAS, k) ? ALIAS[k] : "";
}

/** The section to show: ?tab= first, then the #anchor, else Sources. */
export function resolveSettingsTab(tab: string, hash: string): string {
  return settingsTabOf(tab) || settingsTabOf(hash) || "sources";
}

export const groupOf = (id: string) => SETTINGS_GROUPS.find((g) => g.tabs.some((t) => t.id === id));

/** A source's row on the Sources page: its type opened and the row shown. */
export const sourceStatusLink = (name: string, type: string) =>
  `/sources?open=${encodeURIComponent(type)}&src=${encodeURIComponent(name)}`;

/** A source's edit form in Settings > Sources. */
export const sourceEditLink = (name: string) => `/settings?tab=sources&edit=${encodeURIComponent(name)}`;
