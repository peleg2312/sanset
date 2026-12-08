package bundle

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// clusterLib loads every function of cluster.sh (not its main part).
const clusterLib = `eval "$(sed '/^# -* main/,$d' cluster.sh)"; `

// clusterRun runs script after loading cluster.sh; it reports the exit code
// instead of failing, for checks that must refuse.
func clusterRun(t *testing.T, env []string, script string) (string, bool) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	cmd := exec.Command("bash", "-c", "set -euo pipefail; "+clusterLib+script)
	cmd.Env = append(os.Environ(), append([]string{"CLUSTER_ENV=/nonexistent"}, env...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func TestClusterEnvChecks(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		ok   bool
		msg  string
	}{
		{"three nodes and a VIP", []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.3", "VIP=10.0.0.9", "VIP_INTERFACE=ens192"}, true, ""},
		{"commas", []string{"NODES=10.0.0.1,10.0.0.2,10.0.0.3"}, true, ""},
		{"one node lab", []string{"NODES=10.0.0.1"}, true, ""},
		{"no nodes", nil, false, "set NODES"},
		{"two nodes", []string{"NODES=10.0.0.1 10.0.0.2"}, false, "use 3"},
		{"names not IPs", []string{"NODES=a b c"}, false, "not an IPv4"},
		{"octet too big", []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.300"}, false, "not an IPv4"},
		{"same IP twice", []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.1"}, false, "twice"},
		{"VIP without card", []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.3", "VIP=10.0.0.9"}, false, "VIP_INTERFACE"},
		{"VIP is a node", []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.3", "VIP=10.0.0.2", "VIP_INTERFACE=ens192"}, false, "free address"},
		{"bad join", []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.3", "JOIN=telnet"}, false, "JOIN"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, ok := clusterRun(t, append([]string{"NODES=", "VIP=", "VIP_INTERFACE=", "JOIN="}, tc.env...), "load_env; check_env")
			if ok != tc.ok || !strings.Contains(out, tc.msg) {
				t.Errorf("ok=%v out=%q, want ok=%v containing %q", ok, out, tc.ok, tc.msg)
			}
		})
	}
}

// Values in the environment (the join one-liner) win over cluster.env.
func TestClusterEnvFileAndOverride(t *testing.T) {
	f := filepath.Join(t.TempDir(), "cluster.env")
	if err := os.WriteFile(f, []byte("NODES=\"10.0.0.1 10.0.0.2 10.0.0.3\"\nVIP=10.0.0.9\nVIP_INTERFACE=ens192\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok := clusterRun(t, []string{"VIP_INTERFACE=eth1"}, `CLUSTER_ENV=`+f+`; unset NODES VIP; load_env; echo "$NODES|$VIP|$VIP_INTERFACE|${#NODE_LIST[@]}|$JOIN|$VALUES"`)
	if !ok || strings.TrimSpace(out) != "10.0.0.1 10.0.0.2 10.0.0.3|10.0.0.9|eth1|3|ssh|site-values.yaml" {
		t.Errorf("got %q", out)
	}
}

func TestRenderDropin(t *testing.T) {
	out, ok := clusterRun(t, nil, `render_dropin join 10.0.0.2 abc https://10.0.0.1:6443 sanset-02 10.0.0.1 10.0.0.2 10.0.0.3`)
	if !ok {
		t.Fatal(out)
	}
	for _, want := range []string{
		`token: "abc"`, "node-ip: 10.0.0.2", "tls-san+:\n  - sanset-02\n  - 10.0.0.1\n",
		"server: https://10.0.0.1:6443", "kube-reserved=cpu=1,memory=2Gi", "etcd-snapshot-retention: 28",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("drop-in lacks %q:\n%s", want, out)
		}
	}
	out, _ = clusterRun(t, nil, `render_dropin init 10.0.0.1 abc "" sanset-01 10.0.0.1`)
	if strings.Contains(out, "server:") {
		t.Errorf("init drop-in has a server line:\n%s", out)
	}
}

func TestJudgeAndNames(t *testing.T) {
	out, _ := clusterRun(t, nil, `judge 16 16 8; judge 12 16 8; judge 4 16 8
for n in sanset-01 node1.corp.local Sanset-01 localhost -bad a_b; do valid_node_name "$n" && echo "$n yes" || echo "$n no"; done`)
	want := "ok\nWARN\nFAIL\nsanset-01 yes\nnode1.corp.local yes\nSanset-01 no\nlocalhost yes\n-bad no\na_b no\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

// The one-liner must survive the shell: run it through bash with a fake
// install.sh that prints what it got.
func TestJoinOneLiner(t *testing.T) {
	dir := t.TempDir()
	fake := "#!/bin/bash\necho \"$NODES|$VIP_INTERFACE|$SANSET_TOKEN|$SANSET_SERVER|$*\"\n"
	if err := os.WriteFile(filepath.Join(dir, "install.sh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	out, ok := clusterRun(t, []string{"NODES=10.0.0.1 10.0.0.2 10.0.0.3", "VIP_INTERFACE=ens192"},
		`load_env; l=$(join_one_liner 'tok$en' https://10.0.0.1:6443); cd `+dir+`; eval "${l#sudo }"`)
	if !ok || strings.TrimSpace(out) != "10.0.0.1 10.0.0.2 10.0.0.3|ens192|tok$en|https://10.0.0.1:6443|node join" {
		t.Errorf("got %q", out)
	}
}

func TestCredentialsSecretName(t *testing.T) {
	dir := t.TempDir()
	v := filepath.Join(dir, "v.yaml")
	os.WriteFile(v, []byte("api: {}\ncredentials:\n  # x\n  existingSecret: \"site-creds\"\nkuparashit: {}\n"), 0o644)
	out, _ := clusterRun(t, []string{"VALUES=" + v}, `load_env; credentials_secret`)
	if strings.TrimSpace(out) != "site-creds" {
		t.Errorf("got %q", out)
	}
	out, _ = clusterRun(t, []string{"VALUES=" + filepath.Join(dir, "none.yaml")}, `load_env; credentials_secret`)
	if strings.TrimSpace(out) != "sanset-credentials" {
		t.Errorf("default: got %q", out)
	}
}

// pods_not_ready: an api pod counts once Running (Ready waits for the first
// topology); every other pod must be Ready.
func TestPodsNotReady(t *testing.T) {
	pods := `sanset-api-7d9f-abcde        0/1   Running            0  1m
sanset-collector-0            1/1   Running            0  1m
sanset-collector-1            0/1   Running            0  1m
sanset-victoriametrics-0      0/1   ContainerCreating  0  1m
sanset-vmagent-0              1/1   Running            0  1m
sanset-api-7d9f-fghij         0/1   Pending            0  1m`
	out, _ := clusterRun(t, []string{"PODS=" + pods}, `load_env; k() { echo "$PODS"; }; pods_not_ready`)
	want := "sanset-collector-1\nsanset-victoriametrics-0\nsanset-api-7d9f-fghij\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

// pick_flannel: vxlan unless host-gw is asked for and every node is on node 1's
// own subnet; the backend already in use always wins.
func TestPickFlannel(t *testing.T) {
	dir := t.TempDir()
	dropin := filepath.Join(dir, "50-sanset.yaml")
	fakeIP := `ip() { case $3 in 10.0.0.*) echo "$3 dev ens192 src 10.0.0.1";; *) echo "$3 via 10.0.0.254 dev ens192";; esac; }; `
	tests := []struct {
		name, nodes, set, dropin, want string
	}{
		{"one subnet", "10.0.0.1 10.0.0.2 10.0.0.3", "", "", "vxlan"},
		{"host-gw asked, one subnet", "10.0.0.1 10.0.0.2 10.0.0.3", "host-gw", "", "host-gw"},
		{"host-gw asked, routed node", "10.0.0.1 10.0.0.2 10.0.1.3", "host-gw", "", "vxlan"},
		{"routed node", "10.0.0.1 10.0.0.2 10.0.1.3", "", "", "vxlan"},
		{"set", "10.0.0.1 10.0.0.2 10.0.0.3", "vxlan", "", "vxlan"},
		{"existing cluster without the line", "10.0.0.1 10.0.0.2 10.0.0.3", "", "token: x\n", "vxlan"},
		{"existing host-gw", "10.0.0.1 10.0.0.2 10.0.1.3", "", "flannel-backend: host-gw\n", "host-gw"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			os.Remove(dropin)
			if tc.dropin != "" {
				os.WriteFile(dropin, []byte(tc.dropin), 0o600)
			}
			out, ok := clusterRun(t, []string{"NODES=" + tc.nodes, "FLANNEL_BACKEND=" + tc.set, "DROPIN=" + dropin},
				fakeIP+`load_env; [ -n "$FLANNEL_BACKEND" ] || unset FLANNEL_BACKEND; pick_flannel 2> /dev/null`)
			if !ok || strings.TrimSpace(out) != tc.want {
				t.Errorf("got %q ok=%v, want %q", out, ok, tc.want)
			}
		})
	}
	out, _ := clusterRun(t, []string{"FLANNEL_BACKEND=host-gw"}, `render_dropin init 10.0.0.1 t "" n 10.0.0.1`)
	if !strings.Contains(out, "flannel-backend: host-gw") {
		t.Errorf("drop-in lacks the backend:\n%s", out)
	}
}

// The pod and service ranges must not be in use on the site network.
func TestInCIDR(t *testing.T) {
	tests := []struct {
		ip, net string
		in      bool
	}{
		{"10.42.3.4", "10.42.0.0/16", true},
		{"10.43.0.1", "10.42.0.0/16", false},
		{"10.10.21.1", "10.10.20.0/23", true},
		{"10.10.22.1", "10.10.20.0/23", false},
		{"1.2.3.4", "0.0.0.0/0", true},
		{"192.168.1.2", "192.168.1.1/32", false},
		{"fd00::1", "10.42.0.0/16", false},
	}
	for _, tc := range tests {
		_, ok := clusterRun(t, nil, "in_cidr "+tc.ip+" "+tc.net)
		if ok != tc.in {
			t.Errorf("in_cidr %s %s = %v, want %v", tc.ip, tc.net, ok, tc.in)
		}
	}
	f := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(f, []byte("cluster-cidr: \"172.30.0.0/16,fd00::/56\"\nservice-cidr: 172.31.0.0/16\n"), 0o644)
	for conf, want := range map[string]string{"/nonexistent": "10.42.0.0/16\n10.43.0.0/16\n", f: "172.30.0.0/16\n172.31.0.0/16\n"} {
		if out, ok := clusterRun(t, []string{"K3S_CONFIG=" + conf}, "k3s_cidrs"); !ok || out != want {
			t.Errorf("k3s_cidrs with %s: %q, want %q", conf, out, want)
		}
	}
}

// Helm's NOTES are left out of the summary, but not their warnings.
func TestHelmSummary(t *testing.T) {
	in := "Release \"sanset\" has been upgraded.\nSTATUS: deployed\nNOTES:\nSANset v1 installed.\n\nCheck:\n  kubectl get pods\n\nWARNING: sign-in is on but the UI is plain HTTP.\nSet api.tls.secret.\n\nNOTE: no kuparashit API source.\n"
	out, ok := clusterRun(t, nil, "printf '%s' \""+strings.ReplaceAll(in, "\"", "\\\"")+"\" | helm_summary")
	want := "Release \"sanset\" has been upgraded.\nSTATUS: deployed\n  WARNING: sign-in is on but the UI is plain HTTP.\n  Set api.tls.secret.\n  NOTE: no kuparashit API source.\n"
	if !ok || out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func TestYAMLGet(t *testing.T) {
	v := filepath.Join(t.TempDir(), "v.yaml")
	os.WriteFile(v, []byte(`credentials:
  # CA
  caConfigMap: sanset-ca   # made from CA_DIR
  caSecret: ""
config:
  api:
    tls:
      secret: wrong
api:
  tls:
    secret: 'sanset-tls'
  service: {virtualIP: 10.0.0.9}
`), 0o644)
	out, _ := clusterRun(t, nil, `for p in credentials.caConfigMap credentials.caSecret api.tls.secret api.service.virtualIP nope; do echo "$p=$(yaml_get `+v+` $p)"; done`)
	want := "credentials.caConfigMap=sanset-ca\ncredentials.caSecret=\napi.tls.secret=sanset-tls\napi.service.virtualIP=\nnope=\n"
	if out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

// site_objects: the CA ConfigMap and the UI's TLS Secret the values name are
// made from CA_DIR / TLS_CERT+TLS_KEY, or must already exist. With neither,
// the run stops before Helm (pods would wait forever, the api would stop on
// its missing ca_file).
func TestSiteObjects(t *testing.T) {
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca")
	os.Mkdir(ca, 0o755)
	os.WriteFile(filepath.Join(ca, "internal-ca.pem"), []byte("x"), 0o644)
	crt, key := filepath.Join(dir, "s.crt"), filepath.Join(dir, "s.key")
	os.WriteFile(crt, []byte("c"), 0o644)
	os.WriteFile(key, []byte("k"), 0o644)
	named := filepath.Join(dir, "named.yaml")
	os.WriteFile(named, []byte("credentials:\n  caConfigMap: sanset-ca\napi:\n  tls:\n    secret: sanset-tls\n"), 0o644)
	empty := filepath.Join(dir, "empty.yaml")
	os.WriteFile(empty, []byte("credentials:\n  caConfigMap: \"\"\n"), 0o644)
	// Fake kubectl: "get" finds only what EXIST lists; "create" prints what it makes.
	fake := `k() { case $3 in get) grep -qw "$5" <<< "${EXIST:-}" ;; create) echo "made $4 $5 $6" >&2 ;; *) cat > /dev/null ;; esac; }; `
	tests := []struct {
		name   string
		env    []string
		ok     bool
		want   []string
		unwant []string
	}{
		{"named, none there", []string{"VALUES=" + named}, false, []string{"CA ConfigMap sanset-ca", "CA_DIR"}, nil},
		{"named, CA there, no TLS", []string{"VALUES=" + named, "EXIST=sanset-ca"}, false, []string{"TLS Secret sanset-tls", "TLS_CERT"}, nil},
		{"named, both there", []string{"VALUES=" + named, "EXIST=sanset-ca sanset-tls"}, true, nil, []string{"made"}},
		{"named, made from files", []string{"VALUES=" + named, "CA_DIR=" + ca, "TLS_CERT=" + crt, "TLS_KEY=" + key}, true,
			[]string{"made configmap sanset-ca", "made secret tls sanset-tls"}, []string{"--set-string"}},
		{"not named, made from files", []string{"VALUES=" + empty, "CA_DIR=" + ca, "TLS_CERT=" + crt, "TLS_KEY=" + key}, true,
			[]string{"made configmap sanset-ca", "made secret tls sanset-tls", "--set-string credentials.caConfigMap=sanset-ca", "--set-string api.tls.secret=sanset-tls"}, nil},
		{"nothing named, nothing given", []string{"VALUES=" + empty}, true, nil, []string{"made", "--set"}},
		{"key missing", []string{"VALUES=" + empty, "TLS_CERT=" + crt}, false, []string{"TLS_KEY"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := append([]string{"CA_DIR=", "TLS_CERT=", "TLS_KEY=", "EXIST="}, tc.env...)
			out, ok := clusterRun(t, env, fake+`load_env; args=(); site_objects; echo "${args[*]}"`)
			if ok != tc.ok {
				t.Fatalf("ok=%v, want %v:\n%s", ok, tc.ok, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, w := range tc.unwant {
				if strings.Contains(out, w) {
					t.Errorf("output has %q:\n%s", w, out)
				}
			}
		})
	}
}

// copy_bundle: a copy cut short (SHA256SUMS already unpacked, the rest not)
// is copied again; only a complete one is skipped.
func TestCopyBundleResumes(t *testing.T) {
	dir := t.TempDir()
	src, remote := filepath.Join(dir, "sanset-bundle-1"), filepath.Join(dir, "remote")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "SHA256SUMS"), []byte("abc  images.tar\n"), 0o644)
	os.WriteFile(filepath.Join(src, "images.tar"), []byte("img"), 0o644)
	// Fake ssh: run the remote command locally, with remote_dir under dir.
	fake := `sshn() { shift; bash -c "$*"; }; remote_dir() { echo ` + remote + `; }; `
	run := func() string {
		out, ok := clusterRun(t, nil, fake+`load_env; cd `+src+`; BUNDLE=$PWD; copy_bundle n2`)
		if !ok {
			t.Fatal(out)
		}
		return out
	}
	// Cut short: only SHA256SUMS arrived.
	os.MkdirAll(remote, 0o755)
	os.WriteFile(filepath.Join(remote, "SHA256SUMS"), []byte("abc  images.tar\n"), 0o644)
	if out := run(); !strings.Contains(out, "copying") {
		t.Fatalf("partial copy skipped: %s", out)
	}
	if b, err := os.ReadFile(filepath.Join(remote, "images.tar")); err != nil || string(b) != "img" {
		t.Fatalf("images.tar not copied: %v", err)
	}
	if out := run(); !strings.Contains(out, "already there") {
		t.Fatalf("complete copy not skipped: %s", out)
	}
}
