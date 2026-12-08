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
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

// Client talks to one switch.
type Client struct {
	src  config.Source
	http *httpx.Client
	pw   string
	jar  *sessionJar
}

// sessionJar keeps the switch's nxapi_auth cookie.
type sessionJar struct {
	mu sync.Mutex
	c  []*http.Cookie
}

func (j *sessionJar) SetCookies(_ *url.URL, cs []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range cs {
		if c.Name == "nxapi_auth" {
			j.c = []*http.Cookie{c}
		}
	}
}

func (j *sessionJar) Cookies(*url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.c
}

func (j *sessionJar) has() bool { return len(j.Cookies(nil)) > 0 }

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
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:             src.Type, Instance: src.Name,
		Retries:       src.Budget.RetryCount(),
		PostAllowlist: []string{"/ins"}, // NX-API takes show commands as POST; Show checks each one
		Auth: func(r *http.Request) {
			if !c.jar.has() { // with a session cookie the switch skips AAA
				r.SetBasicAuth(src.Username, c.pw)
			}
		},
		Jar:       c.jar,
		Transport: transport,
	})
	return c, err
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
	for _, cmd := range cmds {
		if !config.SafeShow(cmd) {
			return nil, fmt.Errorf("mds: %q: %w", cmd, httpx.ErrNotReadOnly)
		}
	}
	if len(cmds) > maxCommands {
		return nil, fmt.Errorf("mds: %d commands in one call, NX-API takes %d", len(cmds), maxCommands)
	}
	req := insRequest{insAPI{Version: "1.0", Type: typ, Chunk: "0", SID: "1", Input: strings.Join(cmds, " ;"), OutputFormat: format}}
	var raw []byte
	err := c.http.PostJSON(ctx, "/ins", req, &raw)
	var se *httpx.StatusError
	if errors.As(err, &se) && se.Code == http.StatusUnauthorized && c.jar.has() {
		c.jar.reset() // the session cookie expired: log in again
		err = c.http.PostJSON(ctx, "/ins", req, &raw)
	}
	if err != nil {
		return nil, err
	}
	tree, err := decodeAnswer(raw)
	if err != nil {
		return nil, fmt.Errorf("mds: answer: %w", err)
	}
	api, _ := tree["ins_api"].(map[string]any)
	if api == nil {
		api = tree // XML: the root element is ins_api itself
	}
	outsNode, _ := api["outputs"].(map[string]any)
	var outs []any
	switch o := outsNode["output"].(type) {
	case []any:
		outs = o
	case map[string]any:
		outs = []any{o} // one command answers an object, several an array
	}
	if len(outs) != len(cmds) {
		return nil, fmt.Errorf("mds: asked %d commands, got %d outputs: %w", len(cmds), len(outs), errOutputCount)
	}
	res := make([]Output, len(cmds))
	for i, x := range outs {
		o, _ := x.(map[string]any)
		res[i].Cmd = cmds[i]
		if code := str(o["code"]); code != "200" {
			res[i].Err = fmt.Errorf("mds: %q: %s %s %s", cmds[i], code, str(o["msg"]), str(o["clierror"]))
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

// errOutputCount: the switch answered a joined call with fewer outputs than
// commands (some releases stop at a command they do not know).
var errOutputCount = errors.New("output count mismatch")

// maxCommands is NX-API's limit of show commands per request.
const maxCommands = 10

// decodeAnswer reads an NX-API answer as JSON, or as XML when the switch
// switched format because the output passed 1 MB.
func decodeAnswer(raw []byte) (map[string]any, error) {
	t := bytes.TrimSpace(raw)
	if len(t) > 0 && t[0] == '<' {
		return xmlTree(bytes.NewReader(t))
	}
	var m map[string]any
	err := json.Unmarshal(t, &m)
	return m, err
}

// xmlTree turns XML into the shape NX-API's JSON has: an element with
// children is an object, a leaf is its text, and a repeated element is an
// array. Namespaces are dropped (NX-OS prefixes body elements with nf:).
func xmlTree(r io.Reader) (map[string]any, error) {
	dec := xml.NewDecoder(r)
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
