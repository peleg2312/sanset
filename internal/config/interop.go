package config

// Interop is the offline interop (HCL) check (docs/interop.md): where the
// loaded interop pack, the imported files and the reviewed drafts are kept.
// The pack is signed by the same trusted keys as the advisory pack
// (advisories.keys_file).
type Interop struct {
	// ConfigMap keeps the state, shared by every api pod (the chart sets
	// <release>-interop). Empty: the api writes File (one node, or dev).
	ConfigMap string `yaml:"configmap"`
	Namespace string `yaml:"namespace"` // default: the pod's own namespace
	File      string `yaml:"file"`      // default /data/api/interop.json
}

// DefaultInteropFile is where a single api keeps the interop state.
const DefaultInteropFile = "/data/api/interop.json"

// WithDefaults fills the empty fields.
func (c Interop) WithDefaults() Interop {
	if c.File == "" {
		c.File = DefaultInteropFile
	}
	return c
}
