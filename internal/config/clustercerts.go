package config

// ClusterCerts: SANset's own certificates whose end the api reads every hour
// (docs/expiry.md, "SANset's own certificates"): the k3s API server, the
// cluster CA, the kubelet and upgrade agent of its node, vmauth over https,
// SANset's own HTTPS certificate, and the extra addresses in Watch (the
// ingress or load balancer in front of SANset). Read-only: a TLS handshake
// or a file read. SANset never renews a certificate.
type ClusterCerts struct {
	// Off stops the reads (the list then shows source certificates and the
	// manual end dates only).
	Off bool `yaml:"off,omitempty"`
	// Watch: more TLS endpoints whose certificate SANset should watch.
	Watch []CertWatch `yaml:"watch,omitempty"`
	// Demo shows made-up certificates (demo builds only).
	Demo bool `yaml:"demo,omitempty"`
}

// CertWatch is one TLS endpoint to watch.
type CertWatch struct {
	Name    string `yaml:"name" json:"name"`       // shown in the list and the metric's name label
	Address string `yaml:"address" json:"address"` // host:port, e.g. sanset.example.local:443
}
