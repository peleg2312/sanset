package upgrade

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAgentConfigUnknownKeys(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		unknown  int
		bad      bool
		port     int
		nodeIPs  int
	}{
		{name: "known", in: "port: 9441\nnode_ip: [10.0.0.1]\n", port: 9441, nodeIPs: 1},
		{name: "typo", in: "port: 9441\nnode_ips: [10.0.0.1]\n", unknown: 1, port: 9441},
		{name: "typo before known", in: "keep_count: 3\nnode_ip: [10.0.0.1, 10.0.0.2]\nport: 9442\n", unknown: 1, port: 9442, nodeIPs: 2},
		{name: "wrong type", in: "port: nine\n", bad: true},
		{name: "empty", in: "", port: 0},
	} {
		var c AgentConfig
		unknown, err := decodeAgentConfig([]byte(tc.in), &c)
		if (err != nil) != tc.bad {
			t.Errorf("%s: err %v", tc.name, err)
			continue
		}
		if tc.bad {
			continue
		}
		if len(unknown) != tc.unknown || c.Port != tc.port || len(c.NodeIPs) != tc.nodeIPs {
			t.Errorf("%s: unknown %v port %d node_ip %v", tc.name, unknown, c.Port, c.NodeIPs)
		}
	}
	// LoadAgentConfig still starts with an unknown key.
	p := filepath.Join(t.TempDir(), "agent.yaml")
	os.WriteFile(p, []byte("release: x\nfuture_key: 1\n"), 0o644)
	c, err := LoadAgentConfig(p)
	if err != nil || c.Release != "x" || c.CollectorLease != "x-collector" {
		t.Fatalf("load: %v %+v", err, c)
	}
}

// Every agent config key is in docs/upgrades.md ("The agent as built").
func TestAgentConfigKeysDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/upgrades.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	rt := reflect.TypeOf(AgentConfig{})
	for i := 0; i < rt.NumField(); i++ {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("yaml"), ",")
		if !strings.Contains(doc, "`"+name+"`") {
			t.Errorf("docs/upgrades.md does not list the agent config key `%s`", name)
		}
	}
}
