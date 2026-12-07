package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Metrics database modes.
const (
	MetricsBuiltin  = "builtin"  // VictoriaMetrics inside the cluster (the chart deploys it)
	MetricsExternal = "external" // a VictoriaMetrics the site already runs
)

// MetricsDB describes where SANset keeps its metrics: as deployed (the chart
// renders it into api.metrics_db) or as planned on the Settings screen (the
// overlay's metrics section). Switching mode, write targets or retention
// changes which pods run and vmagent's flags, so a plan takes effect with
// `helm upgrade`; the screen shows the values to use.
type MetricsDB struct {
	Mode string `yaml:"mode,omitempty" json:"mode"` // builtin | external

	// Built-in.
	Replicas     int    `yaml:"replicas,omitempty" json:"replicas"`           // copies, each on its own node (2)
	Retention    string `yaml:"retention,omitempty" json:"retention"`         // e.g. 1y, 180d
	Dedup        string `yaml:"dedup,omitempty" json:"dedup"`                 // dedup interval, e.g. 1m
	MinFreeDisk  string `yaml:"min_free_disk,omitempty" json:"min_free_disk"` // stop taking writes below this free space, e.g. 60GB
	DiskSize     string `yaml:"disk_size,omitempty" json:"disk_size"`         // volume per copy, e.g. 300Gi
	StorageClass string `yaml:"storage_class,omitempty" json:"storage_class"` // "" = cluster default

	// External.
	WriteURLs          []string `yaml:"write_urls,omitempty" json:"write_urls"`             // remote write, one per copy kept
	ReadURL            string   `yaml:"read_url,omitempty" json:"read_url"`                 // Prometheus query API base
	Username           string   `yaml:"username,omitempty" json:"username"`                 // basic auth user
	PasswordKey        string   `yaml:"password_key,omitempty" json:"password_key"`         // key in the credentials Secret
	BearerTokenKey     string   `yaml:"bearer_token_key,omitempty" json:"bearer_token_key"` // key in the credentials Secret
	CAFile             string   `yaml:"ca_file,omitempty" json:"ca_file"`                   // file in the CA Secret/ConfigMap
	InsecureSkipVerify bool     `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify"`

	// Where the chart runs (filled by the chart, for the upgrade command).
	Release   string `yaml:"release,omitempty" json:"release"`
	Namespace string `yaml:"namespace,omitempty" json:"namespace"`
}

var (
	retentionRe = regexp.MustCompile(`^[0-9]+(h|d|w|y|M)?$`)
	sizeRe      = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(B|KB|MB|GB|TB|Ki|Mi|Gi|Ti|KiB|MiB|GiB|TiB)?$`)
	durRe       = regexp.MustCompile(`^[0-9]+(ms|s|m|h)$`)
	keyRe       = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// ValidatePlan reports every problem with a planned metrics database.
func (m MetricsDB) ValidatePlan() error {
	var errs []error
	add := func(f string, a ...any) { errs = append(errs, fmt.Errorf("metrics: "+f, a...)) }
	httpURL := func(name, u string, needPath bool) {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			add("%s %q must be an http:// or https:// URL", name, u)
			return
		}
		if needPath && (p.Path == "" || p.Path == "/") {
			add("%s %q needs the write path, e.g. /api/v1/write", name, u)
		}
	}
	switch m.Mode {
	case MetricsBuiltin:
		if m.Replicas < 1 || m.Replicas > 3 {
			add("built-in copies must be 1 to 3")
		}
		if !retentionRe.MatchString(m.Retention) {
			add("retention %q: use a number with h, d, w, M or y, e.g. 1y or 180d", m.Retention)
		}
		if m.Dedup != "" && !durRe.MatchString(m.Dedup) {
			add("dedup %q: use a duration like 1m", m.Dedup)
		}
		for name, v := range map[string]string{"min free disk": m.MinFreeDisk, "disk size": m.DiskSize} {
			if v != "" && !sizeRe.MatchString(v) {
				add("%s %q: use a size like 60GB or 300Gi", name, v)
			}
		}
	case MetricsExternal:
		if len(m.WriteURLs) == 0 {
			add("external needs at least one write URL")
		}
		for _, u := range m.WriteURLs {
			httpURL("write URL", u, true)
		}
		if m.ReadURL == "" {
			add("external needs a read URL")
		} else {
			httpURL("read URL", m.ReadURL, false)
		}
		if m.PasswordKey != "" && m.BearerTokenKey != "" {
			add("use a password or a bearer token, not both")
		}
		if m.PasswordKey != "" && m.Username == "" {
			add("a password needs a username")
		}
		for name, v := range map[string]string{"password key": m.PasswordKey, "token key": m.BearerTokenKey, "CA file": m.CAFile} {
			if v != "" && !keyRe.MatchString(v) {
				add("%s %q: a key or file name only (letters, digits, . _ -)", name, v)
			}
		}
	default:
		add("mode must be builtin or external")
	}
	return errors.Join(errs...)
}

// Same reports whether a plan matches what is deployed (fields of its mode only).
func (m MetricsDB) Same(o MetricsDB) bool {
	if m.Mode != o.Mode {
		return false
	}
	if m.Mode == MetricsBuiltin {
		return m.Replicas == o.Replicas && m.Retention == o.Retention && m.Dedup == o.Dedup &&
			m.MinFreeDisk == o.MinFreeDisk && m.DiskSize == o.DiskSize
	}
	return strings.Join(m.WriteURLs, "\n") == strings.Join(o.WriteURLs, "\n") && m.ReadURL == o.ReadURL &&
		m.Username == o.Username && m.PasswordKey == o.PasswordKey && m.BearerTokenKey == o.BearerTokenKey &&
		m.CAFile == o.CAFile && m.InsecureSkipVerify == o.InsecureSkipVerify
}

// HelmValues is the values file that deploys a plan.
func (m MetricsDB) HelmValues() string {
	var b strings.Builder
	b.WriteString("victoriametrics:\n")
	if m.Mode == MetricsBuiltin {
		b.WriteString("  external:\n    enabled: false\n")
		fmt.Fprintf(&b, "  replicas: %d\n  retention: %s\n", m.Replicas, m.Retention)
		if m.Dedup != "" {
			fmt.Fprintf(&b, "  dedupInterval: %s\n", m.Dedup)
		}
		if m.MinFreeDisk != "" {
			fmt.Fprintf(&b, "  minFreeDiskSpace: %s\n", m.MinFreeDisk)
		}
		if m.DiskSize != "" || m.StorageClass != "" {
			b.WriteString("  persistence:\n")
			if m.DiskSize != "" {
				fmt.Fprintf(&b, "    size: %s\n", m.DiskSize)
			}
			if m.StorageClass != "" {
				fmt.Fprintf(&b, "    storageClass: %s\n", m.StorageClass)
			}
		}
		return b.String()
	}
	b.WriteString("  external:\n    enabled: true\n    writeURLs:\n")
	for _, u := range m.WriteURLs {
		fmt.Fprintf(&b, "      - %s\n", u)
	}
	fmt.Fprintf(&b, "    readURL: %s\n", m.ReadURL)
	fmt.Fprintf(&b, "    username: %q\n    passwordKey: %q\n    bearerTokenKey: %q\n    caFile: %q\n    insecureSkipVerify: %v\n",
		m.Username, m.PasswordKey, m.BearerTokenKey, m.CAFile, m.InsecureSkipVerify)
	return b.String()
}
