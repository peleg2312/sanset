# Connections and sign-in: Unisphere (PowerMax) and PowerFlex gateways

What the vendors' own clients do, what SANset does, and what each failure looks like
in the log, in Settings > Sources and in `sanset probe`. Code: `internal/httpx`
(client.go, explain.go, auth.go, tlsconf.go), `internal/sources/unisphere/unisphere.go`,
`internal/sources/powerflex/client.go`, `internal/api/sourcewhy.go`, `internal/collector/why.go`.

## Sources read

- `github.com/dell/gopowermax/v2@v2.15.0`: `api/api.go` (client, transport, `ParseJSONError`),
  `authenticate.go` (Basic on every request, version call), `types/v100/types.go` (`Error`).
- `github.com/dell/goscaleio@v1.25.0`: `api.go` (`basicAuthenticate`, `getJSONWithRetryFunc`,
  `getStringWithRetry`), `types/v1/types.go` (`Error`).
- PyU4V 10.5.0.1 (PyPI sdist): `PyU4V/rest_requests.py`, `PyU4V/common.py` (`check_status_code_success`).
- PyPowerFlex 2.0.1 (wheel): `PyPowerFlex/base_client.py` (`_login`, `_appliance_login`, logout, version).

## Unisphere for PowerMax

| Item | Vendor source says | SANset |
|---|---|---|
| Auth | HTTP Basic on every request (gopowermax `authenticate.go`, PyU4V `session.auth = HTTPBasicAuth`). PyU4V 10.5 also takes a bearer token (`token=`, API key) instead. No session/login call. | Basic on every request; password read per request (rotated Secret used at once). |
| Version | `GET /univmax/restapi/version` with Basic (gopowermax: the first call of `Authenticate`). | Same call; also the credential check after a 401 (`AuthProbe`). |
| Error body | `{"message": "...", "httpStatusCode": N, "errorCode": N}` (gopowermax `types.Error`); a non-JSON body gives `http.StatusText`. | The `message` is shown after the plain reason ("; source said: ..."). |
| 401 | PyU4V raises `UnauthorizedRequestException`; neither client retries a 401 on its own. | Never retried. A 401 on the version call pauses these credentials for 30 min (`httpx.AuthPause`). A 401 elsewhere is checked once against the version call: refused there too means wrong password (paused); answered means only that object/array is refused (no role on it), nothing paused. |
| Timeouts | PyU4V default 120 s per request, no retry; `requests.Timeout` logged as "Check Unisphere connection". gopowermax: one `http.Client.Timeout`. | Connect 10 s, TLS handshake 10 s, headers 30 s, optional body idle timeout, and the cycle deadline; each named apart (below). |
| TLS | gopowermax: system pool + `CertFile` appended as **PEM only**; PyU4V: `verify` = bool or CA bundle path. | `ca_file` PEM bundle **or DER** (Windows `.cer` exports); `tls_server_name` for an IP URL. |
| Busy | No 429/503 handling in either client. Unisphere 10.x answers 429 with `retry_after_ms` in the body (seen in the field, already handled). | 429/503 slow the whole source; Retry-After or `retry_after_ms` honoured (cap 60 s). |

Not found in the vendor code: the Unisphere account-lockout policy (count, window) and the
exact body for "max concurrent requests per user". SANset recognises a session/concurrency
refusal by its words ("session"/"concurrent"/"too many" with "limit"/"max"/"exceed") under any status.

## PowerFlex gateway

| Item | Vendor source says | SANset |
|---|---|---|
| 3.x login | `GET /api/login` with Basic user:password; the body is the token as a JSON string (goscaleio `extractString` trims quotes). Later calls: Basic user:token. Logout `GET /api/logout`. | Same. |
| 4.x login | PyPowerFlex: `POST /rest/auth/login` `{"username","password"}` → `access_token`, `refresh_token`; logout `POST /rest/auth/logout {"refresh_token"}` (204). PyPowerFlex still calls `/api/login` + `/api/version` first on 4.x. goscaleio (CSI) uses `/api/login` on every version, or an OIDC token exchange. | 4.x login first, 3.x on 400/401/403/404/405 or an HTML page. Refresh token not used: a new login after a 401/403 (one per expiry). |
| Expiry | goscaleio: on 401 re-`Authenticate` once and retry the call once. | Same, also on 403 and on an HTML sign-in page (4.x ingress). |
| Error body | goscaleio `types.Error`: `message`, `httpStatusCode`, `errorCode`, `details[]`. | `message` shown after the plain reason. |
| Wrong password | goscaleio returns "Error Authenticating" on every call (each call logs in again). | Login paths are credential checks: a 401 there pauses those credentials for 30 min. Before, each statistics batch logged in again: 2 failed sign-ins per batch (4.x + 3.x). |

## Every failure, in plain words

`httpx.Explain(err)` gives a fixed kind and one sentence (`httpx.Why(err)` adds the cases that lost their type; the collector exports it as `sanset_source_last_error_timestamp{reason}`) and
one sentence; the error text itself carries it, so the log, `sanset probe` and Settings > Sources say it.

| Kind | When | Sentence (start) |
|---|---|---|
| `tls_unknown_ca` | x509 unknown authority (the image has no system CAs) | certificate is not signed by a CA SANset trusts: set ca_file (PEM or DER), with the issuer |
| `tls_hostname` | IP/name not in the SANs, or CN only | certificate is for another name: names asked and on the certificate; use that name or tls_server_name |
| `tls_expired` | NotAfter passed / clock | certificate has expired or is not valid yet |
| `tls_handshake` | no common version or cipher | needs TLS 1.2+; RSA key-exchange suites are offered (Go 1.22+ dropped them by default, old gateways need them) |
| `not_tls` | https:// to an http port | the port answers plain HTTP |
| `dns`, `refused`, `unreachable`, `connect_timeout` | before a connection | as named |
| `header_timeout` | sent, no headers in 30 s | did not start to answer in time, with seconds waited |
| `deadline` | the cycle deadline | ran out of time, and the phase: not connected / request sent / answer still downloading |
| `closed` | EOF, reset | closed the connection without an answer (session or connection limit, restart, load balancer) |
| `auth`, `auth_paused` | 401 | user name or password refused / sign-ins paused until HH:MM |
| `forbidden` | 403 | no permission: give it the monitor role |
| `sessions` | session/concurrency limit words | another tool may use the same account |
| `busy`, `server_error`, `html`, `not_found` | 429/503, 5xx, web page, 404 | as named |
| `ca_file` | ca_file unreadable, a key, a CSR | which, and that PEM or DER is wanted |

TLS, DNS and not-TLS errors are not retried (the same answer again only adds calls).
No proxy is ever used (dark site: environment proxies are ignored on purpose).
