// Package mds reads Cisco MDS 9000 switches through NX-API. It only ever
// sends "cli_show" requests whose commands pass config.SafeShow, so it cannot
// change a switch even if the account could (use a network-operator account).
// Every cycle is one HTTP call per switch: several show commands are joined
// with " ;" in a single ins_api request (NX-API takes at most 10).
//
// NX-API returns JSON up to 1 MB and switches to XML above that (MDS
// programmability guide), so an answer is read as either. The nxapi_auth
// cookie the switch sets is reused, so the switch does not run a full AAA
// login (often TACACS or LDAP) for every call; it expires after 600 s.
package mds

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
)

// Client talks to one switch.
type Client struct {
	src  config.Source
	http *httpx.Client
	pw   string
	jar  *sessionJar
	// slow: a joined call timed out; every command now goes alone.
	slow atomic.Bool
	// slowAt: when slow mode began, or when a single command last timed
	// out in it (unix ns). After slowRetry of clean split calls the next
	// multi-command call is joined again (slowTrial).
	slowAt    atomic.Int64
	slowTrial atomic.Bool
	now       func() time.Time // tests
	// logins: full logins sent (basic auth, no session cookie).
	logins       atomic.Int64
	noCookieSaid atomic.Bool
	repairedSaid atomic.Bool
}

// sessionJar keeps the switch's nxapi_auth cookie. NX-OS ends the cookie
// 600 s after it was issued, not configurable
// (https://developer.cisco.com/docs/nx-os/nx-api-cli-security), and the
// Set-Cookie carries no Expires, so the jar ages it itself: a cookie older
// than cookieMaxAge is dropped before it is sent, and the next call logs in
// again. Without that, every other 5-minute cycle first spent a call on a
// 401, and a chunked read that crossed the 600 s mark failed half-way.
type sessionJar struct {
	mu  sync.Mutex
	c   []*http.Cookie
	at  time.Time // when the switch issued the current value
	now func() time.Time
}

// cookieMaxAge: a cookie is not sent once it is this old (NX-OS ends it at
// 600 s; the margin covers a call that waits up to answer_timeout).
var cookieMaxAge = 420 * time.Second

func (j *sessionJar) clock() time.Time {
	if j.now != nil {
		return j.now()
	}
	return time.Now()
}

func (j *sessionJar) SetCookies(_ *url.URL, cs []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cs {
		if c.Name != "nxapi_auth" {
			continue
		}
		if c.MaxAge < 0 || c.Value == "" || !c.Expires.IsZero() && c.Expires.Before(j.clock()) {
			j.c = nil // the switch ended the session (logout or expired)
			continue
		}
		if len(j.c) == 0 || j.c[0].Value != c.Value {
			j.at = j.clock() // a new session; the same value sent again keeps its age
		}
		j.c = []*http.Cookie{{Name: c.Name, Value: c.Value}}
	}
}

func (j *sessionJar) Cookies(*url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.c) > 0 && j.clock().Sub(j.at) >= cookieMaxAge {
		j.c = nil // about to expire on the switch: log in again instead of a 401
	}
	return j.c
}

func (j *sessionJar) has() bool { return len(j.Cookies(nil)) > 0 }

// age is how old the current session cookie is (0 without one).
func (j *sessionJar) age() time.Duration {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.c) == 0 {
		return 0
	}
	return j.clock().Sub(j.at)
}

func (j *sessionJar) reset() {
	j.mu.Lock()
	j.c = nil
	j.mu.Unlock()
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	pw, err := src.Password()
	if err != nil {
		return nil, err
	}
	c := &Client{src: src, pw: pw, jar: &sessionJar{}}
	rebuilt(src.Name) // set up again (new URL, user or a saved change): its login is tried at once
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: []string{"/ins"}, // NX-API takes show commands as POST; Show checks each one
		Auth: func(r *http.Request) {
			if !c.jar.has() { // with a session cookie the switch skips AAA
				r.SetBasicAuth(src.Username, c.password()) // read now: a rotated Secret applies at once
				c.countLogin()
			}
		},
		Jar:       c.jar,
		Transport: transport,
		// NX-API sends nothing until the switch has built the whole answer.
		// "show interface transceiver details" (every SFP read over I2C) and
		// "show zoneset active" on a large fabric take well over the 30 s
		// default on real MDS, so a shorter wait failed them every time.
		ResponseHeaderTimeout: answerWait(src),
		NoTimeoutRetry:        true,
		// Once NX-API starts answering it has the whole answer: a minute
		// without a byte is a stalled connection, not a slow switch.
		BodyIdleTimeout: bodyIdle,
		// A refused command comes back as HTTP 400/500 with every
		// command's output in the body: keep it to read the others.
		ErrorBodyLimit: 4 << 20,
		// One reply is at most 10 MB on NX-API; anything past the chunk cap
		// is not held whole in memory.
		RawBodyLimit: int64(maxChunkedBytes),
		// That answer is final: sent again it is refused again.
		Final: func(_ int, body []byte) bool { return hasOutputs(body) },
	})
	return c, err
}

// bodyIdle: how long an answer may send nothing once it has started.
var bodyIdle = 60 * time.Second

// SlowAnswer is how long an NX-API call may take to start answering,
// unless the source sets mds.answer_timeout.
var SlowAnswer = 150 * time.Second

func answerWait(src config.Source) time.Duration {
	if d := src.MDS.AnswerTimeout.Duration; d > 0 {
		return d
	}
	return SlowAnswer
}

// isTimeout: the switch did not start answering in time (a slow switch, or
// a joined call whose commands together take too long).
func isTimeout(err error) bool {
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		return false
	}
	// No connection (dial) and no TLS handshake are not a slow switch: it
	// was never reached. Treated as slow, a dead switch (firewall, ACL,
	// NX-API in another VRF) got every command of the call asked alone,
	// each waiting out the connect timeout.
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op == "dial" || strings.Contains(err.Error(), "TLS handshake timeout") {
		return false
	}
	return true
}

type insRequest struct {
	API insAPI `json:"ins_api"`
}

type insAPI struct {
	Version      string `json:"version"`
	Type         string `json:"type"`
	Chunk        string `json:"chunk"`
	SID          string `json:"sid"`
	Input        string `json:"input"`
	OutputFormat string `json:"output_format"`
}

// Output is the answer to one command of a Show call.
type Output struct {
	Cmd  string
	Body any   // decoded JSON body; nil when the command printed nothing
	Err  error // the switch refused this command (others may still have worked)
	// At is when the switch's answer arrived. NX-API counters carry no
	// sample time, so rates are computed against this, not the cycle's tick
	// (a retry or a slow-down pause would otherwise skew one rate by up to 20%).
	At time.Time
}

// Show runs read-only show commands in one NX-API call and returns one Output
// per command, in order. A refused command does not fail the others.
func (c *Client) Show(ctx context.Context, cmds ...string) ([]Output, error) {
	return c.run(ctx, "cli_show", "json", cmds)
}

// ShowText runs show commands as cli_show_ascii and returns each command's
// printed text in Output.Body (a string). "show analytics query" prints
// JSON as text, which cli_show does not wrap.
func (c *Client) ShowText(ctx context.Context, cmds ...string) ([]Output, error) {
	return c.run(ctx, "cli_show_ascii", "json", cmds)
}

func (c *Client) run(ctx context.Context, typ, format string, cmds []string) ([]Output, error) {
	if len(cmds) < 2 {
		return c.runJoined(ctx, typ, format, cmds)
	}
	trial := c.slow.Load() && c.slowAt.Load() != 0 && c.clock().Sub(time.Unix(0, c.slowAt.Load())) >= slowRetry && c.slowTrial.CompareAndSwap(false, true)
	if trial {
		slog.Info("NX-API slow switch: trying one joined call again after a clean day of one command per call", "switch", c.src.Name, "commands", len(cmds))
	}
	if !c.slow.Load() || trial {
		outs, err := c.runJoined(ctx, typ, format, cmds)
		if trial {
			c.slowTrial.Store(false)
			if err == nil {
				c.slow.Store(false)
				slog.Info("NX-API slow switch answers joined calls again: one call per cycle from now on", "switch", c.src.Name)
			} else if isTimeout(err) {
				c.slowAt.Store(c.clock().UnixNano()) // another day of split calls
			}
		}
		if err == nil {
			// A command NX-API skipped because an earlier one failed is
			// asked alone, instead of being taken as refused.
			for i := range outs {
				if errors.Is(outs[i].Err, errNotRun) && ctx.Err() == nil {
					if o, err := c.runJoined(ctx, typ, format, []string{outs[i].Cmd}); err == nil {
						outs[i] = o[0]
					}
				}
			}
		}
		if err == nil || !isTimeout(err) || ctx.Err() != nil {
			return outs, err
		}
		// "timeout awaiting response headers": the switch builds every
		// output of a joined call before it answers. From now on this
		// switch gets one command per call; after slowRetry with no single
		// command timing out, one joined call is tried again (a busy CPU
		// from a fabric event passes; a restart is not needed).
		if !trial {
			slog.Info("NX-API joined call timed out, one command per call from now on", "switch", c.src.Name, "commands", len(cmds), "err", err)
		}
		c.slowAt.Store(c.clock().UnixNano())
		c.slow.Store(true)
	}
	res := make([]Output, 0, len(cmds))
	for _, cmd := range cmds {
		o, err := c.runJoined(ctx, typ, format, []string{cmd})
		if err != nil && isTimeout(err) {
			c.slowAt.Store(c.clock().UnixNano()) // not clean: the day starts again
		}
		switch {
		case err == nil:
			res = append(res, o[0])
		case isTimeout(err) && ctx.Err() == nil, errors.Is(err, errTooLarge), errors.Is(err, errOutputCount):
			res = append(res, Output{Cmd: cmd, Err: err}) // this command alone; the others still count
		default:
			return nil, err
		}
	}
	return res, nil
}

// slowRetry: a slow switch is asked one joined call again after this long
// without a single-command timeout (a joined call is 1 call per cycle
// instead of ~12; a failed trial costs at most one answer_timeout).
var slowRetry = 24 * time.Hour

func (c *Client) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Slow reports whether a joined call timed out on this switch.
func (c *Client) Slow() bool { return c.slow.Load() }

func (c *Client) runJoined(ctx context.Context, typ, format string, cmds []string) ([]Output, error) {
	for _, cmd := range cmds {
		if !config.SafeShow(cmd) {
			return nil, fmt.Errorf("mds: %q: %w", cmd, httpx.ErrNotReadOnly)
		}
	}
	if len(cmds) > maxCommands {
		return nil, fmt.Errorf("mds: %d commands in one call, NX-API takes %d", len(cmds), maxCommands)
	}
	req := insRequest{insAPI{Version: "1.0", Type: typ, Chunk: "0", SID: "1", Input: strings.Join(cmds, " ;"), OutputFormat: format}}
	var tree map[string]any
	var repaired bool
	var err error
	for try := 0; ; try++ {
		var raw []byte
		raw, err = c.post(ctx, req)
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Body != "" && (se.Code == http.StatusBadRequest || se.Code >= 500) {
			// NX-API answers a refused command with an error status and
			// every command's output in the body: read them all.
			if hasOutputs([]byte(se.Body)) {
				raw, err = []byte(se.Body), nil
			}
		}
		if err != nil {
			if tooLarge(err) {
				err = fmt.Errorf("%w: %w", errTooLarge, err)
				return nil, err
			}
			return nil, c.explain(err, cmds)
		}
		tree, repaired, err = decodeRepair(raw)
		if err == nil {
			break
		}
		if h := strings.ToLower(head(raw)); strings.HasPrefix(h, "<html") || strings.HasPrefix(h, "<!doctype") {
			// A login portal, a proxy or a web UI answers, not NX-API.
			return nil, c.explain(fmt.Errorf("answer is an HTML page, not NX-API (%q): %w", shortBody(string(raw)), errNotNXAPI), cmds)
		}
		if !cutJSON(err) {
			return nil, c.explain(fmt.Errorf("answer is not NX-API JSON or XML (%d bytes, starts %q): %w", len(raw), head(raw), err), cmds)
		}
		if try > 0 || ctx.Err() != nil {
			return nil, c.explain(fmt.Errorf("%w after %d bytes: %w", errCutAnswer, len(raw), err), cmds)
		}
		// The JSON ends early: the switch closed the connection mid-answer
		// with no length to check. A show command is safe to ask again.
		slog.Info("NX-API answer cut short, asking once more", "switch", c.src.Name, "bytes", len(raw), "err", err)
		if serr := sleepCtx(ctx, cutRetryWait); serr != nil {
			return nil, serr
		}
	}
	at := time.Now()
	if repaired && !c.repairedSaid.Swap(true) {
		// Not an error: the answer was read. Said once per switch, for the Sources page.
		sources.Problem(config.TypeMDS, c.src.Name, "json_repaired", "NX-API answered JSON with unescaped text (a port description?); SANset repaired it and read it")
	}
	outs, topCode, topMsg := insOutputs(tree)
	if len(outs) == 0 && (topCode != "" || topMsg != "") && topCode != "200" {
		// The whole request was refused (no outputs): splitting it would
		// only send the same refusal once per command.
		return nil, c.explain(fmt.Errorf("%w: %s %s", errRequestRefused, topCode, topMsg), cmds)
	}
	if len(outs) != len(cmds) {
		return nil, fmt.Errorf("mds: asked %d commands, got %d outputs: %w", len(cmds), len(outs), errOutputCount)
	}
	res := make([]Output, len(cmds))
	for i, x := range outs {
		o, _ := x.(map[string]any)
		res[i].Cmd, res[i].At = cmds[i], at
		if code := str(o["code"]); code != "200" {
			res[i].Err = fmt.Errorf("mds: %q: %s %s %s", cmds[i], code, str(o["msg"]), strings.TrimSpace(str(o["clierror"])))
			switch m := strings.ToLower(str(o["msg"]) + " " + str(o["clierror"])); {
			case notRun(code, str(o["msg"])):
				res[i].Err = fmt.Errorf("%w: %w", errNotRun, res[i].Err)
			case code == "413" || code == "501" && strings.Contains(m, "large"):
				res[i].Err = fmt.Errorf("%w: %w", errTooLarge, res[i].Err)
			case code == "501" || strings.Contains(m, "structured output") || strings.Contains(m, "json not supported"):
				// "Structured output unsupported": this release prints the
				// command only as text; chunk mode would not help.
				res[i].Err = fmt.Errorf("%w: %w", errNoJSON, res[i].Err)
			}
			continue
		}
		// An empty result is "" rather than {}.
		switch b := o["body"].(type) {
		case map[string]any:
			res[i].Body = b
		case string:
			if typ == "cli_show_ascii" {
				res[i].Body = b
			}
		}
	}
	return res, nil
}

// post sends one NX-API request and returns the raw answer. It keeps the
// session: a 401 with a session cookie means the session ended (NX-OS ends
// it 600 s after login), so it logs in once and sends again; a 401 to a
// login is a refused password, and that password is not sent to this
// switch again for loginHold (nor to any switch once two refused it), so
// a wrong password cannot lock the account. A connection cut mid-answer
// is asked once more (show commands are safe to repeat).
func (c *Client) post(ctx context.Context, req insRequest) ([]byte, error) {
	for try := 0; ; try++ {
		hadCookie := c.jar.has()
		pw := ""
		if !hadCookie {
			pw = c.password()
			retry := takeRetry(c.src.Name) // first login after New: sent even under a hold
			if until, held := loginHeld(c.src.Name, c.src.Username, pw, time.Now()); held && !retry {
				return nil, heldError(c.src.Name, c.src.Username, pw, until)
			}
		}
		var raw []byte
		err := c.http.PostJSON(ctx, "/ins", req, &raw)
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == http.StatusUnauthorized {
			if hadCookie && try == 0 {
				c.jar.reset() // the session ended: log in again
				continue
			}
			if !hadCookie {
				noteLoginRefused(c.src.Name, c.src.Username, pw, time.Now())
			}
			return nil, err
		}
		if err != nil && isCut(err) && !isTimeout(err) && try == 0 && ctx.Err() == nil {
			slog.Info("NX-API connection broke mid-answer, asking once more", "switch", c.src.Name, "err", err)
			if serr := sleepCtx(ctx, cutRetryWait); serr != nil {
				return nil, err
			}
			continue
		}
		if err == nil && !hadCookie {
			noteLoginOK(c.src.Name, c.src.Username, pw)
			if !c.jar.has() {
				c.noteNoCookie()
			}
		}
		return raw, err
	}
}

// errNotNXAPI: something other than NX-API answered at the URL.
var errNotNXAPI = errors.New("not NX-API")

// hasOutputs: body is an NX-API answer with per-command outputs.
func hasOutputs(body []byte) bool {
	t, _, err := decodeRepair(body)
	if err != nil {
		return false
	}
	outs, _, _ := insOutputs(t)
	return len(outs) > 0
}

// head is the start of an answer, for an error message.
func head(b []byte) string {
	b = bytes.TrimSpace(b)
	if len(b) > 60 {
		b = b[:60]
	}
	return string(b)
}

// errNoJSON: the release has no structured (JSON/XML) output for a command;
// cli_show_ascii still prints it.
var errNoJSON = errors.New("no JSON output for this command on this release")

// errOutputCount: the switch answered a joined call with fewer outputs than
// commands (some releases stop at a command they do not know).
var errOutputCount = errors.New("output count mismatch")

// errTooLarge: the answer passed what NX-API sends in one piece (10 MB of
// XML; 413 "Response size too large", or 501 "JSON not supported due to
// large amount of output"). One command alone can still be read in chunk mode.
var errTooLarge = errors.New("answer too large for one NX-API reply")

func tooLarge(err error) bool {
	if errors.Is(err, httpx.ErrBodyTooLarge) {
		return true // past RawBodyLimit: chunk mode reads it in pieces, capped
	}
	var se *httpx.StatusError
	if !errors.As(err, &se) {
		return false
	}
	if se.Code == http.StatusRequestEntityTooLarge {
		return true
	}
	b := strings.ToLower(se.Body)
	return se.Code == http.StatusNotImplemented && (strings.Contains(b, "large") || strings.Contains(b, "json not supported"))
}

// ShowChunked runs ONE show command in NX-API chunk mode: the switch keeps
// the output and hands it out in pieces (XML only, at most 10 MB each, 200 MB
// in all), each asked with the sid of the previous answer until the sid is
// "eoc". Used only for a command whose answer is too large for one reply
// (on a large fabric, "show zoneset active"). A read that stops half-way
// sends sid "clear" so the switch drops the session (it keeps at most two).
func (c *Client) ShowChunked(ctx context.Context, cmd string) (Output, error) {
	if !config.SafeShow(cmd) {
		return Output{}, fmt.Errorf("mds: %q: %w", cmd, httpx.ErrNotReadOnly)
	}
	if c.jar.age() > time.Minute {
		// A chunked read takes many calls; NX-OS ends the session 600 s
		// after login whatever is under way. Start it on a fresh session.
		c.jar.reset()
	}
	var text bytes.Buffer // bytes, not a string: decoded below without another copy
	sid := "1"
	done := false
	defer func() {
		if !done && sid != "1" && sid != "eoc" {
			clear := insRequest{insAPI{Version: "1.0", Type: "cli_show", Chunk: "1", SID: "clear", Input: cmd, OutputFormat: "xml"}}
			var raw []byte
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = c.http.PostJSON(cctx, "/ins", clear, &raw)
			cancel()
		}
	}()
	for n := 0; ; n++ {
		if n >= maxChunks || text.Len() > maxChunkedBytes {
			slog.Warn("NX-API chunked answer too large, read stopped", "switch", c.src.Name, "cmd", cmd, "pieces", n, "bytes", text.Len(), "cap_mb", maxChunkedBytes>>20)
			return Output{}, fmt.Errorf("mds: %q: chunked answer over %d pieces or %d MB after %d pieces (%d MB): read stopped so the collector keeps its memory; %w",
				cmd, maxChunks, maxChunkedBytes>>20, n, text.Len()>>20, errChunkCap)
		}
		req := insRequest{insAPI{Version: "1.0", Type: "cli_show", Chunk: "1", SID: sid, Input: cmd, OutputFormat: "xml"}}
		raw, err := c.post(ctx, req)
		if err != nil && n > 0 && ctx.Err() == nil && !errors.Is(err, errLoginHeld) {
			// One piece lost (a slow answer, a cut connection): ask it once more.
			raw, err = c.post(ctx, req)
		}
		if err != nil {
			return Output{}, fmt.Errorf("mds: %q chunk %d: %w", cmd, n+1, c.explain(err, []string{cmd}))
		}
		piece, next, err := decodeChunk(raw)
		if err != nil {
			return Output{}, fmt.Errorf("mds: %q chunk %d: %w", cmd, n+1, err)
		}
		text.WriteString(piece)
		piece = ""
		if next == "" || next == "eoc" {
			break
		}
		sid = next
	}
	done = true
	o := Output{Cmd: cmd, At: time.Now()}
	t := bytes.TrimSpace(text.Bytes())
	if len(t) == 0 {
		return o, nil
	}
	tree, err := decodeAnswer(t)
	if err != nil {
		return Output{}, fmt.Errorf("mds: %q: chunked answer: %w", cmd, err)
	}
	o.Body = tree
	return o, nil
}

// maxChunkedBytes caps one chunked answer held in memory. The decoded tree
// is several times the text, and 12 switches share a 12 GB node with the
// API and k3s: 256 MB per answer could exhaust it. A real FLOGI or active
// zoneset on a large fabric is a few MB (round 1, a1). The same cap holds a
// single (unchunked) NX-API reply (httpx RawBodyLimit).
var maxChunkedBytes = 64 << 20

const maxChunks = 1000

// errChunkCap: a chunked answer passed maxChunkedBytes.
var errChunkCap = errors.New("answer larger than SANset holds in memory (mds chunk cap)")

// decodeChunk reads one chunk-mode answer: the piece of output in its body
// (escaped XML text, or plain text when the switch chunks JSON) and the sid
// to ask for the next piece ("eoc" on the last one).
func decodeChunk(raw []byte) (piece, sid string, err error) {
	t := bytes.TrimSpace(raw)
	type output struct {
		Body struct {
			Inner string `xml:",innerxml"`
		} `xml:"body"`
		Code     string `xml:"code"`
		Msg      string `xml:"msg"`
		CLIError string `xml:"clierror"`
	}
	var outs []output
	if len(t) > 0 && t[0] == '{' {
		var j struct {
			API struct {
				SID     string `json:"sid"`
				Outputs struct {
					Output json.RawMessage `json:"output"`
				} `json:"outputs"`
			} `json:"ins_api"`
		}
		if err := json.Unmarshal(t, &j); err != nil {
			return "", "", err
		}
		type jout struct {
			Body                any
			Code, Msg, CLIError string
		}
		var list []jout
		if err := json.Unmarshal(j.API.Outputs.Output, &list); err != nil {
			var one jout
			if err := json.Unmarshal(j.API.Outputs.Output, &one); err != nil {
				return "", "", err
			}
			list = []jout{one}
		}
		if len(list) != 1 {
			return "", "", fmt.Errorf("%d outputs in a chunk: %w", len(list), errOutputCount)
		}
		o := list[0]
		if o.Code != "200" {
			return "", "", fmt.Errorf("%s %s %s", o.Code, o.Msg, o.CLIError)
		}
		switch b := o.Body.(type) {
		case string:
			return b, strings.TrimSpace(j.API.SID), nil
		case nil:
			return "", strings.TrimSpace(j.API.SID), nil
		default: // a whole object in one piece
			bb, _ := json.Marshal(b)
			return string(bb), strings.TrimSpace(j.API.SID), nil
		}
	}
	var x struct {
		SID     string `xml:"sid"`
		Outputs struct {
			Output []output `xml:"output"`
		} `xml:"outputs"`
	}
	dec := xml.NewDecoder(bytes.NewReader(t))
	dec.CharsetReader = charsetReader
	if err := dec.Decode(&x); err != nil {
		return "", "", err
	}
	outs = x.Outputs.Output
	if len(outs) != 1 {
		return "", "", fmt.Errorf("%d outputs in a chunk: %w", len(outs), errOutputCount)
	}
	o := outs[0]
	if c := strings.TrimSpace(o.Code); c != "200" {
		return "", "", fmt.Errorf("%s %s %s", c, strings.TrimSpace(o.Msg), strings.TrimSpace(o.CLIError))
	}
	in := o.Body.Inner
	if s := strings.TrimSpace(in); strings.HasPrefix(s, "<") && !strings.HasPrefix(s, "<![CDATA[") {
		return in, strings.TrimSpace(x.SID), nil // elements as they are, not escaped
	}
	// Escaped text (or CDATA): read it as character data.
	var cd struct {
		Text string `xml:",chardata"`
	}
	if err := xml.Unmarshal([]byte("<b>"+in+"</b>"), &cd); err != nil {
		return "", "", err
	}
	return cd.Text, strings.TrimSpace(x.SID), nil
}

// charsetReader lets the XML decoder read documents that declare
// ISO-8859-1 or US-ASCII (NX-OS's own XML header does) as well as UTF-8.
func charsetReader(label string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "us-ascii", "ascii":
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		rs := make([]rune, len(b))
		for i, c := range b {
			rs[i] = rune(c)
		}
		return strings.NewReader(string(rs)), nil
	case "utf-8", "utf8":
		return r, nil
	}
	return nil, fmt.Errorf("charset %q not supported", label)
}

// maxCommands is NX-API's limit of show commands per request.
const maxCommands = 10

// decodeAnswer reads an NX-API answer as JSON, or as XML when the switch
// switched format because the output passed 1 MB.
func decodeAnswer(raw []byte) (map[string]any, error) {
	m, _, err := decodeRepair(raw)
	return m, err
}

// decodeRepair is decodeAnswer that also says whether the JSON had to be
// repaired (repairJSON) to be read.
func decodeRepair(raw []byte) (map[string]any, bool, error) {
	t := bytes.TrimSpace(raw)
	if len(t) > 0 && t[0] == '<' {
		m, err := xmlTree(bytes.NewReader(t))
		return m, false, err
	}
	var m map[string]any
	err := json.Unmarshal(t, &m)
	if err != nil {
		// NX-OS copies free text (port and zone descriptions, banners) into
		// JSON strings without escaping it: a tab or a "C:\data" in one port
		// description made the whole answer, every port's counters with it,
		// unreadable. Repaired, the rest of the answer still counts.
		if fixed, changed := repairJSON(t); changed {
			m = nil
			if err2 := json.Unmarshal(fixed, &m); err2 == nil {
				repairedAnswers.Add(1)
				return m, true, nil
			}
		}
	}
	return m, false, err
}

// repairedAnswers counts NX-API answers read only after repairJSON (for probe).
var repairedAnswers atomic.Int64

// RepairedAnswers is how many NX-API answers needed repairJSON so far.
func RepairedAnswers() int64 { return repairedAnswers.Load() }

// repairJSON escapes, inside JSON strings, raw control characters and
// backslashes that start no valid escape. changed false: nothing to fix.
func repairJSON(b []byte) ([]byte, bool) {
	out := make([]byte, 0, len(b)+64)
	in, changed := false, false
	isHex := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !in {
			if c == '"' {
				in = true
			}
			out = append(out, c)
			continue
		}
		switch {
		case c == '"':
			in = false
			out = append(out, c)
		case c == '\\':
			valid := i+1 < len(b) && strings.IndexByte(`"\\/bfnrt`, b[i+1]) >= 0
			if i+5 < len(b) && b[i+1] == 'u' && isHex(b[i+2]) && isHex(b[i+3]) && isHex(b[i+4]) && isHex(b[i+5]) {
				valid = true
			}
			if valid {
				out = append(out, c, b[i+1])
				i++
			} else {
				out, changed = append(out, '\\', '\\'), true
			}
		case c < 0x20:
			out, changed = append(out, fmt.Sprintf(`\u%04x`, c)...), true
		default:
			out = append(out, c)
		}
	}
	return out, changed
}

// xmlTree turns XML into the shape NX-API's JSON has: an element with
// children is an object, a leaf is its text, and a repeated element is an
// array. Namespaces are dropped (NX-OS prefixes body elements with nf:).
func xmlTree(r io.Reader) (map[string]any, error) {
	dec := xml.NewDecoder(r)
	dec.CharsetReader = charsetReader
	type frame struct {
		name string
		kids map[string]any
		text strings.Builder
	}
	root := &frame{kids: map[string]any{}}
	stack := []*frame{root}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, &frame{name: t.Name.Local, kids: map[string]any{}})
		case xml.CharData:
			stack[len(stack)-1].text.Write(t)
		case xml.EndElement:
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			var v any = f.kids
			if len(f.kids) == 0 {
				v = strings.TrimSpace(f.text.String())
			}
			parent := stack[len(stack)-1].kids
			switch prev := parent[f.name].(type) {
			case nil:
				parent[f.name] = v
			case []any:
				parent[f.name] = append(prev, v)
			default:
				parent[f.name] = []any{prev, v}
			}
		}
	}
	if len(root.kids) == 1 {
		for _, v := range root.kids {
			if m, ok := v.(map[string]any); ok {
				return m, nil
			}
		}
	}
	return root.kids, nil
}

// Stats exposes the client's call and byte counters.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }

// password reads the source's password now (a rotated Secret is used at
// once); while the file cannot be read, the last one read is used.
func (c *Client) password() string {
	if pw, err := c.src.Password(); err == nil {
		return pw
	}
	return c.pw
}

// Host is the address SANset polls the switch at (host of the source URL, no port).
func (c *Client) Host() string {
	u, err := url.Parse(c.src.URL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
