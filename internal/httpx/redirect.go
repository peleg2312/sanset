package httpx

import (
	"errors"
	"net/http"
	"strings"
)

// redirectSafeHeaders may follow a redirect to another host. Go itself drops
// Authorization and Cookie there, but not a token in a header of its own
// (GitLab's PRIVATE-TOKEN, a kuparashit X-API-Key, a brain MCP server's
// headers): those would be handed to whatever host the answer names.
var redirectSafeHeaders = map[string]bool{
	"Accept": true, "Accept-Encoding": true, "Accept-Language": true, "Content-Type": true,
	"User-Agent": true, "If-None-Match": true, "If-Modified-Since": true, "Range": true,
}

// CheckRedirect follows at most 5 redirects. To another host (or port), it
// keeps only harmless headers, so no credential leaves with the request. It
// never follows https to http.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("stopped after 5 redirects")
	}
	first := via[0]
	if first.URL.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("refused a redirect from https to " + req.URL.Scheme + "://" + req.URL.Host)
	}
	if !strings.EqualFold(req.URL.Host, first.URL.Host) {
		for k := range req.Header {
			if !redirectSafeHeaders[http.CanonicalHeaderKey(k)] {
				req.Header.Del(k)
			}
		}
	}
	return nil
}
