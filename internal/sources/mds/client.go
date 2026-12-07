// Package mds reads Cisco MDS 9000 switches through NX-API. It only ever
// sends "cli_show" requests whose commands pass config.SafeShow, so it cannot
// change a switch even if the account could (use a network-operator account).
// Every cycle is one HTTP call per switch: several show commands are joined
// with " ;" in a single ins_api request.
package mds

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
)

// Client talks to one switch.
type Client struct {
	src  config.Source
	http *httpx.Client
	pw   string
}

// New builds a client. transport is nil outside tests.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	pw, err := src.Password()
	if err != nil {
		return nil, err
	}
	c := &Client{src: src, pw: pw}
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		InsecureSkipVerify: src.InsecureSkipVerify,
		Budget:             sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Retries:            src.Budget.Retries,
		PostAllowlist:      []string{"/ins"}, // NX-API takes show commands as POST; Show checks each one
		Auth:               func(r *http.Request) { r.SetBasicAuth(src.Username, c.pw) },
		Transport:          transport,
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

type insOutput struct {
	Body     json.RawMessage `json:"body"`
	Code     string          `json:"code"`
	Input    string          `json:"input"`
	Msg      string          `json:"msg"`
	Clierror string          `json:"clierror"`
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
	for _, cmd := range cmds {
		if !config.SafeShow(cmd) {
			return nil, fmt.Errorf("mds: %q: %w", cmd, httpx.ErrNotReadOnly)
		}
	}
	req := insRequest{insAPI{Version: "1.0", Type: "cli_show", Chunk: "0", SID: "1", Input: strings.Join(cmds, " ;"), OutputFormat: "json"}}
	var resp struct {
		API struct {
			Outputs struct {
				Output json.RawMessage `json:"output"`
			} `json:"outputs"`
		} `json:"ins_api"`
	}
	if err := c.http.PostJSON(ctx, "/ins", req, &resp); err != nil {
		return nil, err
	}
	// One command answers an object, several an array.
	var outs []insOutput
	raw := resp.API.Outputs.Output
	if len(raw) > 0 && raw[0] == '{' {
		var o insOutput
		if err := json.Unmarshal(raw, &o); err != nil {
			return nil, fmt.Errorf("mds: output: %w", err)
		}
		outs = []insOutput{o}
	} else if err := json.Unmarshal(raw, &outs); err != nil {
		return nil, fmt.Errorf("mds: outputs: %w", err)
	}
	if len(outs) != len(cmds) {
		return nil, fmt.Errorf("mds: asked %d commands, got %d outputs", len(cmds), len(outs))
	}
	res := make([]Output, len(cmds))
	for i, o := range outs {
		res[i].Cmd = cmds[i]
		if o.Code != "200" {
			res[i].Err = fmt.Errorf("mds: %q: %s %s %s", cmds[i], o.Code, o.Msg, o.Clierror)
			continue
		}
		// An empty result is "" rather than {}.
		if len(o.Body) > 0 && o.Body[0] == '{' {
			if err := json.Unmarshal(o.Body, &res[i].Body); err != nil {
				res[i].Err = fmt.Errorf("mds: %q body: %w", cmds[i], err)
			}
		}
	}
	return res, nil
}

// Stats exposes the client's call and byte counters.
func (c *Client) Stats() httpx.Stats { return c.http.Stats() }
