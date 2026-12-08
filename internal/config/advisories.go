package config

// Advisories is the offline advisory, bug and end-of-support pack
// (docs/advisories.md): where the uploaded pack and the confirmed drafts are
// kept, and which keys may sign a pack.
type Advisories struct {
	// KeysFile lists the trusted signing keys, one per line, the same format
	// and by default the same file as upgrades (sanset release keygen).
	KeysFile string `yaml:"keys_file"`
	// ConfigMap keeps the pack and the drafts, shared by every api pod (the
	// chart sets <release>-advisories, with a Role that may update only it).
	// Empty: the api writes File (one node, or dev).
	ConfigMap string `yaml:"configmap"`
	Namespace string `yaml:"namespace"` // default: the pod's own namespace
	File      string `yaml:"file"`      // default /data/api/advisories.json
	// Demo: a sample pack signed by a made-up key, kept in memory. Demos only.
	Demo bool `yaml:"demo"`
}

const (
	DefaultAdvisoryKeysFile = "/etc/sanset/release.pub"
	DefaultAdvisoryFile     = "/data/api/advisories.json"
)

// WithDefaults fills the empty fields.
func (a Advisories) WithDefaults() Advisories {
	if a.KeysFile == "" {
		a.KeysFile = DefaultAdvisoryKeysFile
	}
	if a.File == "" {
		a.File = DefaultAdvisoryFile
	}
	return a
}
