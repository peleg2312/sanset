package config

import (
	"fmt"
	"strings"
)

// PowerMax 10.5 telemetry intake (docs/powermax-telemetry.md).

// Performance sources of a Unisphere source (unisphere.perf_source).
const (
	PerfPoll      = "poll"      // REST reads (the bulk 10.5 read included)
	PerfTelemetry = "telemetry" // the array's own OpenTelemetry stream; REST when the stream stops
	PerfAuto      = "auto"      // telemetry where a 10.5+ array streams, else poll
)

// PerfSourceModes lists the values unisphere.perf_source takes.
var PerfSourceModes = []string{PerfPoll, PerfTelemetry, PerfAuto}

// PerfSourceFor is the mode for one array: its own row in
// perf_source_arrays, else the server's perf_source, else poll.
func (u UnisphereOptions) PerfSourceFor(array string) string {
	for k, v := range u.PerfSourceArrays {
		if sameArray(k, array) {
			if m := normMode(v); m != "" {
				return m
			}
		}
	}
	if m := normMode(u.PerfSource); m != "" {
		return m
	}
	return PerfPoll
}

// TelemetryWanted says whether any array of the source may use the stream.
func (u UnisphereOptions) TelemetryWanted() bool {
	if m := normMode(u.PerfSource); m == PerfTelemetry || m == PerfAuto {
		return true
	}
	for _, v := range u.PerfSourceArrays {
		if m := normMode(v); m == PerfTelemetry || m == PerfAuto {
			return true
		}
	}
	return false
}

func normMode(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, m := range PerfSourceModes {
		if s == m {
			return m
		}
	}
	return ""
}

// sameArray: "000197900123" and "197900123" name the same array.
func sameArray(a, b string) bool {
	return strings.TrimLeft(strings.TrimSpace(a), "0") == strings.TrimLeft(strings.TrimSpace(b), "0")
}

// validatePerfSource checks perf_source and perf_source_arrays.
func (u UnisphereOptions) validatePerfSource(name string) error {
	bad := func(v string) bool { return strings.TrimSpace(v) != "" && normMode(v) == "" }
	if bad(u.PerfSource) {
		return fmt.Errorf("source %q: unisphere.perf_source %q: use poll, telemetry or auto", name, u.PerfSource)
	}
	for a, v := range u.PerfSourceArrays {
		if bad(v) || strings.TrimSpace(v) == "" {
			return fmt.Errorf("source %q: unisphere.perf_source_arrays[%s] %q: use poll, telemetry or auto", name, a, v)
		}
	}
	return nil
}

// Telemetry is the collector's OTLP/HTTP receiver for array metric streams.
// The array (PowerMaxOS 10.5) is pointed at it by the storage team; SANset
// never configures the array. Changes here need a collector restart.
type Telemetry struct {
	// Listen: address of the receiver, e.g. ":4318" (the OTLP/HTTP port).
	// Empty: no receiver (every array is polled).
	Listen string `yaml:"listen,omitempty"`
	// TokenFile holds the bearer token the arrays send
	// ("Authorization: Bearer <token>"), from a Kubernetes Secret. Required
	// with listen, unless no_token is set.
	TokenFile string `yaml:"token_file,omitempty"`
	// NoToken accepts pushes without a token (lab only).
	NoToken bool `yaml:"no_token,omitempty"`
	// TLS: serve HTTPS with this certificate and key (PEM). Empty: plain HTTP.
	TLSCertFile string `yaml:"tls_cert_file,omitempty"`
	TLSKeyFile  string `yaml:"tls_key_file,omitempty"`
	// MaxBodyMB caps one request after gunzip (default 64).
	MaxBodyMB int `yaml:"max_body_mb,omitempty"`
	// ArrayAttribute: the resource or point attribute that names the array,
	// when none of the usual names is sent (docs/powermax-telemetry.md).
	ArrayAttribute string `yaml:"array_attribute,omitempty"`
}

// On says whether the receiver runs.
func (t Telemetry) On() bool { return strings.TrimSpace(t.Listen) != "" }

// MaxBody is the request cap in bytes.
func (t Telemetry) MaxBody() int64 {
	if t.MaxBodyMB <= 0 {
		return 64 << 20
	}
	return int64(t.MaxBodyMB) << 20
}

// Validate checks the receiver settings.
func (t Telemetry) Validate() error {
	if !t.On() {
		return nil
	}
	if t.TokenFile == "" && !t.NoToken {
		return fmt.Errorf("collector.telemetry: token_file is required (the bearer token the arrays send), or no_token: true for a lab")
	}
	if (t.TLSCertFile == "") != (t.TLSKeyFile == "") {
		return fmt.Errorf("collector.telemetry: tls_cert_file and tls_key_file go together")
	}
	return nil
}
