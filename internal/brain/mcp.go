package brain

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// MCPClient calls one of the brain's MCP servers (Streamable HTTP, plain
// JSON or SSE answers, bearer token from the brain's .mcp.json). The
// servers read live systems (Unisphere, switches, ONTAP), so every server
// has its own budget per api replica:
//   - at most max_concurrent calls at once (default 2);
//   - at most calls_per_minute / replicas calls in any minute (default 30
//     for the whole of SANset, the live-read cap of docs/source-load.md);
//   - a 429/503 pauses the server (Retry-After, at least 30 s) and halves
//     its rate, halving again per busy answer, back to full after 10 quiet
//     minutes;
//   - 3 failures in a row open a breaker for 2 minutes;
//   - 45 s per call, 48 KB of answer kept.
//
// A call over budget is refused at once with a message the model reads; it
// never queues against the server.
type MCPClient struct {
	Name     string
	URL      string
	Headers  map[string]string
	HTTP     *http.Client
	Policy   config.BrainServer
	Replicas int
	Version  string

	sem chan struct{}

	mu        sync.Mutex
	session   string
	proto     string
	tools     []RemoteTool
	toolsAt   time.Time
	toolsErr  error
	listing   *toolsFlight // the tools/list in flight, shared by every caller
	window    []time.Time  // call starts in the last minute
	pause     time.Time
	slow      float64 // share of the rate allowed, 1 = full
	lastBusy  time.Time
	fails     int
	openUntil time.Time
	lastErr   string
	lastCall  time.Time

	calls, errs, refused atomic.Int64
	nextID               atomic.Int64
}

// RemoteTool is a tool a brain server offers.
type RemoteTool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Annotations ToolAnnotations `json:"annotations"`
	// Hidden says why SANset does not offer it ("" = offered).
	Hidden string `json:"hidden,omitempty"`
}

// MaxAnswerBytes is how much of one tool answer reaches the model.
const MaxAnswerBytes = 48 << 10

// NewMCPClient builds a client for a server from the brain.
func NewMCPClient(s Server, p config.BrainServer, replicas int, hc *http.Client, version string) *MCPClient {
	if replicas < 1 {
		replicas = 1
	}
	return &MCPClient{Name: s.Name, URL: s.URL, Headers: s.Headers, HTTP: hc, Policy: p, Replicas: replicas, Version: version,
		sem: make(chan struct{}, max(1, p.MaxConcurrent)), slow: 1}
}

// PerMinute is this replica's share of the server's call budget.
func (c *MCPClient) PerMinute() int {
	return max(1, c.Policy.CallsPerMinute/c.Replicas)
}

// ClientStats is a server's use since the api started, for Settings.
type ClientStats struct {
	Calls, Errors, Refused int64
	LastError              string
	LastCall               time.Time
	PausedUntil            time.Time
	RateShare              float64
	BreakerOpen            bool
}

// Stats reports the client's counters.
func (c *MCPClient) Stats() ClientStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ClientStats{Calls: c.calls.Load(), Errors: c.errs.Load(), Refused: c.refused.Load(), LastError: c.lastErr, LastCall: c.lastCall,
		PausedUntil: c.pause, RateShare: c.slow, BreakerOpen: time.Now().Before(c.openUntil)}
}

// admit takes a budget slot or says why not.
func (c *MCPClient) admit(now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Before(c.openUntil) {
		return fmt.Errorf("brain server %s failed 3 times in a row; SANset tries it again after %s", c.Name, c.openUntil.Format("15:04:05"))
	}
	if now.Before(c.pause) {
		return fmt.Errorf("brain server %s answered busy; SANset waits until %s before asking it again", c.Name, c.pause.Format("15:04:05"))
	}
	if c.slow < 1 && now.Sub(c.lastBusy) > 10*time.Minute {
		c.slow = 1
	}
	keep := c.window[:0]
	for _, t := range c.window {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	c.window = keep
	limit := max(1, int(float64(c.PerMinute())*c.slow))
	if len(c.window) >= limit {
		wait := time.Minute - now.Sub(c.window[0])
		return fmt.Errorf("brain server %s: its budget of %d calls a minute is used (it reads live systems); try again in %ds or answer from what you have", c.Name, limit, int(wait.Seconds())+1)
	}
	c.window = append(c.window, now)
	c.lastCall = now
	return nil
}

func (c *MCPClient) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var busy *BusyError
	switch {
	case errors.As(err, &busy):
		c.slow = max(c.slow/2, 1.0/16)
		c.lastBusy = time.Now()
		c.pause = time.Now().Add(max(busy.RetryAfter, 30*time.Second))
		c.lastErr = err.Error()
	case err != nil:
		c.fails++
		c.lastErr = err.Error()
		if c.fails >= 3 {
			c.openUntil = time.Now().Add(2 * time.Minute)
			c.fails = 0
		}
	default:
		c.fails = 0
	}
}

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

var errSessionGone = errors.New("mcp session expired")

// post sends one JSON-RPC message and returns the answer to it (nil for a
// notification).
func (c *MCPClient) post(ctx context.Context, method string, params any, notify bool) (json.RawMessage, error) {
	m := rpcMsg{JSONRPC: "2.0", Method: method, Params: params}
	var id int64
	if !notify {
		id = c.nextID.Add(1)
		m.ID = &id
	}
	body, _ := json.Marshal(m)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	sess, proto := c.session, c.proto
	c.mu.Unlock()
	if sess != "" && method != "initialize" {
		req.Header.Set("Mcp-Session-Id", sess)
	}
	if proto != "" && method != "initialize" {
		req.Header.Set("MCP-Protocol-Version", proto)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = SafeURL(ue.URL) // a token in the query or user info never reaches a log, screen or the model
		}
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound && sess != "" && method != "initialize":
		return nil, errSessionGone
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
		return nil, &BusyError{Status: resp.StatusCode, RetryAfter: retryAfterShort(resp.Header.Get("Retry-After"))}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("brain server %s refused the token from the brain's .mcp.json (%d)", c.Name, resp.StatusCode)
	case resp.StatusCode/100 != 2:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("brain server %s: %s %s", c.Name, resp.Status, strings.TrimSpace(string(b)))
	}
	if method == "initialize" {
		if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
			c.mu.Lock()
			c.session = s
			c.mu.Unlock()
		}
	}
	if notify {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, nil
	}
	body1 := io.LimitReader(resp.Body, 4<<20)
	var ans *rpcMsg
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		ans, err = readSSE(body1, id)
	} else {
		var a rpcMsg
		err = json.NewDecoder(body1).Decode(&a)
		ans = &a
	}
	if err != nil {
		return nil, fmt.Errorf("brain server %s: %w", c.Name, err)
	}
	if ans.Error != nil {
		return nil, fmt.Errorf("brain server %s: %s (%d)", c.Name, ans.Error.Message, ans.Error.Code)
	}
	return ans.Result, nil
}

// readSSE returns the answer with the given id from an event stream.
func readSSE(r io.Reader, id int64) (*rpcMsg, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var data strings.Builder
	flush := func() *rpcMsg {
		defer data.Reset()
		if data.Len() == 0 {
			return nil
		}
		var m rpcMsg
		if json.Unmarshal([]byte(data.String()), &m) == nil && m.ID != nil && *m.ID == id && (m.Result != nil || m.Error != nil) {
			return &m
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if m := flush(); m != nil {
				return m, nil
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(v, " "))
		}
	}
	if m := flush(); m != nil {
		return m, nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("the event stream ended without an answer")
}

func retryAfterShort(v string) time.Duration {
	if s, err := time.ParseDuration(strings.TrimSpace(v) + "s"); err == nil && s > 0 {
		return min(s, 15*time.Minute)
	}
	return time.Minute
}

// ensure runs the MCP handshake once per session.
func (c *MCPClient) ensure(ctx context.Context) error {
	c.mu.Lock()
	ready := c.proto != ""
	c.mu.Unlock()
	if ready {
		return nil
	}
	res, err := c.post(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "sanset", "version": c.Version},
	}, false)
	if err != nil {
		return err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	json.Unmarshal(res, &init)
	if init.ProtocolVersion == "" {
		init.ProtocolVersion = "2025-03-26"
	}
	c.mu.Lock()
	c.proto = init.ProtocolVersion
	c.mu.Unlock()
	_, err = c.post(ctx, "notifications/initialized", nil, true)
	return err
}

func (c *MCPClient) reset() {
	c.mu.Lock()
	c.session, c.proto = "", ""
	c.mu.Unlock()
}

// rpc runs one request inside the budget, re-opening an expired session once.
func (c *MCPClient) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := c.admit(time.Now()); err != nil {
		c.refused.Add(1)
		return nil, err
	}
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// A busy answer or the breaker may have come while this call waited
	// for a slot: it is not sent then.
	c.mu.Lock()
	now := time.Now()
	paused, open := now.Before(c.pause), now.Before(c.openUntil)
	c.mu.Unlock()
	if paused || open {
		c.refused.Add(1)
		return nil, fmt.Errorf("brain server %s answered busy or failed just now; SANset is not asking it again yet", c.Name)
	}
	c.calls.Add(1)
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	res, err := c.try(ctx, method, params)
	if errors.Is(err, errSessionGone) {
		c.reset()
		res, err = c.try(ctx, method, params)
	}
	if err != nil {
		c.errs.Add(1)
	}
	c.record(err)
	return res, err
}

func (c *MCPClient) try(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := c.ensure(ctx); err != nil {
		return nil, err
	}
	return c.post(ctx, method, params, false)
}

// toolsFlight is one tools/list run that every concurrent caller waits on.
type toolsFlight struct {
	done  chan struct{}
	tools []RemoteTool
	err   error
}

// Tools lists the server's tools, each judged by the read-only guard and
// the deny list. The list is kept an hour (failures 5 minutes). One list
// runs at a time, detached from the caller: a page that closes or a short
// wait does not cancel it (and its cancel is never kept as the server's
// answer for 5 minutes), and ten pages opening at once cost one call.
func (c *MCPClient) Tools(ctx context.Context) ([]RemoteTool, error) {
	c.mu.Lock()
	if !c.toolsAt.IsZero() && (time.Since(c.toolsAt) < time.Hour && c.toolsErr == nil || time.Since(c.toolsAt) < 5*time.Minute) {
		t, err := c.tools, c.toolsErr
		c.mu.Unlock()
		return t, err
	}
	f := c.listing
	if f == nil {
		f = &toolsFlight{done: make(chan struct{})}
		c.listing = f
		go c.listTools(f)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.tools, f.err
	case <-ctx.Done():
		return nil, fmt.Errorf("brain server %s: its tool list is still being read: %w", c.Name, ctx.Err())
	}
}

func (c *MCPClient) listTools(f *toolsFlight) {
	all, err := c.fetchTools(context.Background()) // rpc bounds it to 45 s
	var busy *BusyError
	c.mu.Lock()
	if !errors.As(err, &busy) && !strings.Contains(fmt.Sprint(err), "budget") { // busy or over budget: not kept, a later try may pass
		c.tools, c.toolsErr, c.toolsAt = all, err, time.Now()
	}
	c.listing = nil
	c.mu.Unlock()
	f.tools, f.err = all, err
	close(f.done)
}

func (c *MCPClient) fetchTools(ctx context.Context) ([]RemoteTool, error) {
	var all []RemoteTool
	var cursor string
	var err error
	for page := 0; page < 5; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var res json.RawMessage
		if res, err = c.rpc(ctx, "tools/list", params); err != nil {
			break
		}
		var out struct {
			Tools      []RemoteTool `json:"tools"`
			NextCursor string       `json:"nextCursor"`
		}
		if err = json.Unmarshal(res, &out); err != nil {
			break
		}
		all = append(all, out.Tools...)
		if cursor = out.NextCursor; cursor == "" {
			break
		}
	}
	for i := range all {
		t := &all[i]
		if why := WhyNotReadOnly(t.Name, t.Annotations); why != "" {
			t.Hidden = why
		} else if Denied(t.Name, c.Policy.Deny) {
			t.Hidden = "switched off in Settings"
		}
	}
	if err != nil {
		return nil, err
	}
	return all, nil
}

// SafeURL drops the query and any user info (a token could hide there).
func SafeURL(s string) string {
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "(no usable url)"
	}
	q := ""
	if u.RawQuery != "" {
		q = "?…"
	}
	return u.Scheme + "://" + u.Host + u.Path + q
}

// Call runs one tool when the guard lets it; the answer is the tool's text.
func (c *MCPClient) Call(ctx context.Context, tool string, args map[string]any) (string, bool, error) {
	tools, err := c.Tools(ctx)
	if err != nil {
		return "", true, err
	}
	var t *RemoteTool
	for i := range tools {
		if tools[i].Name == tool {
			t = &tools[i]
		}
	}
	switch {
	case t == nil:
		return "", true, fmt.Errorf("brain server %s has no tool %q; list its tools first", c.Name, tool)
	case t.Hidden != "":
		c.refused.Add(1)
		return "", true, fmt.Errorf("SANset does not call %s on %s: %s", tool, c.Name, t.Hidden)
	}
	if why := WhyRefuseCall(args); why != "" {
		c.refused.Add(1)
		return "", true, fmt.Errorf("SANset does not send this call to %s: %s (read only)", c.Name, why)
	}
	if args == nil {
		args = map[string]any{}
	}
	res, err := c.rpc(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return "", true, err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", true, fmt.Errorf("brain server %s: answer: %w", c.Name, err)
	}
	var b strings.Builder
	for _, x := range out.Content {
		if x.Type == "text" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(x.Text)
		}
	}
	if b.Len() == 0 && len(out.Structured) > 0 {
		b.Write(out.Structured)
	}
	text := b.String()
	if len(text) > MaxAnswerBytes {
		text = text[:MaxAnswerBytes] + "\n…[cut at 48 KB: ask the tool for less]"
	}
	return text, out.IsError, nil
}
