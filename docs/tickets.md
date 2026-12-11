# Ticket hand-off ("Copy as ticket")

Incidents, setup checks, a VM's slow verdict and investigations can be handed to the site's ticket system as a
ticket: a title and a plain-text body to paste, or the same facts as JSON. SANset never calls a ticket system;
the page copies to the clipboard or downloads a `.txt` or `.json` file.

## Where

| Page | Button | Ticket |
|---|---|---|
| Incident (`/incidents/<id>`) | Copy as ticket, next to Investigate | the incident: title, signals, element and members' objects, blast radius, since its start |
| Setup checks (`/checks?open=<id>`) | Copy as ticket over the open findings; Ticket on each finding | the check with its open findings (first 20), or one finding |
| VM page | Copy as ticket, in the header | the slow verdict: cause, the hops at fault, the VM's latency now and normal, what to check next |
| Investigation (`/investigations/<id>`) | Copy as ticket, when done | leading cause, objects, supported and ruled-out hypotheses, evidence lines, next steps |

API: `GET /api/ticket?kind=incident|check|vm|investigation&id=...` (check: `&object=<finding object>` for one
finding; VM: `id=<vcenter>/<vm>`), JSON, or `&format=text` for the title and body. MCP: `make_ticket` (same
arguments; creates nothing). Every name is full: a VM or host with its vCenter, a storage group or director with its
array, a port with its switch, since names repeat.

## Template

Settings > Tickets, or config (`api.ticket`, docs/config.md):

```yaml
api:
  ticket:
    title: "[SANset] {severity}: {title}"
    template: |
      {summary}

      Where:
      {where}
      ...
    base_url: https://sanset.example.local   # empty: the address the browser used
```

Placeholders (an unknown `{name}` stays as written):

| Name | Value |
|---|---|
| `{title}` | what it is about, SANset's words |
| `{kind}`, `{id}` | incident, check, vm or investigation; its id (`INC-...`, `check_id` or `check_id\|object`, `vc/vm`, investigation id) |
| `{severity}` | Critical, Warning or Info |
| `{state}` | open, closed, fixed, cause, clean, nodata, done, failed |
| `{summary}` | one paragraph: what happened |
| `{where}` | the objects, one `- ` line each ("Storage group SG_ORA on array 000197900412") |
| `{since}` | start time (site time zone), "not known" for a VM verdict |
| `{evidence}` | the numbers, one `- ` line each |
| `{next}` | suggested next steps, one `- ` line each |
| `{links}` | links back to SANset, one `- Label: URL` line each; `{link}` the first one alone |
| `{assignee}` | who it is assigned to on SANset (triage: the finding's, or the incident's leading root cause's), else "nobody yet" |
| `{created}` | when the ticket was made |

A template saved the same as SANset's own is stored empty, so a later release's wording applies.

## JSON (schema `sanset.ticket/v1`)

Stable: fields are only added within v1; a rename or removal makes v2.

```json
{
  "Schema": "sanset.ticket/v1",
  "Kind": "incident", "ID": "INC-20261211-0647-977a",
  "Title": "[SANset] Warning: ...", "Body": "...",
  "Subject": "...", "Severity": "crit|warn|info", "State": "open",
  "Summary": "...", "Since": "2026-12-11T06:47:00Z",
  "Where": [{"Kind": "sg", "Name": "000197900412/SG_ORA", "Text": "Storage group SG_ORA on array 000197900412", "Link": "https://.../luns?group=..."}],
  "Evidence": ["..."], "Next": ["..."],
  "Links": [{"Label": "Incident", "URL": "https://.../incidents/INC-..."}],
  "Assignee": "storage-team", "Created": "2026-12-11T09:12:00Z"
}
```

`Since` and `Assignee` are left out when not known; lists are never null.

## Assumptions

- The ticket system takes pasted text or an uploaded file; nothing integrates with it.
- `base_url`: the address people use for SANset. Empty uses the address of the request (behind a proxy,
  `X-Forwarded-Proto: https` gives https links); set it when that address is not the one others can open.
