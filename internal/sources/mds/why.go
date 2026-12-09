package mds

import (
	"fmt"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Why says in one short line why a call to a switch failed, and what to
// check, for the Sources page, the probe and the collector log. A raw Go
// error ("Post https://...: dial tcp ...: connect: connection refused")
// does not tell an operator that NX-API is off.
//
// Vendor facts used:
//   - NX-API answers on the ports set with "nxapi http port" / "nxapi https
//     port" (show nxapi); with "feature nxapi" off nothing listens there.
//     https://developer.cisco.com/docs/mds-9000-nx-api-reference/getting-started-with-cisco-mds-9000-series-nx-api
//   - An MDS with NX-API half enabled answers HTTP 404 on its web server
//     (Dell KB 000190899: "no feature nxapi; feature nxapi; nxapi sandbox").
//     https://www.dell.com/support/kbdoc/en-my/000190899/
//   - Command errors come back per output with code 400 and a clierror such
//     as "% Permission denied" (role) or "% Invalid command" (release);
//     501 "Structured output unsupported" (no JSON on this release).
//     Seen on site and in docs/mds.md.
func Why(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	var se *httpx.StatusError
	switch {
	case errors.As(err, &se):
		switch c := se.Code; {
		case c == http.StatusUnauthorized:
			return "login refused (HTTP 401): wrong user or password, account locked, or the switch cannot reach its AAA (TACACS/RADIUS/LDAP) server"
		case c == http.StatusForbidden:
			return "access denied (HTTP 403): the account's role may not use NX-API (use network-operator)"
		case c == http.StatusNotFound:
			return "no NX-API at this URL (HTTP 404): check the port (show nxapi) and that feature nxapi is on (no feature nxapi; feature nxapi)"
		case c == http.StatusTooManyRequests || c == http.StatusServiceUnavailable:
			return "switch busy (HTTP " + strconv.Itoa(c) + "): NX-API sessions full or CPU busy; SANset slows down"
		case c >= 500:
			return "NX-API error (HTTP " + strconv.Itoa(c) + "): " + clip(se.Body, 80)
		}
	case errors.Is(err, context.DeadlineExceeded) && !strings.Contains(low, "awaiting response headers"):
		return "cycle deadline reached before the switch answered everything (slow switch: see mds.answer_timeout)"
	case strings.Contains(low, "awaiting response headers"):
		return "timeout: the switch did not answer in time (busy CPU, or a slow command; mds.answer_timeout)"
	case strings.Contains(low, "connection refused"):
		return "NX-API not listening (connection refused): feature nxapi off, or another port (show nxapi)"
	case strings.Contains(low, "no such host"):
		return "switch name not found in DNS: check the url"
	case strings.Contains(low, "doesn't contain any ip sans") || strings.Contains(low, "not valid for") || strings.Contains(low, "certificate is valid for"):
		return "TLS: the switch certificate is not for this address: set tls_server_name to a name in the certificate"
	case strings.Contains(low, "x509") || strings.Contains(low, "tls:"):
		return "TLS: the switch certificate is not trusted: set ca_file to the CA that signed it"
	case strings.Contains(low, "no route to host") || strings.Contains(low, "network is unreachable") || strings.Contains(low, "i/o timeout"):
		return "switch unreachable (no route or dial timeout): firewall or management network"
	case strings.Contains(low, "connection reset") || strings.Contains(low, "eof") || errors.Is(err, httpx.ErrStalled):
		return "connection cut by the switch (NX-API restarted, session limit, or a firewall)"
	case errors.Is(err, errChunkCap):
		return fmt.Sprintf("answer over SANset's %d MB memory cap for one command, not read (a fabric this large: tell the SANset team): ", maxChunkedBytes>>20) + clip(msg, 100)
	case errors.Is(err, errTooLarge):
		return "answer too large for NX-API (chunk mode failed too): " + clip(msg, 100)
	case errors.Is(err, errNoJSON):
		return "command has no JSON on this release: " + clip(msg, 100)
	case strings.Contains(low, "permission denied"):
		return "command refused (permission denied: the account's role cannot run it): " + clip(msg, 100)
	case strings.Contains(low, "invalid command") || strings.Contains(low, "input cli command error"):
		return "command refused by the switch: " + clip(msg, 100)
	case strings.Contains(low, "mds: answer:") || strings.Contains(low, "invalid character"):
		return "unreadable answer: " + clip(msg, 100)
	}
	return clip(msg, 160)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
