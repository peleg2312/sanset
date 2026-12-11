package upgrade

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client calls one agent: the CLI talks to the agent on its own node, and
// the api pod forwards uploads to the agent on the node it runs on.
type Client struct {
	// BaseURL is the agent, e.g. https://127.0.0.1:9440.
	BaseURL string
	Token   string
	// HTTP defaults to a client with no overall timeout (uploads are big);
	// pass contexts with deadlines instead.
	HTTP *http.Client
}

// LocalClient is a client for the agent on this node, with the token from
// the agent's token file or the Secret.
func LocalClient(ctx context.Context, cfg *AgentConfig, run Runner) (*Client, error) {
	if run == nil {
		run = ExecRunner{}
	}
	tok, err := ReadToken(ctx, cfg, run)
	if err != nil {
		return nil, fmt.Errorf("agent token: %w", err)
	}
	pool, err := CAPool(cfg.TLSCA)
	if err != nil {
		return nil, err
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	c := &Client{BaseURL: "https://" + addr, Token: tok, HTTP: &http.Client{Transport: AgentTransport(pool)}}
	if speaksPlainHTTP(ctx, addr, pool) {
		// An agent from before TLS still runs on this node (it is replaced
		// at its next restart). Loopback only: nothing on the network.
		c.BaseURL, c.HTTP = "http://"+addr, &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	return c, nil
}

// speaksPlainHTTP reports whether the server at addr answers a TLS hello
// in plain HTTP. Any other outcome (TLS, nothing listening) is false.
func speaksPlainHTTP(ctx context.Context, addr string, pool *x509.CertPool) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	d := &tls.Dialer{Config: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		conn.Close()
		return false
	}
	return IsPlainHTTP(err)
}

// AgentError is an error answer from the agent. Code 409 means another
// upgrade is running; 400 means the file or request was refused.
type AgentError struct {
	Code int
	Msg  string
}

func (e *AgentError) Error() string { return e.Msg }

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, contentLength int64) (*Status, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if contentLength > 0 {
		req.ContentLength = contentLength
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upgrade agent: %w", plainHint(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, &AgentError{Code: resp.StatusCode, Msg: readErr(resp)}
	}
	var st Status
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return nil, fmt.Errorf("upgrade agent answer: %w", err)
	}
	st.normalize()
	return &st, nil
}

// Status is GET /v1/status.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	return c.do(ctx, http.MethodGet, "/v1/status", nil, 0)
}

// Upload sends an upgrade file (POST /v1/upload). The agent verifies it
// and starts the upgrade; the answer is the status right after the start.
// size may be 0 when unknown.
func (c *Client) Upload(ctx context.Context, file io.Reader, size int64, opt UploadOptions) (*Status, error) {
	q := url.Values{}
	if opt.By != "" {
		q.Set("by", opt.By)
	}
	if opt.AllowDowngrade {
		q.Set("allow_downgrade", "true")
	}
	if opt.Force {
		q.Set("force", "true")
	}
	p := "/v1/upload"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	return c.do(ctx, http.MethodPost, p, file, size)
}

// Rollback is POST /v1/rollback: back to the previous version.
func (c *Client) Rollback(ctx context.Context, by string) (*Status, error) {
	p := "/v1/rollback"
	if by != "" {
		p += "?by=" + url.QueryEscape(by)
	}
	return c.do(ctx, http.MethodPost, p, nil, 0)
}

// doJSON sends a call without a body and decodes the JSON answer into out.
func (c *Client) doJSON(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("upgrade agent: %w", plainHint(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return &AgentError{Code: resp.StatusCode, Msg: readErr(resp)}
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Backups is GET /v1/backups: the settings and state backups of every node.
func (c *Client) Backups(ctx context.Context) (*BackupList, error) {
	var l BackupList
	return &l, c.doJSON(ctx, http.MethodGet, "/v1/backups", &l)
}

// Restore is POST /v1/backups/{id}/restore on the node that holds it
// (empty node: the node the client talks to).
func (c *Client) Restore(ctx context.Context, id, node, by string) (*RestoreResult, error) {
	q := url.Values{}
	if node != "" {
		q.Set("node", node)
	}
	if by != "" {
		q.Set("by", by)
	}
	var r RestoreResult
	return &r, c.doJSON(ctx, http.MethodPost, "/v1/backups/"+url.PathEscape(id)+"/restore?"+q.Encode(), &r)
}
