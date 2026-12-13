package kupapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// SignInWait is how long Test waits for the first answer byte.
var SignInWait = 30 * time.Second

// SignIn asks for the datastore download (the smallest) and reads only the
// answer's status, then hangs up (Settings > Sources > Test): a 2xx or 304
// says the address and token are good, a 401/403 that the token is refused.
// Only the configured (or first) token form is tried.
func (c *Client) SignIn(ctx context.Context) (string, error) {
	tok, err := c.src.Token()
	if err != nil {
		return "", err
	}
	path := c.src.Kup.Path("ds")
	if path == "" {
		path = "/ds"
	}
	tr, err := httpx.NewTransport(httpx.Options{CAFile: c.src.CAFile, TLSServerName: c.src.TLSServerName,
		InsecureSkipVerify: c.src.InsecureSkipVerify, LegacyTLS: c.src.TLSLegacy, ResponseHeaderTimeout: SignInWait})
	if err != nil {
		return "", err
	}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, SignInWait+5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.src.URL, "/")+path, nil)
	if err != nil {
		return "", err
	}
	header, prefix := c.src.Kup.TokenHeader, c.src.Kup.Prefix()
	if c.auto {
		header, prefix = authForms[c.form.Load()].Header, authForms[c.form.Load()].Prefix
	}
	req.Header.Set(header, prefix+tok)
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Transport: tr, CheckRedirect: httpx.CheckRedirect}).Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w (an export that is still being built may take longer than %s)", path, err, SignInWait)
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 512)
	resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 2 || resp.StatusCode == http.StatusNotModified:
		return fmt.Sprintf("GET %s answered %s", path, resp.Status), nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return "", fmt.Errorf("GET %s: %s: the token was refused (token header %q)", path, resp.Status, header)
	}
	return "", fmt.Errorf("GET %s: %s", path, resp.Status)
}
