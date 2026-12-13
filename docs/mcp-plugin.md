# SANset MCP server and Claude Code plugin

SANset serves its read-only tools to Claude Code at `/mcp` (protocol details
and the tool list: docs/ai.md section 1). Since this change it is set up on
**Settings > AI > MCP server**, and the brain gets it as a **Claude Code
plugin** (skills + agents + `.mcp.json`), not a bare MCP entry.

## Settings > MCP server

- **On/off.** Off until an admin turns it on (or on, as before, when
  `api.mcp.tokens_file` is set and nobody changed the switch). Off: `/mcp`
  answers 503.
- **Tokens.** New token: a client name (`brain-san`, `gilad-laptop`) and an
  expiry (never, 30, 90, 365 days). The token (`sanset_mcp_...`) is shown
  **once**. SANset keeps only its SHA-256, its last 4 characters, who made it
  and when. Revoke: every api pod refuses it within 30 seconds. Tokens never go
  to logs; the audit log and `sanset_ai_tool_calls_total` name the client.
- **Where it is kept.** Helm install: Secret `<release>-mcp`, key
  `clients.json` (made once, `helm.sh/resource-policy: keep`, Helm keeps it
  across upgrades; the api's Role may `get`/`update` that Secret only; values
  `mcpServer.secret`, default true). One process (dev, demo rig): the file
  `mcp-clients.json` in `api.snapshot_dir`. Browser demo: memory.
- **`api.mcp.tokens_file`** still works next to it; those clients show as
  "file" and are changed in that file.
- **What it gives.** Every tool (grouped), every recipe (MCP prompt) and
  resource, and the plugin's skills and agents, read live from the running
  version.
- Every change goes into Settings > History.

API: `GET /api/mcp`, `PUT /api/mcp/on {On}`, `POST /api/mcp/tokens {Name, Days}`
(answers the token once, `Cache-Control: no-store`), `DELETE /api/mcp/tokens/{name}`,
`POST /api/mcp/plugin {URL, Token?}` (zip). Changes need the Settings edit
right (`api.settings.editors`, admin group). The plugin download embeds a token
only if SANset accepts it now.

## The plugin

Download on Settings > MCP server, either:

- **with a new token inside** (button right after making a token), for one
  person or a private brain checkout, or
- **without a token**: `.mcp.json` reads `${SANSET_MCP_TOKEN}` from the
  environment. Use this one for a git repository.

The zip is a local marketplace:

```
sanset-claude-plugin/
  .claude-plugin/marketplace.json     marketplace "sanset-local"
  README.md                           install steps, the URL it was made for
  sanset/
    .claude-plugin/plugin.json        plugin "sanset", version = SANset version
    .mcp.json                         server "sanset": http, <URL>/mcp, Bearer token
    TOOLS.md                          every tool and prompt of this SANset version
    skills/<name>/SKILL.md            /sanset:<name>
    agents/<name>.md                  read-only subagents
```

Install: `claude plugin marketplace add ./sanset-claude-plugin` then
`claude plugin install sanset@sanset-local` (or `/plugin ...` inside Claude
Code; `claude --plugin-dir ./sanset-claude-plugin/sanset` to try it). For the
team brain (paas-brain-<team> layout): copy `sanset/` next to the team plugin
and add `{"name": "sanset", "source": "./sanset"}` to the brain's
`marketplace.json`. Tools show as `mcp__plugin_sanset_sanset__<tool>`.

Internal CA: start Claude Code with `NODE_EXTRA_CA_CERTS=<corp-ca.pem>`.

Skills: `san-triage` (router), `slow-vm`, `openshift-volume`,
`maintenance-impact`, `lun-removal`, `capacity-review`, `change-check`,
`fabric-health`, `morning-check`, `array-upgrade`. Agents: `san-investigator`,
`capacity-planner`, `change-reviewer` (Write, Edit and NotebookEdit denied).
No hooks: the MCP tools are read-only by construction.

The skill and agent files live in `internal/mcpplugin/plugin/sanset/`
(embedded in the binary); `TestPluginSkillsNameRealTools` fails when a skill
names a tool or prompt SANset does not have. `plugin.json`, `.mcp.json`,
`marketplace.json`, `README.md` and `TOOLS.md` are written per download
(`internal/mcpplugin/plugin.go`).
