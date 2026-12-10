package mds

// Transport failures of NX-API, told so the operator knows what to do.
//
// Every failure of a call to the switch is turned into an error whose text
// names the cause and the fix (wrong password, NX-API off, wrong port or
// scheme, certificate, cut answer) and logged once with the switch name.
// The text reaches the Sources page (the cycle's error) and `sanset probe`.
//
// Vendor facts used here:
//   - nxapi_auth ends 600 s after login, not configurable; a new one needs a
//     full AAA login: https://developer.cisco.com/docs/nx-os/nx-api-cli-security
//   - A 401 with a stored session means the session ended: drop it, log in
//     once, send again; a 401 without one is a refused login (Ansible
//     ansible.netcommon httpapi_base.handle_httperror,
//     https://github.com/ansible-collections/ansible.netcommon/blob/main/plugins/plugin_utils/httpapi_base.py).
//   - A refused command makes NX-API answer HTTP 400 ("HTTP Error 400: Bad
//     Request", https://groups.google.com/g/ansible-project/c/1rN43UciuA4/m/wHpUL0EDCQAJ)
//     with the per-command outputs (code, msg, clierror) in the body; the
//     Ansible cisco.nxos httpapi reads code/msg/clierror per output
//     (https://github.com/ansible-collections/cisco.nxos/blob/main/plugins/httpapi/nxos.py).
//   - A command after a failed one may answer "Command not ran due to
//     previous failures" (NX-API JSON-RPC code -32008,
//     https://community.cisco.com/t5/devnet-general-discussions/nx-api-tacacs-authorization-issues/td-p/3564494).
//   - NX-API's ports are set with "nxapi http port" / "nxapi https port"
//     (show nxapi: http_port, https_port; 8443 in Cisco's example,
//     https://developer.cisco.com/docs/mds-9000-nx-api-reference/getting-started-with-cisco-mds-9000-series-nx-api).
//     The default self-signed certificate is issued to CN=nxos (same page).
//   - MDS NX-API accepts TLS 1.0-1.2 by default
//     (https://www.dell.com/support/kbdoc/000224554); Nexus defaults to
//     TLS 1.1 and 1.2 with weak ciphers off
//     (https://developer.cisco.com/docs/cisco-nexus-3000-and-9000-series-nx-api-rest-sdk-user-guide-and-api-reference-release-9-2x/configuring-nx-api-management).
//     SANset asks TLS 1.2+, which every release on site offers.

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// ---------------------------------------------------------------- refused logins

// A refused login (HTTP 401 to a username and password) is not tried again
// with the same password for loginHold. Each try is a failed AAA login on
// TACACS/LDAP: with 12 switches, a joined call, its split and the UI's live
// reads, a wrong or expired password made dozens of failed logins in 15
// minutes and locked the AD service account (for every switch, and for
// whatever else uses it). A rotated password (the Secret file changes) is
// tried at once.
var loginHold = 15 * time.Minute

// sharedHold: when two switches refused the same username and password,
// every switch holds that pair (it is the password, not one switch).
const sharedHold = 2

type authKey struct{ user, pw string }

type authRefusal struct {
	at       time.Time
	switches map[string]time.Time
	by       string // the switch that refused last
}

var authGuard = struct {
	sync.Mutex
	m map[authKey]*authRefusal
}{m: map[authKey]*authRefusal{}}

// ResetLoginHolds forgets every refused login. For tests only: tests in
// other packages reuse one user, password and switch name, so one test's
// refused login would hold the next test's. Production never calls it.
func ResetLoginHolds() {
	authGuard.Lock()
	authGuard.m = map[authKey]*authRefusal{}
	authGuard.Unlock()
	retryNow.Lock()
	retryNow.m, retryNow.built = map[string]bool{}, map[string]bool{}
	retryNow.Unlock()
}

// retryNow: switches whose source was (re)built since their refusal (a
// saved change in Settings, a new URL or user): their next login is sent
// once even under a hold. A 401 there holds them again.
var retryNow = struct {
	sync.Mutex
	m     map[string]bool
	built map[string]bool // switches New has built a client for
}{m: map[string]bool{}, built: map[string]bool{}}

// rebuilt is called by New: the first client of a switch in this process
// changes nothing; a later one (its source was saved again) forgets the
// switch's refusals and lets its next login through.
func rebuilt(sw string) {
	retryNow.Lock()
	again := retryNow.built[sw]
	retryNow.built[sw] = true
	retryNow.Unlock()
	if again {
		forgetSwitch(sw)
	}
}

// forgetSwitch drops the refused logins of switch sw and lets its next
// login through once: its source was set up again (New), so the URL, port,
// protocol or user may be what caused the 401 (a switch moved to http on a
// wrong port answered 401 and held every switch for 15 minutes).
func forgetSwitch(sw string) {
	authGuard.Lock()
	for _, r := range authGuard.m {
		delete(r.switches, sw)
	}
	authGuard.Unlock()
	retryNow.Lock()
	retryNow.m[sw] = true
	retryNow.Unlock()
}

// takeRetry reports (once) that sw may try a login now.
func takeRetry(sw string) bool {
	retryNow.Lock()
	defer retryNow.Unlock()
	if retryNow.m[sw] {
		delete(retryNow.m, sw)
		return true
	}
	return false
}

func keyFor(user, pw string) authKey {
	h := sha256.Sum256([]byte(pw))
	return authKey{user: user, pw: string(h[:])}
}

// errLoginHeld: SANset does not send a login it expects to be refused.
var errLoginHeld = errors.New("login held after a refused login")

// heldError says why a login is held.
func heldError(sw, user, pw string, until time.Time) error {
	authGuard.Lock()
	r := authGuard.m[keyFor(user, pw)]
	by, at := sw, time.Time{}
	if r != nil {
		by, at = r.by, r.at
	}
	authGuard.Unlock()
	return fmt.Errorf("%w: switch %s refused the login of user %q at %s (HTTP 401); this password is not sent again until %s",
		errLoginHeld, by, user, at.Format(time.TimeOnly), until.Format(time.TimeOnly))
}

// loginHeld reports whether a login for user/pw to switch sw must wait,
// and until when.
func loginHeld(sw, user, pw string, now time.Time) (time.Time, bool) {
	authGuard.Lock()
	defer authGuard.Unlock()
	r := authGuard.m[keyFor(user, pw)]
	if r == nil {
		return time.Time{}, false
	}
	if at, ok := r.switches[sw]; ok && now.Sub(at) < loginHold {
		return at.Add(loginHold), true
	}
	n := 0
	last := time.Time{}
	for _, at := range r.switches {
		if now.Sub(at) < loginHold {
			n++
			if at.After(last) {
				last = at
			}
		}
	}
	if n >= sharedHold {
		return last.Add(loginHold), true
	}
	return time.Time{}, false
}

func noteLoginRefused(sw, user, pw string, now time.Time) {
	authGuard.Lock()
	defer authGuard.Unlock()
	k := keyFor(user, pw)
	r := authGuard.m[k]
	if r == nil {
		r = &authRefusal{switches: map[string]time.Time{}}
		authGuard.m[k] = r
	}
	r.at, r.by = now, sw
	r.switches[sw] = now
}

func noteLoginOK(sw, user, pw string) {
	authGuard.Lock()
	defer authGuard.Unlock()
	if r := authGuard.m[keyFor(user, pw)]; r != nil {
		delete(r.switches, sw)
	}
}

// ---------------------------------------------------------------- session accounting

// countLogin counts a full NX-API login (basic auth sent, no session
// cookie): sanset_mds_nxapi_logins_total{instance}. With the cookie kept,
// a switch sees about one login per 7 minutes per poller.
func (c *Client) countLogin() {
	metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_mds_nxapi_logins_total{source=%q,instance=%q}`, config.TypeMDS, c.src.Name)).Inc()
	c.logins.Add(1)
}

// Logins is how many full logins this client sent (basic auth, no cookie).
func (c *Client) Logins() int64 { return c.logins.Load() }

// noteNoCookie: the switch answered a login without an nxapi_auth cookie
// (NX-API with certificate login, or a cookie Go refuses to read). Every
// call then is a full AAA login: said once per client.
func (c *Client) noteNoCookie() {
	if c.noCookieSaid.Swap(true) {
		return
	}
	sources.Problem(config.TypeMDS, c.src.Name, "nxapi_no_session",
		"the switch answered without an nxapi_auth session cookie: every NX-API call is a full login (AAA/TACACS load on the switch)")
}

// ---------------------------------------------------------------- errors with a cause

// transportError is a failed NX-API call: Error() says what happened and
// what to do; the cause stays reachable with errors.Is / errors.As.
type transportError struct {
	sw, what, hint string
	err            error
}

func (e *transportError) Error() string {
	s := "mds " + e.sw + ": " + e.what
	if e.hint != "" {
		s += " (" + e.hint + ")"
	}
	return s
}

func (e *transportError) Unwrap() error { return e.err }

// Reason is a short machine word for the failure, for logs and tests.
func (e *transportError) Reason() string { return reasonOf(e.err) }

var tagRE = regexp.MustCompile(`<[^>]*>`)

// shortBody trims an error answer to one readable line (nginx answers HTML).
func shortBody(b string) string {
	b = tagRE.ReplaceAllString(b, " ")
	b = strings.Join(strings.Fields(b), " ")
	if len(b) > 200 {
		b = b[:200] + "..."
	}
	return b
}

// reasonOf names the class of a transport failure.
func reasonOf(err error) string {
	var se *httpx.StatusError
	var hn x509.HostnameError
	var ua x509.UnknownAuthorityError
	var ci x509.CertificateInvalidError
	var rh tls.RecordHeaderError
	var oe *net.OpError
	var de *net.DNSError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errLoginHeld):
		return "login_held"
	case errors.Is(err, errNotNXAPI):
		return "not_nxapi"
	case errors.Is(err, errRequestRefused):
		return "request_refused"
	case errors.As(err, &se):
		switch b := strings.ToLower(se.Body); {
		case se.Code == http.StatusBadRequest && (strings.Contains(b, "https port") || strings.Contains(b, "http request to an https server")):
			// nginx: "The plain HTTP request was sent to HTTPS port"; Go: "Client sent an HTTP request to an HTTPS server."
			return "http_on_tls"
		}
		switch se.Code {
		case http.StatusUnauthorized:
			return "auth"
		case http.StatusForbidden:
			return "forbidden"
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			return "no_nxapi"
		case http.StatusServiceUnavailable, http.StatusTooManyRequests:
			return "busy"
		case http.StatusBadGateway, http.StatusGatewayTimeout:
			return "backend"
		}
		return fmt.Sprintf("http_%d", se.Code)
	case errors.As(err, &hn):
		return "tls_name"
	case errors.As(err, &ua):
		return "tls_untrusted"
	case errors.As(err, &ci):
		return "tls_cert"
	case errors.As(err, &rh):
		return "tls_not_tls"
	case strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return "tls_not_tls"
	case strings.Contains(err.Error(), "malformed HTTP response"):
		return "http_on_tls"
	case strings.Contains(err.Error(), "tls:"):
		return "tls_handshake"
	case errors.As(err, &de):
		return "dns"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	case errors.Is(err, httpx.ErrStalled):
		return "stalled"
	case isCut(err):
		return "cut"
	case errors.As(err, &oe) && oe.Op == "dial" && oe.Timeout():
		return "connect_timeout"
	case isTimeout(err):
		return "answer_timeout"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "deadline"
	}
	return "other"
}

// isCut: the connection broke before the answer was whole (reset, closed
// mid-answer, or JSON that ends early). A show command is safe to ask again.
func isCut(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, errCutAnswer) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "server closed idle connection") || strings.Contains(s, "connection reset by peer")
}

// errCutAnswer: a 200 answer whose JSON ends early (the switch closed the
// connection mid-answer without a length to check against).
var errCutAnswer = errors.New("answer cut short")

// cutJSON: the decode error means the text ended before the JSON did.
func cutJSON(err error) bool {
	var se *json.SyntaxError
	var xe *xml.SyntaxError
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &se) && strings.Contains(se.Error(), "unexpected end of JSON input") ||
		errors.As(err, &xe) && strings.Contains(xe.Msg, "unexpected EOF") // an answer over 1 MB comes as XML
}

// explain wraps a failed call's error with what the operator should do.
// It logs the failure once per call, with the switch and the reason.
func (c *Client) explain(err error, cmds []string) error {
	if err == nil {
		return nil
	}
	var te *transportError
	if errors.As(err, &te) || errors.Is(err, httpx.ErrNotReadOnly) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return err // the job was stopped: nothing to tell
	}
	sw, host := c.src.Name, c.hostPort()
	reason := reasonOf(err)
	var what, hint string
	var se *httpx.StatusError
	hasSE := errors.As(err, &se)
	switch reason {
	case "login_held":
		what = lastPart(err)
		hint = "check the username and password Secret, and that the account may log in on the switch (local or TACACS/LDAP); a changed password, URL or user is tried at once, and saving the source in Settings > Sources tries the login again now"
	case "auth":
		what = "the switch refused the login (HTTP 401)"
		hint = "check the username and password Secret, and that the account may log in on the switch (local or TACACS/LDAP); SANset waits " + loginHold.String() + " before it tries this password again so the account is not locked"
	case "forbidden":
		what = "the switch refused the call (HTTP 403)"
		hint = "the account's role may not use NX-API: give it network-operator; check nxapi ACLs"
	case "no_nxapi":
		what = fmt.Sprintf("no NX-API at %s/ins (HTTP %d)", c.src.URL, se.Code)
		hint = "is the URL's port the NX-API port (show nxapi: http_port / https_port)? Something else answers there"
	case "busy":
		what = fmt.Sprintf("the switch is busy (HTTP %d)", se.Code)
		hint = "SANset slowed down for this switch; other NX-API clients may be using its sessions"
	case "backend":
		what = fmt.Sprintf("the switch's web server answers but NX-API behind it does not (HTTP %d)", se.Code)
		hint = "NX-API's process on the switch is down or hung: check 'show nxapi'; 'no feature nxapi' then 'feature nxapi' restarts it (switch admins)"
	case "dns":
		what, hint = "the switch name does not resolve: "+host, "check the URL or the cluster DNS"
	case "refused":
		what = "connection refused at " + host
		hint = "NX-API is not listening there: is 'feature nxapi' on, and is the port the one in 'show nxapi' (http_port / https_port)?"
	case "unreachable":
		what, hint = "no route to "+host, "network or firewall between SANset and the switch's mgmt0"
	case "connect_timeout":
		what = "no answer to the connection at " + host
		hint = "a firewall or ACL drops it, the address is not the switch's mgmt0 IP, or NX-API listens on another port or VRF. " +
			"Check from a SANset node: curl -kv https://" + host + "/ins ; on the switch: 'show nxapi' (ports, VRF), 'show ip access-lists' and the mgmt0 ACL"
	case "tls_untrusted":
		what = "the switch's certificate is not trusted"
		hint = "set ca_file to the CA that signed it (or to the switch's own self-signed certificate); insecure_skip_verify only for a lab"
	case "tls_name":
		var hn x509.HostnameError
		errors.As(err, &hn)
		what = "the switch's certificate does not name " + c.Host()
		if hn.Certificate != nil && len(hn.Certificate.DNSNames) == 0 && len(hn.Certificate.IPAddresses) == 0 {
			hint = fmt.Sprintf("the certificate has no SAN, only CN=%q (NX-OS's self-signed default); Go refuses that: install a certificate with a SAN (nxapi certificate), or insecure_skip_verify", hn.Certificate.Subject.CommonName)
		} else {
			hint = "set tls_server_name to a name in the certificate, or use that name in the URL"
		}
	case "tls_cert":
		what, hint = "the switch's certificate is not valid", "expired, not yet valid, or signed with SHA-1: renew it (nxapi certificate)"
	case "tls_not_tls":
		what, hint = "the switch answered plain HTTP on an https URL", "use http:// for the nxapi http port, or the https port"
	case "http_on_tls":
		what, hint = "the URL says http:// but the port speaks HTTPS", "use https:// for this port (or the nxapi http port)"
	case "tls_handshake":
		what = "TLS handshake failed with " + host
		hint = "the switch may offer only TLS 1.0/1.1 or old ciphers: set 'nxapi ssl protocols TLSv1.2' on the switch"
	case "stalled":
		what, hint = "the answer stopped mid-way", "the switch stopped sending for "+bodyIdle.String()+"; SANset asked again once"
	case "cut":
		what = "the connection broke before the answer was whole (" + lastPart(err) + ")"
		hint = "a switch that drops NX-API connections under load, or a firewall idle timeout; SANset asked again once"
	case "answer_timeout":
		what = fmt.Sprintf("no answer in %s", answerWait(c.src))
		hint = "a slow switch: SANset now asks one command per call; raise mds.answer_timeout if single commands time out too"
	case "not_nxapi":
		what, hint = err.Error(), "the URL reaches a web page (the switch's web UI, DCNM or a proxy), not NX-API: use the NX-API port from 'show nxapi'"
	case "request_refused":
		what, hint = err.Error(), "NX-API refused the request as a whole: check NX-API on the switch (show nxapi) and that its release takes cli_show requests"
	case "deadline":
		what, hint = "the cycle's time ran out", "the switch answers slower than the cycle allows"
	default:
		if hasSE {
			what = fmt.Sprintf("HTTP %d: %s", se.Code, shortBody(se.Body))
		} else {
			what = err.Error()
		}
	}
	if hasSE && reason != "no_nxapi" && reason != "auth" {
		if b := shortBody(se.Body); b != "" && !strings.Contains(what, b) {
			what += ": " + b
		}
	}
	slog.Warn("NX-API call failed", "switch", sw, "host", host, "reason", reason, "commands", len(cmds), "err", err, "hint", hint)
	return &transportError{sw: sw, what: what, hint: hint, err: err}
}

// lastPart is the innermost text of an error chain ("EOF", "answer cut short after 40 bytes: ...").
func lastPart(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, "\": "); i >= 0 {
		return s[i+3:]
	}
	return s
}

// hostPort is host:port of the switch's URL.
func (c *Client) hostPort() string {
	h := c.Host()
	if i := strings.Index(c.src.URL, "://"); i >= 0 {
		rest := c.src.URL[i+3:]
		if j := strings.IndexAny(rest, "/?"); j >= 0 {
			rest = rest[:j]
		}
		if rest != "" {
			return rest
		}
	}
	return h
}

// Hopeless: the call failed in a way that asking each command alone would
// only repeat (login, network, TLS, NX-API down). The collector splits a
// failed joined call only when splitting can help (a timeout, a command
// the switch stops at).
func Hopeless(err error) bool {
	switch reasonOf(err) {
	case "login_held", "auth", "forbidden", "no_nxapi", "backend", "dns", "refused", "unreachable", "connect_timeout",
		"tls_untrusted", "tls_name", "tls_cert", "tls_not_tls", "http_on_tls", "tls_handshake", "not_nxapi", "request_refused":
		return true
	}
	return false
}

// ---------------------------------------------------------------- error answers that carry outputs

// insOutputs reads the outputs of an NX-API answer (JSON or XML): nil when
// the answer has none. top is the request-level code and msg, when the
// switch refused the whole request (no outputs).
func insOutputs(tree map[string]any) (outs []any, topCode, topMsg string) {
	api, _ := tree["ins_api"].(map[string]any)
	if api == nil {
		api = tree // XML: the root element is ins_api itself
	}
	outsNode, _ := api["outputs"].(map[string]any)
	switch o := outsNode["output"].(type) {
	case []any:
		outs = o
	case map[string]any:
		outs = []any{o} // one command answers an object, several an array
	}
	topCode, topMsg = str(api["code"]), str(api["msg"])
	if e, ok := api["error"].(map[string]any); ok && topMsg == "" { // JSON-RPC style
		topCode, topMsg = str(e["code"]), str(e["message"])
	}
	return outs, topCode, topMsg
}

// notRun: NX-API did not run this command because an earlier one in the
// same call failed; asked again alone.
func notRun(code, msg string) bool {
	m := strings.ToLower(msg)
	return code == "-32008" || strings.Contains(m, "not ran") || strings.Contains(m, "not run") || strings.Contains(m, "previous failure")
}

var errRequestRefused = errors.New("NX-API refused the request")

var errNotRun = errors.New("not run: an earlier command of the same call failed")

// sleepCtx waits d unless ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// cutRetryWait is the pause before a cut answer is asked again.
var cutRetryWait = time.Second
