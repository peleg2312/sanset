package probe

import (
	"regexp"
	"strings"
)

// hints: what a FAILED line means and what to do, by the text of the error.
// First match wins, so the specific ones come first. The errors come from
// net/http, crypto/tls and the sources' own wrapping; nothing here asks the
// source anything.
var hints = []struct{ has, hint string }{
	{"is not set", "the password or token is read from the environment or a file named in the config; set it where the probe runs"},
	{"password_file", "the password file named in the config cannot be read here: check the path and who may read it"},
	{"HTTP 503", "the source said it is busy or unavailable: run this source again in a few minutes (T5)"},
	{"HTTP 429", "the source said slow down: run this source again in a few minutes (T5)"},
	{"HTTP 401", "the account or password was refused: check the user and the password file; for OpenShift the token (expired?)"},
	{"HTTP 403", "the account is known but not allowed this call: it needs the read-only or monitor role (docs/sources.md)"},
	{"HTTP 404", "the address answers but has no such path: wrong URL or base path, or a version without this API (docs/versions.md)"},
	{"no such host", "the name does not resolve from this machine: check the host in url, DNS or /etc/hosts"},
	{"connection refused", "nothing listens on that address and port: check the port in url and that the service is running"},
	{"no route to host", "no network path from this machine to the source: routing or firewall"},
	{"network is unreachable", "no network path from this machine to the source: routing or firewall"},
	{"server gave HTTP response to HTTPS client", "that port speaks plain HTTP, not HTTPS: wrong port, or a proxy in front"},
	{"unknown authority", "the certificate is not signed by a CA this machine knows: set ca_file to the source's CA (never turn verification off for a real source)"},
	{"certificate has expired", "the source's certificate has expired: renew it on the source"},
	{"not yet valid", "the certificate is not valid yet: compare the clocks (T1)"},
	{"legacy Common Name", "the certificate has only a common name (CN) and no subject alternative name (SAN), which Go refuses: reissue it with a SAN, or set tls_server_name to a name that is in its SAN (verification stays on)"},
	{"doesn't contain any IP SANs", "the certificate has no IP address: put the host name from the certificate in url"},
	{"is valid for", "the certificate is for another name than the one in url: use the name in the certificate"},
	{"x509:", "the certificate was refused: see the text above; ca_file must hold the CA that signed it"},
	{"TLS handshake timeout", "the port accepts a connection but never completes TLS: wrong port, a firewall holding the connection, or an overloaded source"},
	{"tls:", "the TLS handshake failed: wrong port, or a TLS version or cipher the source does not offer"},
	{"timeout awaiting response headers", "the source accepted the call and never answered: overloaded, or a firewall dropping the answer; try the same URL with curl from this machine"},
	{"i/o timeout", "no answer from the source: a firewall dropping packets, or it is down; try nc or curl from this machine"},
	{"context deadline exceeded", "the source did not finish within this source's deadline (60% of its interval): it is slow or not answering; try curl from this machine, and see R2 in docs/site-day.md"},
	{"connection reset", "the connection was closed by the source or something in between (proxy, load balancer, firewall)"},
	{"invalid character '<'", "the answer is a web page, not data: a login page, a proxy or the wrong port"},
	{"decode: EOF", "the answer was empty: a proxy or the source closed the call without data"},
	{"unexpected EOF", "the answer was cut off: the connection closed mid-way (proxy limit, source restart)"},
	{"is empty", "the answer was empty: nothing to read from the source yet"},
	{"empty token", "login answered but gave no token: wrong account type or URL"},
}

var urlQuery = regexp.MustCompile(`(https?://[^"\s?]+)\?[^"\s]*`)

// tidyErr shortens an error for the summary line: the long query string of a
// URL carries nothing a person needs (the details keep the full text).
func tidyErr(s string) string { return urlQuery.ReplaceAllString(s, "$1?...") }

// Hint is what to do about a failed source, from its error text; "" when
// the text matches nothing known.
func Hint(err string) string {
	for _, h := range hints {
		if strings.Contains(err, h.has) {
			return h.hint
		}
	}
	return ""
}
