package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

// MetricsLive is the metrics database and Harvest set on the Settings
// screen (top-level `metrics`). It applies live, no helm:
//   - URL empty: the built-in VictoriaMetrics, nothing to set.
//   - URL set: the api reads from it and the collector also writes to it.
//     The built-in keeps getting every write (a safe fallback).
//   - Harvest: by default the query URL of Harvest's own database (read
//     only, never written), not where SANset writes. Or exporters (host:port)
//     the collector scrapes, or same_db when Harvest writes into SANset's
//     database (the chart's own pollers).
//
// Secrets are never here: PasswordKey and BearerTokenKey name keys of the
// mounted credentials Secret (secrets_dir), like a source's password_file.
type MetricsLive struct {
	URL string `yaml:"url,omitempty" json:"url"` // VictoriaMetrics base, e.g. http://vm01:8428
	// WriteURL is optional: where writes go when they are not on URL's host
	// (a cluster without vmauth: vmselect on one port, vminsert on another).
	// A host only (http://vminsert:8480) takes the tenant from URL's
	// /select/<tenant>/prometheus; or the full /insert/<tenant>/prometheus.
	WriteURL   string `yaml:"write_url,omitempty" json:"write_url"`
	RemoteAuth `yaml:",inline"`
	Harvest    HarvestLive `yaml:"harvest,omitempty" json:"harvest"`
}

// HarvestLive is where SANset gets Harvest's NetApp metrics.
type HarvestLive struct {
	Exporters []string `yaml:"exporters,omitempty" json:"exporters"` // host:port of Harvest Prometheus exporters
	URL       string   `yaml:"url,omitempty" json:"url"`             // query API where Harvest writes (read only); the default way
	// SameDB: Harvest writes into SANset's own metrics database (the chart's
	// pollers or harvest.external.scrapeTargets), so read it there.
	SameDB     bool `yaml:"same_db,omitempty" json:"same_db"`
	RemoteAuth `yaml:",inline"`
}

// Set says whether anything tells SANset where Harvest's data is.
func (h HarvestLive) Set() bool { return h.URL != "" || len(h.Exporters) > 0 || h.SameDB }

// RemoteAuth is optional auth and TLS for a URL set on the Settings screen.
type RemoteAuth struct {
	Username           string `yaml:"username,omitempty" json:"username"`
	PasswordKey        string `yaml:"password_key,omitempty" json:"password_key"`         // key in the credentials Secret
	BearerTokenKey     string `yaml:"bearer_token_key,omitempty" json:"bearer_token_key"` // key in the credentials Secret
	CAFile             string `yaml:"ca_file,omitempty" json:"ca_file"`                   // file in /etc/sanset/ca or the secrets folder
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify"`
}

// MaxHarvestExporters bounds the scrape list (one GET per exporter a minute).
const MaxHarvestExporters = 64

// Read turns key names into the files the pods mount.
func (a RemoteAuth) Read(secretsDir string) MetricsRead {
	if secretsDir == "" {
		secretsDir = "/etc/sanset/secrets"
	}
	r := MetricsRead{Username: a.Username, InsecureSkipVerify: a.InsecureSkipVerify}
	if a.PasswordKey != "" {
		r.PasswordFile = filepath.Join(secretsDir, filepath.Base(a.PasswordKey))
	}
	if a.BearerTokenKey != "" {
		r.BearerTokenFile = filepath.Join(secretsDir, filepath.Base(a.BearerTokenKey))
	}
	if a.CAFile != "" {
		r.CAFile = filepath.Join(CADir, filepath.Base(a.CAFile))
	}
	return r
}

func (a RemoteAuth) validate(what string) []error {
	var errs []error
	if a.PasswordKey != "" && a.BearerTokenKey != "" {
		errs = append(errs, fmt.Errorf("%s: a password or a token, not both", what))
	}
	if a.PasswordKey != "" && a.Username == "" {
		errs = append(errs, fmt.Errorf("%s: a password needs a username", what))
	}
	for name, v := range map[string]string{"password key": a.PasswordKey, "token key": a.BearerTokenKey, "CA file": a.CAFile} {
		if v != "" && !keyRe.MatchString(v) {
			errs = append(errs, fmt.Errorf("%s: %s %q: a key or file name only", what, name, v))
		}
	}
	return errs
}

func baseURL(what, u string) error {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.RawQuery != "" {
		return fmt.Errorf("%s %q: use http:// or https:// host:port", what, u)
	}
	if strings.Contains(p.Path, "/api/v1") {
		return fmt.Errorf("%s %q: the base URL only, no /api/v1 path", what, u)
	}
	return nil
}

// CheckExporter validates one host:port.
func CheckExporter(t string) error {
	h, p, err := net.SplitHostPort(t)
	if err != nil || h == "" || strings.ContainsAny(h, "/@ ") {
		return fmt.Errorf("harvest exporter %q: use host:port", t)
	}
	if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("harvest exporter %q: bad port", t)
	}
	return nil
}

// Validate reports every problem.
func (m MetricsLive) Validate() error {
	var errs []error
	if m.URL != "" {
		if err := baseURL("metrics URL", m.URL); err != nil {
			errs = append(errs, err)
		}
	}
	if m.WriteURL != "" {
		if err := baseURL("metrics write URL", m.WriteURL); err != nil {
			errs = append(errs, err)
		} else if m.URL == "" {
			errs = append(errs, errors.New("metrics write URL: set the read URL too"))
		}
	}
	errs = append(errs, m.RemoteAuth.validate("metrics")...)
	h := m.Harvest
	if n := btoi(len(h.Exporters) > 0) + btoi(h.URL != "") + btoi(h.SameDB); n > 1 {
		errs = append(errs, errors.New("harvest: one of Harvest's database URL, exporters, or same_db"))
	}
	if len(h.Exporters) > MaxHarvestExporters {
		errs = append(errs, fmt.Errorf("harvest: at most %d exporters", MaxHarvestExporters))
	}
	for _, t := range h.Exporters {
		if err := CheckExporter(t); err != nil {
			errs = append(errs, err)
		}
	}
	if h.URL != "" {
		if err := baseURL("harvest URL", h.URL); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, h.RemoteAuth.validate("harvest")...)
	return errors.Join(errs...)
}

// InUse is one short line: which database SANset reads.
func (m MetricsLive) InUse() string {
	if m.URL == "" {
		return "Built-in VictoriaMetrics"
	}
	return "External " + m.URL + " (built-in keeps a copy)"
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
