# Team views

A team view is a list page with its filters, sort and columns, saved under a
name for the whole team. "Slow VMs, slowest first" opens `/vms?slow=1&sort=-lat`
for everyone, the same way.

## Use it

Every list page has **Team views** in its filter bar (the shared filter bar,
and the Hosts and VMs and LUNs lists):

- The button shows how many views this page has. Open it to see them, newest
  name first, with who saved each.
- Type a name and press **Save view**: the page path and its URL query (filters,
  sort, columns, tabs) are saved. Paging (`offset`, `page`) is left out, so a
  view opens on its first page.
- Saving again with the same name on the same page replaces your own view.
- **×** deletes a view for everyone. Only the person who saved it, or an admin
  (`api.auth.admin_group`), can delete it.

The personal **My lists** on Home (pinned Ask tables, in this browser only, 12 at
most) stay as they are.

## API

| Call | What |
| --- | --- |
| `GET /api/views` | Every view: `Views` (each with `Open`, the link, and `CanDelete` for you), `Total`, `Max`, `Where`. `?path=/vms` keeps one page. |
| `POST /api/views` | `{"Name": "...", "Path": "/vms", "Query": "slow=1&sort=-lat"}`. Any signed-in user. |
| `DELETE /api/views/{id}` | The owner or an admin; others get 403. |

Checks on save: a name of 1 to 80 characters, a path that is a SANset page
(`/word/...`, no `//`, no scheme, no `..`), a query of at most 2,000
characters that parses.

## Where they are kept

Like saved change plans: one small JSON document shared by every api replica.

- Kubernetes: ConfigMap `<release>-views`, key `views.json`. The chart creates
  it once and keeps it across upgrades (`helm.sh/resource-policy: keep`); the
  api's Role may get and update it.
- One node or dev: `views.json` next to the Settings overlay file.
- Browser demo: in the tab's memory, with three sample views.

At most 500 views; past that the oldest go. Without a Settings store the
button does not show and `GET /api/views` says `Off`.

## Assumptions

- Views are shared by everyone who can sign in; there are no private or
  per-group views. Personal ones are the browser's My lists.
- A view keeps the URL as it is. When a page renames a URL key later, an old
  view opens with that filter ignored (pages read unknown keys as empty).
