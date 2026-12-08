// Package bundle holds tests for the air-gap bundle scripts.
package bundle

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// k3s_config_add must put each line on its own line, also after a
// config.yaml written by hand without a final newline.
func TestK3sConfigAdd(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	tests := []struct {
		name, before, want string
		missing            bool
	}{
		{"no file", "", "selinux: true\n", true},
		{"empty file", "", "selinux: true\n", false},
		{"ends with newline", "etcd-snapshot-retention: 28\n", "etcd-snapshot-retention: 28\nselinux: true\n", false},
		{"no final newline", "etcd-snapshot-retention: 28", "etcd-snapshot-retention: 28\nselinux: true\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "rancher", "k3s", "config.yaml")
			if !tc.missing {
				if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(tc.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// Load only the function from install.sh, then call it.
			script := `eval "$(sed -n '/^k3s_config_add() {/,/^}/p' install.sh)" && k3s_config_add "selinux: true" "$1"`
			out, err := exec.Command("bash", "-c", script, "bash", f).CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("config.yaml = %q, want %q", got, tc.want)
			}
		})
	}
}

// loadFuncs is a bash prelude that defines the named install.sh functions.
func loadFuncs(names ...string) string {
	s := ""
	for _, n := range names {
		s += `eval "$(sed -n '/^` + n + `() {/,/^}/p' install.sh)" && `
	}
	return s
}

func bashOut(t *testing.T, env []string, script string, args ...string) string {
	t.Helper()
	cmd := exec.Command("bash", append([]string{"-c", "set -euo pipefail; " + script, "bash"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func TestK3sClusterCIDR(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	tests := []struct {
		name, config, want string
		missing            bool
	}{
		{"no file", "", "10.42.0.0/16\n", true},
		{"not set", "selinux: true\n", "10.42.0.0/16\n", false},
		{"plain", "selinux: true\ncluster-cidr: 10.60.0.0/16\n", "10.60.0.0/16\n", false},
		{"quoted dual stack", "cluster-cidr: \"10.60.0.0/16,fd42::/56\"\nnode-ip: 1.2.3.4\n", "10.60.0.0/16\nfd42::/56\n", false},
		{"list", "cluster-cidr:\n  - 10.70.0.0/16\n  - fd70::/56\nselinux: true\n", "10.70.0.0/16\nfd70::/56\n", false},
		{"no final newline", "cluster-cidr: '10.80.0.0/16'", "10.80.0.0/16\n", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "config.yaml")
			if !tc.missing {
				os.WriteFile(f, []byte(tc.config), 0o644)
			}
			if got := bashOut(t, []string{"K3S_CONFIG=" + f}, loadFuncs("k3s_cidr", "k3s_cluster_cidr")+`k3s_cluster_cidr`); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAgentRichRules(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	got := bashOut(t, nil, loadFuncs("agent_rich_rules")+`agent_rich_rules 9440 10.0.0.12 10.0.0.11 "" 10.42.0.0/16 fd00::11 10.0.0.11`)
	want := `rule family="ipv4" source address="10.0.0.11" port port="9440" protocol="tcp" accept
rule family="ipv4" source address="10.0.0.12" port port="9440" protocol="tcp" accept
rule family="ipv4" source address="10.42.0.0/16" port port="9440" protocol="tcp" accept
rule family="ipv6" source address="fd00::11" port port="9440" protocol="tcp" accept
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// agent_firewall closes the old open-to-all port, keeps only the rules for
// the current nodes and pod network, and is safe to run again.
func TestAgentFirewall(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	state := filepath.Join(dir, "state")
	os.MkdirAll(state, 0o755)
	// The old install opened 9440 to everyone; a node 10.0.0.99 has left.
	os.WriteFile(filepath.Join(state, "ports"), []byte("9440/tcp\n6443/tcp\n"), 0o644)
	os.WriteFile(filepath.Join(state, "rules"), []byte(
		`rule family="ipv4" source address="10.0.0.99" port port="9440" protocol="tcp" accept`+"\n"+
			`rule family="ipv4" source address="192.0.2.5" port port="22" protocol="tcp" accept`+"\n"), 0o644)
	os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "firewall-cmd"), []byte(`#!/usr/bin/env bash
S=`+state+`
args=()
for a in "$@"; do case $a in -q|--permanent) ;; *) args+=("$a") ;; esac; done
case ${args[0]} in
  --query-port=*) grep -qxF "${args[0]#*=}" $S/ports ;;
  --remove-port=*) grep -vxF "${args[0]#*=}" $S/ports > $S/p.tmp || true; mv $S/p.tmp $S/ports ;;
  --list-rich-rules) cat $S/rules ;;
  --add-rich-rule=*) grep -qxF "${args[0]#*=}" $S/rules || echo "${args[0]#*=}" >> $S/rules ;;
  --remove-rich-rule=*) grep -vxF "${args[0]#*=}" $S/rules > $S/r.tmp || true; mv $S/r.tmp $S/rules ;;
  --reload) ;;
  *) echo "unexpected $*" >&2; exit 2 ;;
esac
`), 0o755)
	k3sConf := filepath.Join(dir, "config.yaml")
	os.WriteFile(k3sConf, []byte("cluster-cidr: 10.60.0.0/16\n"), 0o644)
	env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "AGENT_NODE_IPS=10.0.0.11 10.0.0.12,10.0.0.13", "K3S_CONFIG=" + k3sConf}
	script := loadFuncs("k3s_cidr", "k3s_cluster_cidr", "agent_node_ips", "agent_rich_rules", "agent_firewall") + `agent_firewall 9440`
	for run := 0; run < 2; run++ {
		bashOut(t, env, script)
		ports, _ := os.ReadFile(filepath.Join(state, "ports"))
		if string(ports) != "6443/tcp\n" {
			t.Errorf("run %d: ports %q, want 9440 closed and 6443 kept", run, ports)
		}
		rules, _ := os.ReadFile(filepath.Join(state, "rules"))
		want := `rule family="ipv4" source address="192.0.2.5" port port="22" protocol="tcp" accept
rule family="ipv4" source address="10.0.0.11" port port="9440" protocol="tcp" accept
rule family="ipv4" source address="10.0.0.12" port port="9440" protocol="tcp" accept
rule family="ipv4" source address="10.0.0.13" port port="9440" protocol="tcp" accept
rule family="ipv4" source address="10.60.0.0/16" port port="9440" protocol="tcp" accept
`
		if string(rules) != want {
			t.Errorf("run %d: rules\n%s\nwant\n%s", run, rules, want)
		}
	}
}

// The node tuning: Red Hat's profile per machine kind, and the kernel settings file.
func TestNodeTuning(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	out := bashOut(t, nil, loadFuncs("tuned_profile")+`systemd-detect-virt() { echo vmware; }; tuned_profile; systemd-detect-virt() { echo none; return 1; }; tuned_profile`)
	if out != "virtual-guest\nthroughput-performance\n" {
		t.Errorf("tuned_profile = %q", out)
	}
	out = bashOut(t, nil, loadFuncs("sanset_sysctls")+`sanset_sysctls`)
	for _, want := range []string{"fs.inotify.max_user_instances = 8192", "vm.overcommit_memory = 1", "kernel.panic = 10"} {
		if !strings.Contains(out, want) {
			t.Errorf("sysctls lack %q:\n%s", want, out)
		}
	}
}

// node_firewall trusts the pod and service networks k3s is set to and every
// node: with flannel host-gw a NodePort or virtual-IP request served by a pod
// on another node arrives from the first node's own address. Runs twice
// (cluster re-runs it) without adding anything twice.
func TestNodeFirewall(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	log := filepath.Join(dir, "log")
	sources := filepath.Join(dir, "sources")
	os.WriteFile(sources, nil, 0o644)
	os.WriteFile(filepath.Join(bin, "firewall-cmd"), []byte(`#!/usr/bin/env bash
echo "$*" >> `+log+`
args=()
for a in "$@"; do case $a in -q|--permanent|--zone=trusted) ;; *) args+=("$a") ;; esac; done
case ${args[0]} in
  --state|--reload|--add-port=*) ;;
  --query-source=*) grep -qxF "${args[0]#*=}" `+sources+` ;;
  --add-source=*) echo "${args[0]#*=}" >> `+sources+` ;;
  *) echo "unexpected $*" >&2; exit 2 ;;
esac
`), 0o755)
	k3sConf := filepath.Join(dir, "config.yaml")
	os.WriteFile(k3sConf, []byte("selinux: true\ncluster-cidr: 172.30.0.0/16\nservice-cidr: \"172.31.0.0/16\"\n"), 0o644)
	env := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "NODES=10.0.0.11 10.0.0.12,10.0.0.13", "K3S_CONFIG=" + k3sConf, "NODEPORTS=30081"}
	script := loadFuncs("k3s_cidr", "k3s_cluster_cidr", "k3s_service_cidr", "trusted_sources", "node_firewall") + `node_firewall`
	for run := 0; run < 2; run++ {
		out := bashOut(t, env, script)
		if !strings.Contains(out, "trusted 172.30.0.0/16 172.31.0.0/16 10.0.0.11 10.0.0.12 10.0.0.13") {
			t.Errorf("run %d: %q", run, out)
		}
	}
	got, _ := os.ReadFile(sources)
	if want := "172.30.0.0/16\n172.31.0.0/16\n10.0.0.11\n10.0.0.12\n10.0.0.13\n"; string(got) != want {
		t.Errorf("trusted sources %q, want %q", got, want)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{"--permanent --add-port=30081/tcp", "--permanent --add-port=8472/udp", "--reload"} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("no %q in %s", want, calls)
		}
	}
	// Without NODES (preflight run by hand): the networks only.
	if out := bashOut(t, []string{"K3S_CONFIG=/nonexistent", "NODES="}, loadFuncs("k3s_cidr", "k3s_cluster_cidr", "k3s_service_cidr", "trusted_sources")+`trusted_sources`); out != "10.42.0.0/16\n10.43.0.0/16\n" {
		t.Errorf("defaults: %q", out)
	}
}
