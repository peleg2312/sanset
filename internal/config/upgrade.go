package config

import (
	"errors"
	"os"
	"regexp"
)

// Upgrade turns on upgrades from Settings > System (docs/upgrades.md). The
// api only reads the status ConfigMap and forwards an uploaded file to the
// upgrade agent on its own node; it gets no cluster rights for it.
type Upgrade struct {
	Enabled bool `yaml:"enabled"`
	// AgentPort is where the node's upgrade agent listens (default 9440).
	AgentPort int `yaml:"agent_port"`
	// TokenFile holds the agent's bearer token (the <release>-upgrade Secret);
	// default /etc/sanset/upgrade/token. Read on every call, so a new token needs no restart.
	TokenFile string `yaml:"token_file"`
	// CAFile is the CA the agents' certificates are issued by (default
	// /etc/sanset/upgrade/ca.crt: the chart mounts kube-root-ca.crt there).
	CAFile string `yaml:"ca_file"`
	// StatusConfigMap is the ConfigMap the agents write status.json to (the
	// chart sets <release>-upgrade-status, as it sets api.settings.configmap).
	// Empty: the status is asked of the agent (GET /v1/status).
	StatusConfigMap string `yaml:"status_configmap"`
	Namespace       string `yaml:"namespace"` // default: the pod's own namespace
	// HostIPEnv names the variable holding this node's IP (the chart sets it
	// from status.hostIP); default HOST_IP.
	HostIPEnv string `yaml:"host_ip_env"`
	// Demo: made-up upgrades (history, and a ~20 s run for any upload). For demos only.
	Demo bool `yaml:"demo"`
}

const (
	DefaultUpgradeAgentPort = 9440
	DefaultUpgradeTokenFile = "/etc/sanset/upgrade/token"
	DefaultUpgradeCAFile    = "/etc/sanset/upgrade/ca.crt"
	DefaultUpgradeHostIPEnv = "HOST_IP"
)

// WithDefaults fills the empty fields.
func (u Upgrade) WithDefaults() Upgrade {
	if u.AgentPort == 0 {
		u.AgentPort = DefaultUpgradeAgentPort
	}
	if u.TokenFile == "" {
		u.TokenFile = DefaultUpgradeTokenFile
	}
	if u.CAFile == "" {
		u.CAFile = DefaultUpgradeCAFile
	}
	if u.HostIPEnv == "" {
		u.HostIPEnv = DefaultUpgradeHostIPEnv
	}
	return u
}

// AgentHost is this node's IP from HostIPEnv ("" when not set).
func (u Upgrade) AgentHost() string { return os.Getenv(u.WithDefaults().HostIPEnv) }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (u Upgrade) validate() []error {
	var errs []error
	if u.AgentPort < 0 || u.AgentPort > 65535 {
		errs = append(errs, errors.New("api.upgrade.agent_port must be 1-65535"))
	}
	if u.HostIPEnv != "" && !envName.MatchString(u.HostIPEnv) {
		errs = append(errs, errors.New("api.upgrade.host_ip_env must be a variable name, e.g. HOST_IP"))
	}
	return errs
}
