# Why a source is not working

Every source cycle that fails, in whole or in part, is explained the same way in three places:

1. **The collector log**: the `cycle failed` (or `cycle partly failed`) line with the full error, its duration
   and deadline (sched failLog: once per changed error, again hourly).
2. **`sanset_source_last_error_timestamp{source,instance,kind,reason,detail,hint}`** = unix time of the failed
   cycle (collector/outcome.go), `kind` failed, partial or config; `reason` is `httpx.Why` (built on the fixed
   `httpx.Explain` kinds below) or the source's own words (`PullResult.Reason`, `Warn`); `hint` is
   `httpx.SourceHint` for the kind. A clean cycle removes it. **`sanset_pull_partial{source,instance}`** = 1 when the last
   cycle got only part of the data (some arrays, categories or objects came back).
3. **Settings > Sources, the Sources page and Home** read those series (`/api/sources` fields `State`, `Error`
   (plain sentence), `ErrorKind`, `ErrorDetail` (raw text), `Hint` (the source's own hint), `ErrorAt`).

4. **Circuit breaker**: after 3 failed cycles in a row a source's cycles are skipped for a cool-down (it doubles up to
   30 min). A skipped cycle records no pull metric, so `sanset_source_breaker_open_until_timestamp{source,instance}` (unix time the
   breaker lets calls out again, 0 while closed) says it; `/api/sources` has `CircuitOpen` / `CircuitUntil` and the page shows
   "paused by circuit breaker until HH:MM".
5. **A failed metrics write** (vmagent or VictoriaMetrics refuses the samples) makes the cycle half working:
   `sanset_pull_partial` 1, reason "metrics write failed: ...", a failure counted, last success not moved.
6. **VictoriaMetrics unreadable**: the collector keeps each source's last cycle in memory (`GET /status/sources`,
   `metrics.SourceNow`: httpx kind, reason, partial, circuit). `/api/sources` falls back to it (`Fallback` field) so
   the page still says why a source fails; no history or call counts then.

## States

| State | Status (filters) | When |
|---|---|---|
| working | healthy | last success within its interval |
| half working | late | the last cycle was partial: the source answers, part is missing. A partial cycle records its success too (`sanset_source_last_success_timestamp`), so its numbers do not read stale; Grafana alert `SansetSourcePartial` fires when it stays partial for 30 min |
| late | late | data lags 2 intervals |
| failing | failing | no success for 3 intervals, or never, with the reason |
| not polled yet | unknown | no pull recorded |
| paused | paused | `disabled: true` in the source settings; not polled, not counted as stale |

A failure older than the last success is over: the reason disappears on the first good cycle.

## Kinds

`httpx.Explain` (internal/httpx/explain.go) maps the error to a kind and a plain sentence that says what to check
(`ConnError` for connection and TLS errors, `StatusError` for HTTP answers); `httpx.SourceHint` adds the source
type's own hint where the vendor docs say more (internal/httpx/hints.go).

| Kind | From |
|---|---|
| dns | `*net.DNSError` |
| refused | `ECONNREFUSED` |
| unreachable | `EHOSTUNREACH`, `ENETUNREACH` |
| connect_timeout / header_timeout | dial timeout / `ResponseHeaderTimeout` |
| closed | `ECONNRESET`, `EOF`, `io.ErrUnexpectedEOF` |
| stalled | `httpx.ErrStalled` (the answer stopped half way) |
| deadline | `context.DeadlineExceeded` (the cycle's time ran out) |
| tls_unknown_ca / tls_hostname / tls_expired / tls_handshake | x509 and TLS alert errors |
| not_tls | "server gave HTTP response to HTTPS client" (https:// on a plain port) |
| https_port | HTTP 400 "Client sent an HTTP request to an HTTPS server" (http:// on a TLS port) |
| auth / auth_paused | HTTP 401 / sign-ins paused after a 401 so the account is not locked |
| forbidden / not_found | HTTP 403 / 404 |
| busy / sessions | HTTP 429, 503 / session or concurrent-request limit |
| server_error | other HTTP 5xx |
| html | a web page (login, portal, proxy error) where data was asked |
| decode | JSON/XML that does not decode |
| ca_file | `ca_file` missing, unreadable or empty |
| incomplete | `httpx.ErrIncomplete` (fewer objects than expected, no-gap rule 4) |

Proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`) are ignored for sources: the transport has `Proxy: nil`.

## Tests

`internal/httpx/faulttest` starts one local server per failure (the DNS case uses a fake dialer, the closed
port is 127.0.0.1:20201). `TestEverySourceExplainsEveryFailure` (collector) runs every source's full cycle against
every case and checks the kind.

## Vendor behaviour

- Go: certificate errors come wrapped in `*tls.CertificateVerificationError` (Go 1.20+), so `errors.As` finds
  `x509.UnknownAuthorityError`, `x509.HostnameError` and `x509.CertificateInvalidError`
  (https://pkg.go.dev/crypto/x509, https://pkg.go.dev/crypto/tls, Go 1.26). `net/http` reports a plain HTTP answer
  on an https URL as "server gave HTTP response to HTTPS client"; a Go or nginx TLS port answers a plain request
  with 400 "Client sent an HTTP request to an HTTPS server". `Transport.Proxy` nil means no proxy at all
  (https://pkg.go.dev/net/http#Transport).
- Cisco MDS NX-API: the API is `https://switch:<port>/ins`; the port is whatever `nxapi https port` sets
  (Cisco's example 8443; `show nxapi` prints it). With `feature nxapi` on but the sandbox off, some releases answer
  404 on the web root; Dell KB 000190899 fixes it with `no feature nxapi`, `feature nxapi`, `nxapi sandbox`
  (https://developer.cisco.com/docs/mds-9000-nx-api-reference/getting-started-with-cisco-mds-9000-series-nx-api,
  https://www.dell.com/support/kbdoc/000190899).
- Unisphere for PowerMax: REST paths carry the API version (`/univmax/restapi/<ver>/...`); clients that pick the
  version from an exact Unisphere version match call a version the server no longer serves (OpenStack cinder bug
  2051828: 10.0-only check sent 92-version calls to Unisphere 10.1). A 404 on a versioned path is therefore first a
  version question (https://bugs.launchpad.net/cinder/+bug/2051828).
