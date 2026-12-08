package upgrade

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultAgentConfig is where the agent and the CLI read their settings.
const DefaultAgentConfig = "/etc/sanset/upgrade-agent.yaml"

// DefaultPort is the agent's port on every node.
const DefaultPort = 9440

// AgentConfig is /etc/sanset/upgrade-agent.yaml. Every field has a default.
type AgentConfig struct {
	Namespace string `yaml:"namespace"` // default sanset
	Release   string `yaml:"release"`   // Helm release, default sanset
	Port      int    `yaml:"port"`      // default 9440
	// Listen overrides the listen address. Default: this node's IP
	// (NodeIPs, else k3s' node-ip, else the node's InternalIP) and
	// 127.0.0.1, each on Port; ":<port>" only when no node IP is known.
	Listen string `yaml:"listen"`
	// NodeIPs is this node's IP(s), when k3s cannot tell (optional).
	NodeIPs []string `yaml:"node_ip"`
	// TLS (docs/upgrades.md "Agent security"): the agent serves HTTPS only.
	// Its certificate is issued at start by the CA in TLSCA/TLSCAKey
	// (default k3s' server CA, the same on every k3s server node and the
	// one the api pods get as kube-root-ca.crt). TLSCert/TLSKey: use these
	// files instead (a node with no k3s server CA key). TLSCA is also what
	// the agent and the CLI trust when they call an agent.
	TLSCA    string   `yaml:"tls_ca"`
	TLSCAKey string   `yaml:"tls_ca_key"`
	TLSCert  string   `yaml:"tls_cert"`
	TLSKey   string   `yaml:"tls_key"`
	TLSSANs  []string `yaml:"tls_sans"` // extra names/IPs in the certificate
	// Allow: extra client networks (CIDR or IP). Always allowed: loopback,
	// this host, the cluster's nodes and k3s' cluster-cidr (default 10.42.0.0/16).
	Allow []string `yaml:"allow"`
	// K3sConfig is read for node-ip and cluster-cidr (default /etc/rancher/k3s/config.yaml).
	K3sConfig string `yaml:"k3s_config"`
	StateDir  string `yaml:"state_dir"`  // default /var/lib/sanset/upgrade
	TrustFile string `yaml:"trust_file"` // default /etc/sanset/release.pub
	NodeName  string `yaml:"node_name"`  // default the hostname
	// TokenFile holds the shared token. Empty or missing: read the Secret
	// <release>-upgrade (key token) with kubectl.
	TokenFile string `yaml:"token_file"`
	// K3s is the k3s command (kubectl, ctr, etcd-snapshot); K3sBinary is
	// the file a k3s upgrade replaces; K3sService the systemd unit.
	K3s        string `yaml:"k3s"`         // default k3s
	K3sBinary  string `yaml:"k3s_binary"`  // default /usr/local/bin/k3s
	K3sService string `yaml:"k3s_service"` // default k3s
	ImagesDir  string `yaml:"images_dir"`  // default /var/lib/rancher/k3s/agent/images
	// Helm is used when the release carries no bin/helm.
	Helm      string `yaml:"helm"`      // default helm
	Systemctl string `yaml:"systemctl"` // default systemctl
	SelfPath  string `yaml:"self_path"` // default /usr/local/bin/sanset-upgrade
	// Restorecon relabels the k3s binary after it is swapped (SELinux); default restorecon.
	Restorecon string `yaml:"restorecon"`
	KeepCount  int    `yaml:"keep"`       // versions kept on disk, default 2
	MaxUpload  int64  `yaml:"max_upload"` // bytes, default MaxFileBytes
	// CollectorLease is the collector's Lease (default <release>-collector).
	CollectorLease string `yaml:"collector_lease"`
	// Peers maps a node name to its agent's host:port when the node's
	// InternalIP and port are not the way to reach it.
	Peers map[string]string `yaml:"peers"`

	HealthTimeout time.Duration `yaml:"health_timeout"` // default 20m
	K3sTimeout    time.Duration `yaml:"k3s_timeout"`    // per node, default 10m
	HelmTimeout   time.Duration `yaml:"helm_timeout"`   // default 30m
	PollEvery     time.Duration `yaml:"poll_every"`     // health polling, default 10s
	LeaseDuration time.Duration `yaml:"lease_duration"` // upgrade lock, default 2m
}

// LoadAgentConfig reads path; a missing file gives the defaults.
func LoadAgentConfig(path string) (*AgentConfig, error) {
	c := &AgentConfig{}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		unknown, err := decodeAgentConfig(b, c)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, u := range unknown {
			// A typo (node_ips, keep_count) must not pass unnoticed, but an
			// agent must still start: the file may be from a newer release.
			slog.Warn("upgrade agent config: unknown key ignored (docs/upgrades.md lists the keys)", "file", path, "key", u)
		}
	}
	c.Defaults()
	return c, nil
}

// decodeAgentConfig reads b into c. Unknown keys are not an error: they are
// returned (as yaml.v3 words them) and the rest is read; any other problem is.
func decodeAgentConfig(b []byte, c *AgentConfig) ([]string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	err := dec.Decode(c)
	if err == nil || errors.Is(err, io.EOF) {
		return nil, nil
	}
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return nil, err
	}
	var unknown []string
	for _, e := range te.Errors {
		if !strings.Contains(e, " not found in type ") {
			return nil, err
		}
		unknown = append(unknown, e)
	}
	// yaml.v3 stops filling fields at an unknown one only for that field;
	// decode again without the check so every known key is set.
	*c = AgentConfig{}
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, err
	}
	return unknown, nil
}

// Defaults fills every empty field.
func (c *AgentConfig) Defaults() {
	set := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	setD := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	set(&c.Namespace, "sanset")
	set(&c.Release, "sanset")
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	set(&c.TLSCA, DefaultTLSCA)
	set(&c.TLSCAKey, DefaultTLSCAKey)
	set(&c.K3sConfig, DefaultK3sConfig)
	set(&c.StateDir, "/var/lib/sanset/upgrade")
	set(&c.TrustFile, "/etc/sanset/release.pub")
	if c.NodeName == "" {
		c.NodeName, _ = os.Hostname()
	}
	set(&c.K3s, "k3s")
	set(&c.K3sBinary, "/usr/local/bin/k3s")
	set(&c.K3sService, "k3s")
	set(&c.ImagesDir, "/var/lib/rancher/k3s/agent/images")
	set(&c.Helm, "helm")
	set(&c.Systemctl, "systemctl")
	set(&c.SelfPath, "/usr/local/bin/sanset-upgrade")
	set(&c.Restorecon, "restorecon")
	if c.KeepCount < 1 {
		c.KeepCount = 2
	}
	if c.MaxUpload <= 0 {
		c.MaxUpload = MaxFileBytes
	}
	set(&c.CollectorLease, c.Release+"-collector")
	setD(&c.HealthTimeout, 20*time.Minute)
	setD(&c.K3sTimeout, 10*time.Minute)
	setD(&c.HelmTimeout, 30*time.Minute)
	setD(&c.PollEvery, 10*time.Second)
	setD(&c.LeaseDuration, 2*time.Minute)
}

// StatusConfigMap, LockName and TokenSecret are the cluster objects the
// agents share.
func (c *AgentConfig) StatusConfigMap() string { return c.Release + "-upgrade-status" }
func (c *AgentConfig) LockName() string        { return c.Release + "-upgrade" }
func (c *AgentConfig) TokenSecret() string     { return c.Release + "-upgrade" }
