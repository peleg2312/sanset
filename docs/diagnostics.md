# Why a source is not working

Every source cycle that fails, in whole or in part, is explained the same way in three places:

1. **The collector log**: one `cycle failed` (or `cycle partly failed`) line with `job`, `source`, `instance`,
   `problem` (the class below), `what`, `host`, `status` (HTTP code, when the source answered) and `hint`.
   The full error stays in `err`. An HTML answer is logged as its page title, not as markup.
2. **`sanset_source_problem{source,instance,class,host,partial}`** = unix time of the failed cycle. One series per
   source; a new class replaces the old one; a fully good cycle removes it. `partial="1"`: some arrays,
   categories or objects came back (half working).
3. **Settings > Sources, the Sources page and Home** read that series (`/api/sources` fields `State`, `Problem`,
   `Reason`, `Hint`, `ProblemAt`, `LastAnswer`).

## States

| State | Status (filters) | When |
|---|---|---|
| working | healthy | last cycle good |
| half working | late | the newest problem is partial and less than 3 intervals old: the source answers, part is missing. Its numbers are aged from that answer (`LastAnswer`), so they do not read stale |
| late | late | data lags 2 intervals, or the last cycle failed while the last success is under 3 intervals old |
| failing | failing | no success for 3 intervals, or never, with the reason |
| not polled yet | unknown | no pull recorded |
| paused | paused | `disabled: true` in the source settings; not polled, not counted as stale |

A problem older than the last success is over: the reason disappears on the first good cycle.

## Classes

`httpx.Diagnose` (internal/httpx/diagnose.go) maps the error to a class; `httpx.SourceHint` gives the hint,
per source type where the vendor docs say more (internal/httpx/hints.go).

| Class | From | Hint (short) |
|---|---|---|
| dns | `*net.DNSError` | the url's host name, the nodes' DNS |
| refused | `ECONNREFUSED` | the port (Unisphere 8443, NX-API as `show nxapi` says, OpenShift 6443) |
| unreachable | `EHOSTUNREACH`, `ENETUNREACH` | firewall / routing |
| reset | `ECONNRESET`, `io.ErrUnexpectedEOF`, `EOF` | a firewall or load balancer cutting connections |
| timeout | `net.Error.Timeout()`, `context.DeadlineExceeded`, header timeout | slow source or a silent firewall drop |
| stalled | `httpx.ErrStalled` | the answer stopped half way |
| tls_unknown_ca | `x509.UnknownAuthorityError` | set `ca_file` |
| tls_hostname | `x509.HostnameError` | the certificate's name in the url, or `tls_server_name` |
| tls_expired | `x509.CertificateInvalidError{Reason: Expired}` | renew it; check clocks |
| tls | `tls.AlertError`, other handshake errors | TLS 1.2+, client certificate |
| plain_http | `tls.RecordHeaderError` / "server gave HTTP response to HTTPS client" | https:// on a plain HTTP port |
| http_to_https | HTTP 400 "Client sent an HTTP request to an HTTPS server" | http:// on a TLS port |
| auth | HTTP 401 | user, password Secret |
| forbidden | HTTP 403 | the role the source needs |
| locked | 401/403 whose body says locked or disabled | unlock the account, fix the password first |
| not_found | HTTP 404 | API version (Unisphere 10.1+), NX-API off, a path in the url |
| rate_limited | HTTP 429 | SANset already slows down |
| unavailable | HTTP 503 | maintenance / starting |
| server_error | HTTP 5xx | the source's logs |
| html_answer | a 2xx web page (`text/html` and markup) where data was asked | the url is a portal or SSO page |
| bad_answer | JSON/XML that does not decode | another API version |
| incomplete | `httpx.ErrIncomplete` (fewer objects than expected, no-gap rule 4) | asked again next cycle |

Proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`) are ignored for sources: the transport has `Proxy: nil`.

## Tests

`internal/httpx/faulttest` starts one local server per failure (the DNS case uses a fake dialer, the closed
port is 127.0.0.1:20201). `TestDiagnoseEveryFailureClass` (httpx) and `TestEverySourceExplainsEveryFailure`
(collector) run the shared client and every source's full cycle against every case and check the class and host.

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
