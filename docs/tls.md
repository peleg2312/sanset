# Source connections: TLS, errors and session handling

Every source client is `internal/httpx`. This page says what it does when a
connection goes wrong, and what each error line on the Sources screen means.

## Settings per source

| Key | Use |
|---|---|
| `ca_file` | CA bundle: PEM with any number of certificates (root and intermediates), or one DER `.cer` as Windows exports it. Any certificate in it is trusted as an anchor. The image has no system CAs. |
| `tls_server_name` | When `url` is an IP address and the certificate carries a host name. Go sends no SNI for an IP, and checks the IP against the certificate's IP SANs unless this is set. |
| `insecure_skip_verify` | Lab only. |
| `tls_legacy` | Old gear only: also allow TLS 1.0/1.1 and RSA-key-exchange / CBC cipher suites. Off by default. |

A rotated CA or password file restarts that source's job (config.FileStamp), so a
new CA is used without a restart. `sanset probe` builds the same transport as the
collector (its clock only wraps it), so `tls_server_name`, `tls_legacy` and the
per-source answer timeouts apply there too.

## What the error lines mean

The transport error is kept and a plain reason is added (httpx `ConnError`, kinds in docs/diagnostics.md):

| Error contains | Hint / cause | Retried? |
|---|---|---|
| `x509: certificate signed by unknown authority` | set `ca_file`, or the bundle lacks the intermediate, or the source's certificate changed | no |
| `x509: certificate is valid for …` / `doesn't contain any IP SANs` | set `tls_server_name` | no |
| `x509: certificate has expired` | renew on the source, or check the node clock | no |
| `protocol version not supported`, `handshake failure` | old gear: `tls_legacy: true` | yes (network) |
| `server gave HTTP response to HTTPS client` | use `http://` | yes |
| `HTTP 400: Client sent an HTTP request to an HTTPS server` | use `https://` | no (4xx) |
| `no such host` | DNS | yes |
| `connection refused` / `no route to host` / dial `i/o timeout` | port, routing, firewall | yes |
| `timeout awaiting response headers` | source too slow for the ask | yes, unless the source turns it off (NX-API) |
| `answer stalled after 2m0s without data` | the source stopped sending mid-answer (half-open connection, stuck server) | GET yes |
| `an HTML page … after a redirect to /…` | session/token not accepted and the source sent its login page, or `url` points at a portal | no |
| `an HTML page titled "502 Bad Gateway"` | a proxy or load balancer in front of the source | no |

An answer whose `Content-Encoding` says gzip but is empty (a 204) is read as
empty. `deflate` answers (zlib or raw) are read. An error answer whose encoding
is broken keeps its status: a 503 still slows the source and is retried.

## A refused password is not sent again (account lockout)

httpx pauses credentials that a credential check refused with 401
(`Options.AuthPaths`, `Options.AuthProbe`, internal/httpx/auth.go): those same
credentials are not sent again for `httpx.AuthPause` (30 min), and calls fail at
once with kind `auth_paused` ("SANset stopped signing in ..."). A changed password
(rotated Secret, read per call) is sent at once. Each pause counts in
`sanset_source_auth_paused_total{source,instance}` and logs one error.

Credential checks: the Aria token acquire and the PowerFlex 4.x and 3.x logins
(`AuthPaths`); Unisphere sends basic auth on every call, so a 401 there asks the
version call once (`AuthProbe`) to tell wrong credentials (pause) from one array
the account has no role on. Before this, a password expired in AD was sent on every
Unisphere call: about 35 calls a cycle per server, enough to lock an AD account with
a 5-attempt policy in the first minute (unisphere `TestRefusedPasswordNotResentEveryCall`:
at most 2 sends in 3 cycles). A 403 is not a credentials refusal (Unisphere answers 403
"User is not authorized for symmetrixId" for an array the account has no role on,
Dell KB 000051996). MDS NX-API (basic auth until it has a session cookie) and UCS
(aaaLogin errors come as XML in a 200) are not covered yet.

## Vendor behaviour (sources for the above)

- Go `crypto/tls` (Go 1.22 release notes, https://go.dev/doc/go1.22#crypto/tls): the
  client's default minimum is TLS 1.2, and cipher suites without ECDHE (RSA key
  exchange) are removed from the default list (GODEBUG `tlsrsakex`); setting
  `Config.CipherSuites` explicitly opts back in, which is what `tls_legacy` does.
  Go 1.23 also dropped 3DES from the defaults (`tls3des`).
- Go `net/http` Transport (https://pkg.go.dev/net/http#Transport): `ResponseHeaderTimeout`
  covers only the wait for headers; nothing bounds a body read except the request
  context, hence the body idle timer. A request is replayed on a dead keep-alive
  connection only when it is idempotent or carries `Idempotency-Key`; our POSTs
  (Aria token, stats query, PowerFlex login) are retried by httpx itself on a network error.
- Cisco NX-API (Nexus 3000/9000 NX-API REST guide, "Configuring NX-API Management",
  https://developer.cisco.com/docs/cisco-nexus-3000-and-9000-series-nx-api-rest-sdk-user-guide-and-api-reference/latest/configuring-nx-api-management):
  `nxapi ssl protocols` sets the TLS versions (the page names TLSv1.2 as default
  in its property table, and TLS1.1+1.2 in its text), and weak ciphers are off
  unless `nxapi ssl ciphers weak`. A switch set to TLSv1/TLSv1.1 only needs `tls_legacy`.
- Dell Connectrix MDS KB 000185920 and 000224554 (dell.com/support): MDS switches
  were found accepting TLS 1.0/1.1 by scanners: on site expect either mix.
- NetApp Harvest Prometheus exporter (https://netapp.github.io/harvest/prometheus-exporter,
  current docs): the exporter's own parameters are `port`, `port_range`,
  `local_http_addr`, `allow_addrs(_regex)` and others; `tls` / `auth_basic` exist only for
  the HTTP service discovery endpoint. The exporter serves plain HTTP, which is
  why exporters are set as `host:port` and scraped over `http://`.
- PowerFlex gateway REST (Dell "PowerFlex REST API Introduction", infohub): a
  token expires after 10 minutes of inactivity or 8 hours after login; the client
  logs in again once on a 401.
