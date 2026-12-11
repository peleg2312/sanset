# API reference

Everything the UI shows comes from SANset's HTTP API under `/api/`. The API
is read-only toward every source; the few writes change SANset's own state
(settings, saved plans, team views, notes).

- **In the UI:** System > **API reference** (`/api-docs`): every route with its
  parameters and answer fields, with a search box. No external libraries.
- **As a file:** `GET /api/openapi.json`, OpenAPI 3.1. Load it into any
  OpenAPI tool you have inside the site.

## How the reference is built

The document is generated, not written by hand:

1. **Routes** come from the router: every pattern registered with
   `mux.HandleFunc` that is live on this server (sign-in routes show only when
   sign-in is on).
2. **Descriptions** come from `internal/api/routes_doc.go`: one line per route
   with a summary, the query parameters it reads, and the Go types of the body
   and answer where they are named. A new route adds one line there;
   `TestEveryRouteDocumented` fails without it (and for a line whose route is
   gone).
3. **Answer shapes** come from the Go type (reflection: JSON names, `omitempty`,
   embedded structs, named structs as shared schemas). Where the handler
   answers a map or an anonymous struct, the shape and a short example were
   captured from a small demo estate into `internal/api/apidoc_shapes.json`.
   Refresh it after adding such routes:

   ```
   APIDOC_UPDATE=1 go test ./internal/api/ -run TestAPIDocShapes
   ```

Path parameters are the `{name}` parts of the route; `{name...}` takes the
rest of the path, slashes included. Errors are `{"Error": "..."}` with a 4xx
or 5xx status.

## Signing in

Every `/api/` call needs a session, except `/api/login`, `/api/logout` and
`/api/me`. `/healthz`, `/readyz` and `/metrics` are open.

**Session cookie (scripts, the UI).** Sign in with your AD user name and
password; SANset sets the `sanset_session` cookie (HttpOnly, lasts
`api.auth.session_ttl`, default 12 h):

```sh
curl -c cookies.txt -H 'Content-Type: application/json' \
  -d '{"Username":"jdoe","Password":"..."}' https://sanset.corp.local/api/login
curl -b cookies.txt 'https://sanset.corp.local/api/vms?slow=1&sort=-lat&limit=50'
```

Writes (POST, PUT, DELETE) must send JSON (`Content-Type: application/json`);
forms are refused, and so is any request a browser marks as coming from
another site. Use a service account for scheduled scripts and keep its
password in your secret store, not in the script.

**MCP token (AI clients).** `/mcp` takes `Authorization: Bearer <token>` from
`api.mcp.tokens_file` (docs/ai.md). It serves the read-only MCP tools, not the
`/api/` routes: a token does not open `/api/`.

## Examples

Slow VMs, slowest first, as JSON rows:

```sh
curl -b cookies.txt 'https://sanset.corp.local/api/vms?slow=1&sort=-lat&limit=100' | jq '.Rows[] | {VC, Name}'
```

Can I remove this LUN:

```sh
curl -b cookies.txt https://sanset.corp.local/api/luns/naa.60000970000120000153533030303141
```

Every page of a list (lists are paged with `limit` and `offset`, and say `Total`):

```sh
for off in $(seq 0 500 5000); do
  curl -s -b cookies.txt "https://sanset.corp.local/api/luns?kind=unused&limit=500&offset=$off" | jq -c '.Rows[]'
done
```

The estate as CSV for a spreadsheet: `GET /api/export/estate/vms.csv`, or the
whole workbook: `GET /api/export/estate.xlsx`.

### Grafana

- **Time series** (latency, IOPS, port load): use the Prometheus data source on
  the vmauth endpoint (docs/grafana.md), not this API. That is what Grafana is
  for and it has no session to expire.
- **Tables from the API** (slow VMs, reclaim candidates, check findings): with a
  JSON data source plugin your Grafana already has (for example Infinity), point
  a query at an `/api/...` URL and send the session cookie of a service
  account as a `Cookie: sanset_session=...` header. The cookie ends after
  `api.auth.session_ttl`; a small scheduled script that signs in again and
  updates the data source keeps it working. SANset does not install plugins.
- A saved team view (docs/views.md) and an API query use the same keys: the
  page `/vms?slow=1&sort=-lat` reads `GET /api/vms?slow=1&sort=-lat`.

## Assumptions

- No API keys for `/api/`: sign-in stays AD only (docs/signin.md). Scripts
  sign in like people do.
- Shapes captured from the demo show the fields the demo fills; a field that is
  always empty there may be missing from such a shape. Routes with a Go type
  are complete.
