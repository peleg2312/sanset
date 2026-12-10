// Package ai connects SANset's in-app assistant to the site's Claude model
// gateway (the one the storage team's Claude Code brain already uses). Only
// `sanset api` imports it; the browser demo runs without a model.
//
// Nothing here can change anything: the model is offered SANset's read-only
// tools (api.Tools) and nothing else, and every call goes through RunTool.
package ai

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/config"
)

// maxSteps bounds one answer's tool rounds.
const maxSteps = 10

// Claude is an api.ModelClient over the Messages API.
type Claude struct {
	client anthropic.Client
	model  string
}

// New builds the client from api.ai. The key is read from its file at start;
// a rotated key needs a pod restart (the Secret mount changes, Helm rolls).
// No key_file: requests carry no key header, for gateways that need none.
func New(c config.AI) (*Claude, error) {
	if c.BaseURL == "" {
		return nil, errors.New("api.ai.base_url is required")
	}
	// A scheme-less value ("gateway.corp.local") would otherwise be resolved
	// by the SDK against its own default host: the public Anthropic API.
	if u, err := url.Parse(c.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("api.ai.base_url must be a full URL such as https://ai-gateway.corp.local")
	}
	opts := []option.RequestOption{
		// Only api.ai decides where requests go and with which key: no
		// ANTHROPIC_* environment variable or profile on the pod is used.
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(strings.TrimRight(c.BaseURL, "/")),
		option.WithMaxRetries(2),
	}
	if c.KeyFile != "" {
		b, err := os.ReadFile(c.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("api.ai.key_file: %w", err)
		}
		key := strings.TrimSpace(string(b))
		if c.KeyHeader == "bearer" {
			opts = append(opts, option.WithAuthToken(key)) // Authorization: Bearer
		} else {
			// The x-api-key header, as Claude Code sends ANTHROPIC_API_KEY
			// (this SDK's WithAPIKey sends a bearer token instead).
			opts = append(opts, option.WithHeader("x-api-key", key))
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // air-gapped: never through an environment proxy
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("api.ai.ca_file: %w", err)
		}
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("api.ai.ca_file: no certificate found")
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	if c.InsecureSkipVerify {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.InsecureSkipVerify = true
	}
	opts = append(opts, option.WithHTTPClient(&http.Client{Transport: tr, Timeout: 3 * time.Minute}))
	model := c.Model
	if model == "" {
		model = "claude-opus-5-5"
	}
	return &Claude{client: anthropic.NewClient(opts...), model: model}, nil
}

// Name is the model shown under each answer.
func (c *Claude) Name() string { return c.model }

// Extract forces one call of tool and returns its arguments.
func (c *Claude) Extract(ctx context.Context, system, prompt string, tool api.Tool) (map[string]any, error) {
	props := tool.Schema["properties"]
	req, _ := tool.Schema["required"].([]string)
	tp := anthropic.ToolParam{Name: tool.Name, Description: anthropic.String(tool.Description),
		InputSchema: anthropic.ToolInputSchemaParam{Properties: props, Required: req}}
	resp, err := c.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:        anthropic.Model(c.model),
		MaxTokens:    16000,
		System:       []anthropic.TextBlockParam{{Text: system}},
		Tools:        []anthropic.ToolUnionParam{{OfTool: &tp}},
		ToolChoice:   anthropic.ToolChoiceUnionParam{OfTool: &anthropic.ToolChoiceToolParam{Name: tool.Name}},
		OutputConfig: anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffortLow},
		Messages:     []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(prompt))},
	})
	if err != nil {
		return nil, describe(err)
	}
	addUsage(ctx, resp)
	if resp.StopReason == anthropic.StopReasonMaxTokens {
		return nil, errors.New("the plan is too long for one answer; split it")
	}
	for _, block := range resp.Content {
		if tu, ok := block.AsAny().(anthropic.ToolUseBlock); ok && tu.Name == tool.Name {
			var out map[string]any
			if err := json.Unmarshal([]byte(tu.JSON.Input.Raw()), &out); err != nil {
				return nil, fmt.Errorf("model answer is not valid JSON: %w", err)
			}
			return out, nil
		}
	}
	return nil, errors.New("the model gave no steps")
}

// Agent runs the tool loop: ask, run the tools the model asks for (all
// results of one turn in one message), repeat until it answers.
func (c *Claude) Agent(ctx context.Context, system string, turns []api.ChatTurn, tools []api.Tool, run api.ToolRunner) (string, []api.Step, error) {
	defs := make([]anthropic.ToolUnionParam, 0, len(tools))
	for _, t := range tools {
		props, _ := t.Schema["properties"]
		req, _ := t.Schema["required"].([]string)
		tp := anthropic.ToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: props, Required: req},
		}
		defs = append(defs, anthropic.ToolUnionParam{OfTool: &tp})
	}
	// Tools and the system prompt never change: cache them across questions.
	sys := []anthropic.TextBlockParam{{Text: system, CacheControl: anthropic.NewCacheControlEphemeralParam()}}
	var msgs []anthropic.MessageParam
	for _, t := range turns {
		if t.Role == "assistant" {
			msgs = append(msgs, anthropic.NewAssistantMessage(anthropic.NewTextBlock(t.Text)))
		} else {
			msgs = append(msgs, anthropic.NewUserMessage(anthropic.NewTextBlock(t.Text)))
		}
	}
	var steps []api.Step
	for round := 0; ; round++ {
		params := anthropic.MessageNewParams{
			Model:        anthropic.Model(c.model),
			MaxTokens:    16000,
			System:       sys,
			Tools:        defs,
			OutputConfig: anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffortMedium},
			Messages:     msgs,
		}
		if round >= maxSteps {
			// Out of tool rounds: answer with what it has.
			params.ToolChoice = anthropic.ToolChoiceUnionParam{OfNone: &anthropic.ToolChoiceNoneParam{}}
		}
		resp, err := c.client.Messages.New(ctx, params)
		if err != nil {
			return "", steps, describe(err)
		}
		addUsage(ctx, resp)
		switch resp.StopReason {
		case anthropic.StopReasonRefusal:
			return "", steps, errors.New("the model declined to answer")
		case anthropic.StopReasonToolUse:
		default:
			return text(resp), steps, nil
		}
		msgs = append(msgs, resp.ToParam())
		var results []anthropic.ContentBlockParamUnion
		for _, block := range resp.Content {
			tu, ok := block.AsAny().(anthropic.ToolUseBlock)
			if !ok {
				continue
			}
			var in map[string]any
			if err := json.Unmarshal([]byte(tu.JSON.Input.Raw()), &in); err != nil {
				results = append(results, anthropic.NewToolResultBlock(tu.ID, "arguments are not valid JSON: "+err.Error(), true))
				continue
			}
			t0 := time.Now()
			out, isErr := run(ctx, tu.Name, in)
			steps = append(steps, api.Step{Tool: tu.Name, Args: in, Ms: time.Since(t0).Milliseconds(), Error: isErr})
			results = append(results, anthropic.NewToolResultBlock(tu.ID, out, isErr))
		}
		msgs = append(msgs, anthropic.NewUserMessage(results...))
	}
}

// addUsage counts the call's tokens for SANset's AI audit (cache reads and
// writes are input too).
func addUsage(ctx context.Context, m *anthropic.Message) {
	u := m.Usage
	api.AddUsage(ctx, u.InputTokens+u.CacheReadInputTokens+u.CacheCreationInputTokens, u.OutputTokens)
}

func text(m *anthropic.Message) string {
	var b strings.Builder
	for _, block := range m.Content {
		if t, ok := block.AsAny().(anthropic.TextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// describe turns an API error into one line for the UI and the log.
func describe(err error) error {
	var apierr *anthropic.Error
	if errors.As(err, &apierr) {
		switch apierr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("the gateway refused the key (HTTP %d)", apierr.StatusCode)
		case http.StatusNotFound:
			return fmt.Errorf("the gateway has no such model or path (HTTP 404): check api.ai.model and base_url")
		case http.StatusTooManyRequests:
			return errors.New("the gateway is rate limiting; try again shortly")
		}
		return fmt.Errorf("gateway error HTTP %d", apierr.StatusCode)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("the model took too long")
	}
	return err
}
