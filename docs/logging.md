# Logs

`kubectl logs` of a pod (or `journalctl -u sanset-upgrade-agent`) is meant to be enough to say why a source is
not working. One line per event, JSON by default (`log/slog`).

| Setting | Values | Default |
|---|---|---|
| env `SANSET_LOG_FORMAT` (Helm `global.logFormat`) | `json`, `text` | `json` |
| env `SANSET_LOG_LEVEL` (Helm `global.logLevel`) | `debug`, `info`, `warn`, `error` | `info` |

`debug` adds one `cycle ok` line (job, duration) per source per cycle.

## What the logger does for you (internal/logx)

- **Secrets never reach a line.** Every string and error attribute and every message is scrubbed: `user:pass@` in
  URLs, `Authorization`/`Cookie`/`Set-Cookie` headers, `Bearer ...`, `password=`/`token=`/`secret=`/`api_key=`
  pairs (query strings included), JSON `"password":"..."` fields, PEM private keys. Attributes named
  `*password`, `*secret`, `*token`, `*authorization`, `*cookie`, `*api_key` are replaced whole. This is a net under
  the code (HTTP client errors carry the whole URL); call sites still should not log secrets.
  Test: `internal/logx` `TestLoggerNeverWritesSecret`.
- **Repeats are summarised.** The first 3 identical lines (same level, message and text attributes) per minute are
  written; the rest are counted, and the first line of the next minute carries `repeated_since_last=N`. A source
  that is down all night writes a few lines an hour per distinct failure, not one per call. Debug is never limited.
- **A panic does not end the process.** A source cycle that panics is logged (`cycle panicked`, with `stack`)
  and counted as a failed cycle (the circuit breaker sees it); an API handler that panics gets a 500 and an
  `api: handler panicked` line with its stack; background goroutines log `background task panicked`.
- **Every API 5xx has a line**: `api: answered with a server error` with `route` (the mux pattern, not a VM
  name), `status`, `duration` and the start of the answer the UI was given. `/healthz` and `/readyz` are left
  out (they answer 503 on purpose while warming).

## Reading a source failure

Collector lines per cycle carry `job` (source name), `duration`, `deadline`, `err`:

| Line | Meaning |
|---|---|
| `cycle failed` ... `failures_in_a_row` | the whole cycle got nothing: connection, TLS, auth, 5xx |
| `cycle partly failed` | the source answered; some arrays/categories/objects did not |
| `circuit opened` ... `retry_at` | 3 failed cycles in a row: the source is skipped until `retry_at` |
| `circuit open, skipping cycle` | still in the cool-down |
| `cycle recovered` ... `after_failed_cycles` | first good cycle after failures |
| `cycle panicked` | a bug on a shape of answer we did not expect: send the `stack` |
| `source data problem` | the answer was readable but wrong (kind and detail say what) |

## Vendor behaviour relied on

- Go `log/slog` (go.dev/pkg/log/slog, Go 1.21+): `HandlerOptions.ReplaceAttr` is applied to every attribute
  including those inside groups and `With` attributes; `slog.SetDefault` also routes the standard `log` package
  (including `net/http`'s own panic and TLS handshake messages) through the handler.
- Go `net/http` (pkg.go.dev/net/http, Go 1.23): `Request.Pattern` is set by `ServeMux` on the request it hands to
  the matched handler; `net/http` recovers a handler panic and only prints it, which is why the API recovers itself.
- Go `net/url`: `*url.Error` messages quote the request URL with the password blanked but the query kept; this
  is why `token=` in a query string is scrubbed too.
