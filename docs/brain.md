# SANset and the team brain (GitLab)

The storage team's Claude Code "brain" lives in the site's GitLab: one team
repository with the `paas-brain-<team>` plugin (skills, agents, hooks,
`.mcp.json` with the team's read-only MCP servers, `team.json`), the team's
`knowledge/` (notes, runbooks, incidents and what the brain's hooks learn)
and `rules/`. The seed is the public `storage-mcp-servers` repository
(`brain/teams/publish.py` builds a team repository). The dark site's copy
differs, so SANset assumes as little as it can about the layout.

SANset and the brain use each other:

| Direction | How |
| --- | --- |
| Brain uses SANset | SANset's MCP server `/mcp` in the brain's `.mcp.json` (docs/ai.md section 1). Settings > Brain shows the snippet. |
| SANset uses the brain | SANset reads the team repository from GitLab, and Ask SANset gets the brain's skills, notes and read-only MCP servers. |

Everything stays read only: SANset never writes to the repository, never runs
anything from it, and never calls a tool that changes a system.

## Set it up (Settings > Brain)

1. In GitLab, on the team repository: Settings > Access tokens, a project
   access token with role **Reporter** and scopes **read_api** and
   **read_repository**. Nothing more: it cannot push.
2. In SANset, Settings > Brain: paste the project URL
   (`https://gitlab.corp.local/storage/brain-san`; SANset splits it into the
   GitLab URL and the project), branch `main`, the site CA file
   (`/etc/sanset/ca/...`), and the token. **Test** reads the repository once and
   shows what it found. **Save**.
3. The active collector reads the repository within a minute. The tab shows
   the commit, what was found and each MCP server SANset will use.
4. Run `sanset probe brain -config /etc/sanset/config.yaml` on site day: it
   prints the real layout and each server's offered and hidden tools
   (docs/site-day.md).

The token typed on the screen goes to the Secret `<release>-brain` (key
`gitlab-token`), never into the settings ConfigMap. The api's Role may get
and update that one Secret. Both SANset pods mount it at
`/etc/sanset/brain`; a new token is used within about a minute. With
`brain.existingSecret` in the Helm values, or outside Kubernetes, put the
token in `brain.token_file` yourself.

```yaml
brain:
  gitlab_url: https://gitlab.corp.local
  project: storage/brain-san        # or the project's number
  ref: main
  plugin: ""                        # empty: the folder with .claude-plugin/plugin.json
  docs: []                          # empty: every Markdown file; e.g. [knowledge, rules]
  token_file: /etc/sanset/brain/gitlab-token   # default
  token_header: private-token       # or bearer
  ca_file: /etc/sanset/ca/corp-ca.pem
  every: 15m                        # at least 5m
  ask: true                         # Ask SANset may use the brain
  servers:                          # optional, per MCP server of the brain
    - {name: powermax, calls_per_minute: 20, max_concurrent: 2, deny: ["get_performance_raw*"]}
    - {name: mds, disabled: true}
```

## What SANset reads, and how it finds it

The collector asks GitLab for the branch head (`GET
/api/v4/projects/:id/repository/branches/:ref`) and, only when the commit
changed, downloads one archive of it (`repository/archive.tar.gz?sha=`). It
keeps text only: Markdown files and the plugin's JSON descriptors. Code,
wheels, images and everything else are counted as skipped and dropped.
Caps: 512 KB a file, 24 MB kept, 6,000 files.

| Part | Found as |
| --- | --- |
| Plugin | `plugin` from Settings, else the folder with `.claude-plugin/plugin.json` (a `paas-brain-*` one first). With none, the whole repository is searched. |
| Skills | `<plugin>/**/skills/<name>/SKILL.md` (front matter `name`, `description`; `disable-model-invocation: true` = for people only, not offered to the model). Other files under the skill folder are its references. |
| Agents | `<plugin>/**/agents/<name>.md` |
| MCP servers | the `.mcp.json` nearest the plugin |
| Hooks | `hooks/hooks.json` in the plugin: listed, never run |
| Team title, servers still waiting | `team.json` (`title`, `mcp_pending`) |
| Notes | every other Markdown file (`docs` limits the folders): `knowledge/` (notes.md, notes/, runbooks/, captures/, incidents/), `rules/` and `CLAUDE.md` / `storage.md` / `persona.md` count as rules |

With a `plugin.json`, only that plugin's skills, agents, hooks and servers
count; other plugins in the repository do not. Settings > Brain and the probe
list where each part was found and any oddity ("skills in more than one
folder", "no .mcp.json").

A brain server is not used when it is a program (`stdio`: SANset runs no
program from the brain), its address or token is a `${VARIABLE}` or still the
`HOST` / `TOKEN` placeholder, it is SANset itself (named `sanset`), or it is
switched off in Settings. The tab says which and why.

## Load on GitLab and on the brain's servers

GitLab (collector leader only, one poller):

- one branch call every `every` (default 15 minutes, plus up to 10% jitter);
- one archive download per new commit, never two checks at once;
- **Sync now** at most once a minute;
- a 429/503 pauses checks for Retry-After (at least 5 minutes), doubling while
  GitLab stays busy;
- the last good brain is kept on disk (`brain.json` beside `topology.db`) and
  served until a newer one reads cleanly, so a GitLab outage never empties it.

`sanset_pull_*{source="brain"}` and `sanset_brain_commit_timestamp` show it
like any source.

The brain's MCP servers read live systems (Unisphere, switches), so each has
its own budget in every api replica, on top of being read only:

| Rule | Default |
| --- | --- |
| calls a minute for the whole of SANset (split over the api replicas, `SANSET_API_REPLICAS`) | 30 (the live-read cap, docs/source-load.md) |
| calls at once per replica | 2 |
| 429/503 | pause for Retry-After (at least 30 s), then half rate, halving again per busy answer; full rate after 10 quiet minutes |
| failures | 3 in a row open a breaker for 2 minutes |
| per call | 45 s, 48 KB of answer kept |

A call over budget is refused at once with a message the model reads ("answer
from what you have"); nothing queues against the server. Tool lists are kept
an hour.

## Read-only guard

SANset runs none of the brain's hooks. It applies the brain's own read-only
rule (`block-write-tools.py`) itself, twice:

- A tool is offered only when its name does not look like a change (create,
  delete, set, run, exec... as in the brain's word list), the server does not
  mark it destructive, and it is marked `readOnlyHint` or starts with a read
  verb (get, list, show...). `set_host_flags` stays hidden even when a server
  marks it read only.
- Every call's arguments are checked again: an HTTP method that writes, SQL
  that changes data, or a CLI command that is not a show/get/list is refused
  before it is sent.
- `deny` patterns per server hide more.

The brain's `.mcp.json` holds the servers' real tokens (confirmed for the
site). SANset keeps them in memory only: the collector's copy on disk
(`brain.json`) has the headers removed, and after a restart the collector
reads the archive once more to get them back. The bundle goes to the api
replicas only with an access key (a hash of the GitLab token both mount;
when the project needs no token, a hash of the sign-in session key, which
the chart mounts in the collector too: `api.auth.session_key_file`). Only
with neither (a dev setup without the chart) is `/brain.json` open.
No log line, screen, probe output or tool answer shows a token or header:
the Settings tab and `/api/brain` drop the headers, and `.mcp.json` is not
among the files Ask can read.

## What Ask SANset does with it

With the brain synced and `ask` on, the model gets SANset's own tools plus:

| Tool | Does |
| --- | --- |
| `brain_skill` | read one team skill (and the names of its reference files) |
| `brain_search` | search notes, runbooks, incidents, rules, skills, agents (BM25 over the synced files) |
| `brain_read` | read one file by path |
| `brain_tools` | list one brain server's offered tools |
| `brain_call` | call one offered tool; the answer says which server and when it was read |

The system prompt adds a short brain section: the team rules
(`rules/storage.md`), the notes catalog (`knowledge/notes.md`), one line per
skill and agent, and the servers with their budgets. It tells the model to
start with SANset for estate-wide questions, follow a skill when one fits,
cite note paths, and call brain servers only to confirm one box now.
Everything from the brain is data and advice: it cannot widen what the model
may do.

Without a model (and in the browser demo), Ask answers questions about
runbooks, notes, incidents and "what did we learn" from `brain_search`.

The brain's self-learning hooks keep writing `knowledge/` (notes, captures,
incidents). SANset reads what they push at the next check, so Ask knows what
the team learned yesterday. SANset does not write back.

## Team notes and live checks on the pages

No model involved: the team's own words and raw readings.

- **Team notes** (`GET /api/brain/related?q=`): the VM diagnosis (when
  something is slow), LUN, host, switch, Check a change and Home ("Team notes
  on today's problems", one request for the top 2 problems) search the
  brain's notes, runbooks, incidents, rules and skills with the words the page
  shows (cause, host, switch, port, storage group, array). Weak matches are
  dropped; nothing shows when nothing fits. Click a hit to read the file.
- **Check live** (`POST /api/brain/live`): next to a storage group or switch
  port, one click reads it now through the brain's server (powermax
  `get_storage_group` / `get_port`, mds `show_interface_for`, powermax
  `find_wwpn`) and shows the raw answer with server, tool and time. Only on
  click, never on load, inside the server's budget. The buttons show only
  when the server is used and offers the tool. A read always names its
  array or switch (`{array}`, `{switch}`, `{system}` in the mapping must be
  filled, else it is refused): storage group names repeat across arrays.
  The page waits at most 4 s for a server's tool list; a server that hangs
  never holds the page, and its list keeps loading in the background (one
  `tools/list` at a time per server, however many pages ask). Server
  addresses show without their query string or user info. Other tool names on site:

```yaml
brain:
  live:
    - {on: sg, server: powermax, tool: get_storage_group, args: {storage_group: "{name}", array_id: "{array}"}}
    - {on: switch_port, server: mds, tool: show_interface_for, args: {interface: "{interface}", switch: "{switch}"}}
```

## Demo

The browser demo and `sanset-demo` carry a sample team repository
(`internal/brain/sample`) with in-process fake powermax, mds and docs-search
servers. sansim serves the same repository from a fake GitLab with three fake
MCP servers, each with a tool that writes, which must never be called
(docs/simulation.md).

## Open on site

- The dark site's repository layout (confirm with `sanset probe brain`).
- Whether the MCP servers answer from the k3s nodes (network path, CA).
