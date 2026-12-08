package config

import (
	"strings"
	"testing"
)

func TestUpgradeConfig(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		want    Upgrade
		wantErr string
	}{
		{name: "absent: off, defaults", yaml: "api: {}\n",
			want: Upgrade{AgentPort: 9440, TokenFile: "/etc/sanset/upgrade/token", CAFile: "/etc/sanset/upgrade/ca.crt", HostIPEnv: "HOST_IP"}},
		{name: "set", yaml: "api:\n  upgrade: {enabled: true, agent_port: 9441, token_file: /t, ca_file: /c, status_configmap: sanset-upgrade-status, namespace: ns, host_ip_env: NODE_IP}\n",
			want: Upgrade{Enabled: true, AgentPort: 9441, TokenFile: "/t", CAFile: "/c", StatusConfigMap: "sanset-upgrade-status", Namespace: "ns", HostIPEnv: "NODE_IP"}},
		{name: "chart style", yaml: "api:\n  upgrade:\n    enabled: true\n    status_configmap: sanset-upgrade-status\n",
			want: Upgrade{Enabled: true, AgentPort: 9440, TokenFile: "/etc/sanset/upgrade/token", CAFile: "/etc/sanset/upgrade/ca.crt", StatusConfigMap: "sanset-upgrade-status", HostIPEnv: "HOST_IP"}},
		{name: "unknown key", yaml: "api:\n  upgrade: {enabled: true, agent_url: http://x}\n", wantErr: "field agent_url not found"},
		{name: "bad port", yaml: "api:\n  upgrade: {agent_port: 70000}\n", wantErr: "agent_port"},
		{name: "bad env", yaml: "api:\n  upgrade: {host_ip_env: \"HOST IP\"}\n", wantErr: "host_ip_env"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Parse([]byte(tc.yaml))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.API.Upgrade != tc.want {
				t.Fatalf("got %+v, want %+v", c.API.Upgrade, tc.want)
			}
		})
	}
	t.Setenv("NODE_IP", "10.0.0.7")
	if h := (Upgrade{HostIPEnv: "NODE_IP"}).AgentHost(); h != "10.0.0.7" {
		t.Fatalf("AgentHost %q", h)
	}
}
