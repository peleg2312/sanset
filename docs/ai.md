# AI: SANset in the brain, Ask SANset, insights

SANset already holds the joined-up picture no single-box tool has: every VM's
path from ESXi to the array device, latency history for every hop, 40 diagnosis
causes, capacity trends. This page covers the three ways that picture reaches
AI on the dark site. All three are read-only: no tool can change anything, on
SANset or on any source.

| Piece | Where | Needs a model? |
| --- | --- | --- |
| MCP server `/mcp` | `sanset api`, for the storage team's Claude Code brain | The brain's own |
| Ask SANset page, Explain button | SANset UI | The site's model gateway (optional) |
| Insights: off normal now, filling up | Home page, `/api/insights`, Grafana series | No |

## 1. SANset as an MCP server (for the brain)

`sanset api` serves the Model Context Protocol at `/mcp` (Streamable HTTP,
plain JSON answers, protocol 2025-03-26 to 2025-11-25). It is off until
`api.mcp.tokens_file` is set.

```yaml
api:
  mcp:
    tokens_file: /etc/sanset/secrets/mcp-tokens   # key mcp-tokens in the credentials Secret
```

The file holds one client per line, `<name> <token>`; the name shows in the
audit log. Make a token per client (`openssl rand -hex 32`); the file is read
again every 30 seconds, so adding or revoking a client needs no restart.

Tools (`internal/api/tools.go`), all `readOnlyHint: true`:

| Tool | Answers |
| --- | --- |
| `search` | find a VM, host, datastore, LUN (NAA/WWN), PVC by name prefix |
| `estate_summary` | counts and snapshot age |
| `slow_now` | slowest VMs now, causes, slow storage groups |
| `insights` | groups and volumes far off their 4-week normal; pools full soon |
| `vm` | one VM's full SAN path and disks |
| `diagnose_vm` | why one VM is slow: verdict, cause code, every hop |
| `vm_latency` | one VM's latency and IOPS over 1 h to 30 d, summarised |
| `list_vms` | paged, filtered, sorted by latency or IOPS |
| `host` | one ESXi host: HBAs, login state, LUNs, VMs |
| `lun` | one LUN by NAA: users, and the "can I remove it" check |
| `list_luns` | paged LUN list by kind, array, slow groups |
| `impact` | what breaks if a switch, port, fabric, FI or host goes down |
| `fabric_health` | both fabrics: ports with errors, slow drain, logged-out HBAs |
| `capacity` | every pool with growth and days until full |
| `capacity_by_owner` | allocated capacity per owner or per storage group |
| `reclaim` | orphan LUNs, stale RDMs, unused OpenShift volumes |
| `openshift_volumes` | PVs and the array behind each claim |
| `sources` | each source's version, last success and lag |

Every tool is a GET on SANset's own API run in-process, so answers come from
the topology snapshot and the caches the UI uses: an AI client adds no call to
any array, switch or vCenter. Answers are capped at 48 KB (lists say how to
page), each client may run 4 calls at once, and every call is logged with
client, tool, arguments, time and size (`sanset_ai_tool_calls_total` counts
them).

### Add it to the san team's brain

In the team repository's `mcp.json` (the plugin carries it to every member):

```json
"sanset": {
  "type": "http",
  "url": "https://sanset.corp.local/mcp",
  "headers": {"Authorization": "Bearer <token for brain-san>"}
}
```

or for one person: `claude mcp add --transport http sanset https://sanset.corp.local/mcp --header "Authorization: Bearer <token>"`.

`deploy/brain/sanset/SKILL.md` is a skill for the team plugin: it tells the
brain to start with SANset for VM, LUN and "what breaks" questions and only
then drill into one box with powermax-mcp, powerflex-mcp, mds-mcp or ucsc-mcp.
Copy it to the team's `skills/sanset-triage/`.

## 2. Ask SANset and Explain (in the UI)

**Ask SANset** (left menu) takes questions in plain words. With a model set
up, the model answers using the same tools as the MCP server, only for the
signed-in user's question, at most 10 tool rounds, and shows which tools it
looked at. **Explain** on a slow VM's "Why is it slow" panel turns the
diagnosis into two or three sentences for a ticket.

```yaml
api:
  ai:
    base_url: https://ai-gateway.corp.local   # the brain's ANTHROPIC_BASE_URL
    key_file: /etc/sanset/secrets/ai-key       # its own key, not a person's
    key_header: x-api-key                      # or bearer, as the gateway wants
    model: claude-opus-5-5                     # the name the gateway knows
    ca_file: /etc/sanset/ca/corp-ca.pem
```

The gateway must speak the Anthropic Messages API (`POST /v1/messages`), the
same thing Claude Code uses through it. The API pods need network access to it
and nothing else new.

Without `base_url` (and in the browser demo) nothing breaks: Ask answers the
common questions itself (why is this VM slow, what is slow now, what breaks if
I reboot X, which pools fill up, what can I reclaim) by picking the tool from
the question's words, and the Explain button is not shown, because the verdict
already is SANset's plain wording. If the model fails or times out, the answer
falls back to the same basic answer and says why.

Guardrails: the model gets only read-only tools; tool output is marked as data
in the system prompt (VM names and notes cannot steer it); answers must cite
tool results; at most 4 questions run at once; nothing is stored except the
log line per tool call.

## 3. Insights: off normal and filling up

`/api/insights` and the Home page's **Off normal now** panel list storage
groups, PowerFlex volumes and NetApp volumes whose write latency over the last
15 minutes is at least 2x their normal and over 5 ms (the same rule as a slow
VM). "Normal" is the 4-week median, the baseline the VM diagnosis uses.

The collector computes, every 6 hours, each object's normal and writes it as
`sanset_baseline_write_latency_ms{kind="sg|pflex|ontap",system,id}`, and every
15 minutes each pool's runway from the Capacity page's trend line:

- `sanset_capacity_days_left{platform,array,pool}`
- `sanset_capacity_growth_bytes_per_day{...}`
- `sanset_capacity_used_ratio{...}`

All are re-emitted every 5 minutes, so Grafana alerts never see a gap. Example
Grafana alert rules:

```promql
# a storage group 3x its normal (and over 5 ms) for 15 minutes
(
  max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))
  / on (array, id)
  max by (array, id) (label_replace(sanset_baseline_write_latency_ms{kind="sg"}, "array", "$1", "system", "(.*)"))
) > 3
and on (array, id) max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m])) > 5
# a pool full within 60 days
sanset_capacity_days_left < 60
```

Until the collector's first baseline run, `/api/insights` computes the medians
itself (slower, cached one minute); the answer's `BaselineFrom` says which.
