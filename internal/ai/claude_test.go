package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/config"
)

// gateway is a recorded-shape stand-in for the site's Messages API gateway:
// the first request gets a tool_use, the second (with the tool_result) the answer.
func gateway(t *testing.T) (*httptest.Server, *[]map[string]any) {
	var mu sync.Mutex
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != "k-123" {
			names := []string{}
			for k := range r.Header {
				names = append(names, k)
			}
			t.Logf("refused path=%s key-ok=%v headers=%v", r.URL.Path, r.Header.Get("X-Api-Key") == "k-123", names)
			http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"no"}}`, 401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var req map[string]any
		json.Unmarshal(b, &req)
		mu.Lock()
		seen = append(seen, req)
		n := len(seen)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		msgs := req["messages"].([]any)
		last := msgs[len(msgs)-1].(map[string]any)
		content, _ := last["content"].([]any)
		hasResult := false
		for _, c := range content {
			if c.(map[string]any)["type"] == "tool_result" {
				hasResult = true
			}
		}
		if _, tools := req["tools"]; tools && !hasResult {
			io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","stop_reason":"tool_use",
				"content":[{"type":"text","text":"Checking."},{"type":"tool_use","id":"tu_1","name":"diagnose_vm","input":{"name":"ora-prod-db71"}}],
				"usage":{"input_tokens":10,"output_tokens":5}}`)
			return
		}
		_ = n
		io.WriteString(w, `{"id":"msg_2","type":"message","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn",
			"content":[{"type":"text","text":"The array front end is saturated."}],"usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestClaudeAgent(t *testing.T) {
	srv, seen := gateway(t)
	key := filepath.Join(t.TempDir(), "key")
	os.WriteFile(key, []byte("k-123\n"), 0o600)
	c, err := New(config.AI{BaseURL: srv.URL, KeyFile: key})
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	run := func(ctx context.Context, name string, a map[string]any) (string, bool) {
		ran = append(ran, name+":"+a["name"].(string))
		return `{"Verdict":{"Case":"pmax-fe-director"}}`, false
	}
	ans, steps, err := c.Agent(context.Background(), "system", []api.ChatTurn{{Role: "user", Text: "why is ora-prod-db71 slow"}}, api.Tools(), run)
	if err != nil || ans != "The array front end is saturated." || len(steps) != 1 || len(ran) != 1 || ran[0] != "diagnose_vm:ora-prod-db71" {
		t.Fatalf("agent: %q %+v %v %v", ans, steps, ran, err)
	}
	// The second request carried the assistant turn and the tool result.
	second := (*seen)[1]
	msgs := second["messages"].([]any)
	if len(msgs) != 3 || !strings.Contains(mustJSON(msgs[2]), `"tool_use_id":"tu_1"`) {
		t.Fatalf("second request: %s", mustJSON(msgs))
	}
	if tools := second["tools"].([]any); len(tools) != len(api.Tools()) {
		t.Fatalf("tools sent: %d", len(tools))
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A gateway that takes no key: requests go with no key header and work,
// over plain http and over https with no CA file (insecure_skip_verify).
func TestClaudeNoKey(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" || r.Header.Get("Authorization") != "" {
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"unexpected key"}}`, 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"m","stop_reason":"end_turn",
			"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	plain := httptest.NewServer(h)
	t.Cleanup(plain.Close)
	tlsSrv := httptest.NewTLSServer(h)
	t.Cleanup(tlsSrv.Close)
	for name, cfg := range map[string]config.AI{
		"http":              {BaseURL: plain.URL},
		"https no CA, skip": {BaseURL: tlsSrv.URL, InsecureSkipVerify: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ans, _, err := c.Agent(context.Background(), "s", []api.ChatTurn{{Role: "user", Text: "hi"}}, nil, nil)
			if err != nil || ans != "ok" {
				t.Fatalf("%q %v", ans, err)
			}
		})
	}
	// https with no CA and no skip: refused (bad certificate), not a crash.
	c, err := New(config.AI{BaseURL: tlsSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Agent(context.Background(), "s", []api.ChatTurn{{Role: "user", Text: "hi"}}, nil, nil); err == nil {
		t.Fatal("unverified certificate accepted")
	}
}

// A base_url without a scheme must be refused, never left to the SDK's
// default (public) host.
func TestClaudeBaseURLValidated(t *testing.T) {
	for _, u := range []string{"gateway.corp.local", "ftp://x", "https://", "://bad", "/just/a/path"} {
		if _, err := New(config.AI{BaseURL: u}); err == nil {
			t.Errorf("base_url %q accepted", u)
		}
	}
	if _, err := New(config.AI{BaseURL: "https://ai-gateway.corp.local/"}); err != nil {
		t.Fatal(err)
	}
}
