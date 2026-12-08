package brain

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// GitLab reads one project through the GitLab REST API v4, read only: the
// head commit of a branch, and an archive of that commit. With a project
// access token of role Reporter and scopes read_api + read_repository it
// cannot change anything.
type GitLab struct {
	Base, Project, Ref string
	Token              string
	Bearer             bool // Authorization: Bearer instead of PRIVATE-TOKEN
	HTTP               *http.Client
	Calls, Bytes       int64 // since this client was made
}

// Commit is a branch's head.
type Commit struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	AuthorName  string    `json:"author_name"`
	CommittedAt time.Time `json:"committed_date"`
}

// HTTPClient builds the client for GitLab and the brain's MCP servers: the
// site CA (or no check, lab only), no proxy from the environment (air gap:
// nothing leaves by accident), keep-alive, compression.
func HTTPClient(caFile string, insecure bool, timeout time.Duration) (*http.Client, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure} //nolint:gosec // lab-only switch, off by default
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("brain: ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("brain: ca_file %s holds no PEM certificate", caFile)
		}
		tc.RootCAs = pool
	}
	// A redirect to another host drops PRIVATE-TOKEN and the MCP servers' own
	// headers (Go only drops Authorization and Cookie).
	return &http.Client{Timeout: timeout, CheckRedirect: httpx.CheckRedirect, Transport: &http.Transport{
		Proxy: nil, TLSClientConfig: tc, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
	}}, nil
}

// NewGitLab builds a client from the brain config; token is the token itself.
func NewGitLab(c config.Brain, token string, hc *http.Client) *GitLab {
	c = c.WithDefaults()
	return &GitLab{Base: c.GitLabURL, Project: c.Project, Ref: c.Ref, Token: strings.TrimSpace(token), Bearer: c.TokenHeader == "bearer", HTTP: hc}
}

func (g *GitLab) url(p string, q url.Values) string {
	u := g.Base + "/api/v4/projects/" + url.PathEscape(g.Project) + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// ErrAuth means GitLab refused the token.
var ErrAuth = errors.New("GitLab refused the token (401/403): check it is a valid read_api + read_repository token for this project")

func (g *GitLab) get(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if g.Token != "" {
		if g.Bearer {
			req.Header.Set("Authorization", "Bearer "+g.Token)
		} else {
			req.Header.Set("PRIVATE-TOKEN", g.Token)
		}
	}
	req.Header.Set("User-Agent", "sanset-brain")
	g.Calls++
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrAuth
	case http.StatusNotFound:
		return nil, fmt.Errorf("GitLab: not found (404): no project %q or no branch %q it lets this token see", g.Project, g.Ref)
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return nil, &BusyError{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
	}
	return nil, fmt.Errorf("GitLab: %s: %s", resp.Status, strings.TrimSpace(string(b)))
}

// BusyError is a 429/503: the whole source slows down (docs/source-load.md).
type BusyError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("busy (%d), asked to wait %v", e.Status, e.RetryAfter)
}

func retryAfter(v string) time.Duration {
	if s, err := time.ParseDuration(strings.TrimSpace(v) + "s"); err == nil && s > 0 {
		return min(s, 30*time.Minute)
	}
	return 5 * time.Minute
}

// Head returns the newest commit of the branch (one call).
func (g *GitLab) Head(ctx context.Context) (*Commit, error) {
	resp, err := g.get(ctx, g.url("/repository/branches/"+url.PathEscape(g.Ref), nil))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var br struct {
		Commit Commit `json:"commit"`
	}
	cr := &countReader{r: io.LimitReader(resp.Body, 1<<20)}
	err = json.NewDecoder(cr).Decode(&br)
	g.Bytes += cr.n
	if err != nil || br.Commit.ID == "" {
		return nil, errors.New("GitLab: the branch answer has no commit id; is the URL GitLab's?")
	}
	return &br.Commit, nil
}

// Archive downloads the repository at sha as .tar.gz (one call) and reads
// it into a Bundle.
func (g *GitLab) Archive(ctx context.Context, sha, plugin string, docs []string) (*Bundle, error) {
	resp, err := g.get(ctx, g.url("/repository/archive.tar.gz", url.Values{"sha": {sha}}))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	cr := &countReader{r: resp.Body}
	b, err := ReadArchive(cr, plugin, docs...)
	g.Bytes += cr.n
	return b, err
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
