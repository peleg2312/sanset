package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// The metrics database section of the Settings screen: built-in
// VictoriaMetrics in the cluster or an external one. What is deployed comes
// from api.metrics_db (the chart writes it); a plan saved here is not applied
// to the running pods. It takes effect with helm upgrade, because it changes
// which pods run and vmagent's flags; the screen gives the values to use.

type metricsView struct {
	Deployed config.MetricsDB  `json:"deployed"`
	Plan     *config.MetricsDB `json:"plan"`    // nil: none saved
	Applied  bool              `json:"applied"` // the plan is what runs
	Values   string            `json:"values"`  // helm values for the plan (or for what runs)
	Command  string            `json:"command"` // helm upgrade command
}

// deployedMetrics is api.metrics_db, or what can be told without it.
func deployedMetrics(c *config.Config) config.MetricsDB {
	m := c.API.MetricsDB
	if m.Mode == "" {
		m.ReadURL = c.API.VMAuthURL // not deployed by the chart: only the read URL is known
	}
	if m.Mode == config.MetricsExternal && m.ReadURL == "" {
		m.ReadURL = c.API.VMAuthURL
	}
	if m.WriteURLs == nil {
		m.WriteURLs = []string{}
	}
	return m
}

func buildMetricsView(base *config.Config, ov *config.Overlay) metricsView {
	v := metricsView{Deployed: deployedMetrics(base), Plan: ov.Metrics}
	show := v.Deployed
	if v.Plan != nil {
		show = *v.Plan
		v.Applied = v.Plan.Same(v.Deployed)
	}
	if show.Mode != "" {
		v.Values = show.HelmValues()
	}
	rel, ns := firstNonEmpty(v.Deployed.Release, "sanset"), firstNonEmpty(v.Deployed.Namespace, "sanset")
	v.Command = fmt.Sprintf("helm upgrade %s sanset-*.tgz -n %s --reuse-values -f metrics-db.yaml", rel, ns)
	return v
}

func setMetricsSection(ov *config.Overlay, v json.RawMessage, reset bool) (string, error) {
	if reset {
		if ov.Metrics == nil {
			return "", nil
		}
		ov.Metrics = nil
		return "Metrics database plan dropped", nil
	}
	var in config.MetricsDB
	d := json.NewDecoder(bytes.NewReader(v))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("metrics: %w", err)
	}
	in.WriteURLs = slices.DeleteFunc(in.WriteURLs, func(u string) bool { return strings.TrimSpace(u) == "" })
	for i := range in.WriteURLs {
		in.WriteURLs[i] = strings.TrimSpace(in.WriteURLs[i])
	}
	in.ReadURL = strings.TrimRight(strings.TrimSpace(in.ReadURL), "/")
	if in.Mode == config.MetricsBuiltin { // keep only the fields of the mode
		in = config.MetricsDB{Mode: in.Mode, Replicas: in.Replicas, Retention: in.Retention, Dedup: in.Dedup,
			MinFreeDisk: in.MinFreeDisk, DiskSize: in.DiskSize, StorageClass: in.StorageClass}
	} else {
		in.Replicas, in.Retention, in.Dedup, in.MinFreeDisk, in.DiskSize, in.StorageClass = 0, "", "", "", "", ""
	}
	in.Release, in.Namespace = "", ""
	if err := in.ValidatePlan(); err != nil {
		return "", err
	}
	if ov.Metrics != nil && ov.Metrics.Same(in) {
		return "", nil
	}
	ov.Metrics = &in
	if in.Mode == config.MetricsBuiltin {
		return fmt.Sprintf("Metrics database plan: built-in, %d copies, keep %s", in.Replicas, in.Retention), nil
	}
	return fmt.Sprintf("Metrics database plan: external, %d write URL%s, read %s", len(in.WriteURLs), plural(len(in.WriteURLs)), in.ReadURL), nil
}

// ---- Test connection ----

type connCheck struct {
	What   string `json:"what"` // "write" or "read"
	URL    string `json:"url"`
	OK     bool   `json:"ok"`
	Status int    `json:"status"`
	Ms     int64  `json:"ms"`
	Detail string `json:"detail"`
}

// testMetrics checks an external plan from this api pod: an empty remote
// write to each write URL (VictoriaMetrics answers 204 and stores nothing)
// and a query to the read URL. Credentials typed on the screen are used for
// this test only and never stored or logged.
func (s *Server) testMetrics(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if sc == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings screen is off in this build"))
		return
	}
	if can, why, _ := s.canEditSettings(r); !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in struct {
		Plan     config.MetricsDB `json:"plan"`
		Password string           `json:"password"`
		Token    string           `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	p := in.Plan
	if p.Mode != config.MetricsExternal {
		writeErr(w, http.StatusBadRequest, errors.New("only an external database needs a connection test"))
		return
	}
	if err := p.ValidatePlan(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if sc.Demo {
		out := []connCheck{}
		for _, u := range p.WriteURLs {
			out = append(out, connCheck{What: "write", URL: u, Detail: "not tested: the demo runs in your browser with no network"})
		}
		out = append(out, connCheck{What: "read", URL: p.ReadURL, Detail: "not tested: the demo runs in your browser with no network"})
		writeJSON(w, map[string]any{"checks": out, "notes": []string{}})
		return
	}
	var notes []string
	secrets := "/etc/sanset/secrets"
	if base, err := sc.Base(); err == nil && base.API.Settings.SecretsDir != "" {
		secrets = base.API.Settings.SecretsDir
	}
	readKey := func(key string) string {
		if key == "" {
			return ""
		}
		b, err := os.ReadFile(filepath.Join(secrets, filepath.Base(key)))
		if err != nil {
			notes = append(notes, fmt.Sprintf("Secret key %s is not mounted in the api pod yet; type it above to test, it is used once and not saved.", key))
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	pw, tok := in.Password, in.Token
	if pw == "" && p.PasswordKey != "" {
		pw = readKey(p.PasswordKey)
	}
	if tok == "" && p.BearerTokenKey != "" {
		tok = readKey(p.BearerTokenKey)
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: p.InsecureSkipVerify}
	if p.CAFile != "" {
		if pem, err := os.ReadFile(filepath.Join(config.CADir, filepath.Base(p.CAFile))); err != nil {
			notes = append(notes, fmt.Sprintf("CA file %s is not mounted in the api pod yet; testing with the system CAs.", p.CAFile))
		} else {
			pool := x509.NewCertPool()
			pool.AppendCertsFromPEM(pem)
			tlsCfg.RootCAs = pool
		}
	}
	hc := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsCfg},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	auth := func(req *http.Request) {
		switch {
		case tok != "":
			req.Header.Set("Authorization", "Bearer "+tok)
		case p.Username != "":
			req.SetBasicAuth(p.Username, pw)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	checks := make([]connCheck, len(p.WriteURLs)+1)
	var wg sync.WaitGroup
	for i, u := range p.WriteURLs {
		wg.Add(1)
		go func() { defer wg.Done(); checks[i] = checkWrite(ctx, hc, auth, u) }()
	}
	wg.Add(1)
	go func() { defer wg.Done(); checks[len(checks)-1] = checkRead(ctx, hc, auth, p.ReadURL) }()
	wg.Wait()
	ok := 0
	for _, c := range checks {
		if c.OK {
			ok++
		}
	}
	_, _, user := s.canEditSettings(r)
	slog.Info("metrics connection test", "user", user, "ok", ok, "of", len(checks))
	if notes == nil {
		notes = []string{}
	}
	writeJSON(w, map[string]any{"checks": checks, "notes": notes})
}

func describe(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "certificate"):
		return "TLS certificate not trusted: add the CA file (or, in a lab only, skip the check)"
	case strings.Contains(msg, "no such host"):
		return "host name not found"
	case strings.Contains(msg, "connection refused"):
		return "connection refused: nothing listens on that port"
	case strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return "no answer within 8 s (firewall?)"
	}
	return msg
}

func statusDetail(code int, okMsg string) (bool, string) {
	switch {
	case code/100 == 2:
		return true, okMsg
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return false, fmt.Sprintf("reached, but HTTP %d: wrong username, password or token", code)
	case code == http.StatusNotFound:
		return false, "reached, but HTTP 404: check the path"
	case code/100 == 3:
		return false, fmt.Sprintf("HTTP %d redirect: use the final URL", code)
	}
	return false, fmt.Sprintf("reached, but HTTP %d", code)
}

// checkWrite sends an empty remote-write request: a zero-length protobuf,
// snappy-encoded (one 0x00 byte). Nothing is stored.
func checkWrite(ctx context.Context, hc *http.Client, auth func(*http.Request), u string) connCheck {
	c := connCheck{What: "write", URL: u}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader([]byte{0}))
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("Content-Encoding", "snappy")
	req.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")
	auth(req)
	t0 := time.Now()
	resp, err := hc.Do(req)
	c.Ms = time.Since(t0).Milliseconds()
	if err != nil {
		c.Detail = describe(err)
		return c
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	c.Status = resp.StatusCode
	c.OK, c.Detail = statusDetail(resp.StatusCode, "accepts remote write")
	return c
}

func checkRead(ctx context.Context, hc *http.Client, auth func(*http.Request), base string) connCheck {
	c := connCheck{What: "read", URL: base}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?query=1", nil)
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	auth(req)
	t0 := time.Now()
	resp, err := hc.Do(req)
	c.Ms = time.Since(t0).Milliseconds()
	if err != nil {
		c.Detail = describe(err)
		return c
	}
	defer resp.Body.Close()
	c.Status = resp.StatusCode
	var body struct {
		Status string `json:"status"`
	}
	if resp.StatusCode/100 == 2 {
		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) != nil || body.Status != "success" {
			c.Detail = "answers, but not the Prometheus query API: use the base URL, no path"
			return c
		}
	}
	c.OK, c.Detail = statusDetail(resp.StatusCode, "answers queries")
	if c.OK {
		if v := buildVersion(ctx, hc, auth, base); v != "" {
			c.Detail += ", VictoriaMetrics " + v
		}
	}
	return c
}

func buildVersion(ctx context.Context, hc *http.Client, auth func(*http.Request), base string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/status/buildinfo", nil)
	if err != nil {
		return ""
	}
	auth(req)
	resp, err := hc.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var b struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&b) != nil {
		return ""
	}
	return b.Data.Version
}

// ---- Built-in: disk use per copy ----

type vmCopy struct {
	Name      string   `json:"name"`
	DataBytes *float64 `json:"data_bytes"`
	FreeBytes *float64 `json:"free_bytes"`
	Series    *float64 `json:"series"`
	RowsPerS  *float64 `json:"rows_per_s"`
}

// metricsStats reads the built-in VictoriaMetrics' own metrics (vmagent
// scrapes them): data size, free disk, active series and ingest rate.
func (s *Server) metricsStats(w http.ResponseWriter, r *http.Request) {
	if s.Settings != nil && s.Settings.Demo {
		f := func(v float64) *float64 { return &v }
		writeJSON(w, map[string]any{"copies": []vmCopy{
			{Name: "victoriametrics-0", DataBytes: f(148e9), FreeBytes: f(132e9), Series: f(1.02e6), RowsPerS: f(9150)},
			{Name: "victoriametrics-1", DataBytes: f(147e9), FreeBytes: f(133e9), Series: f(1.02e6), RowsPerS: f(9140)},
		}, "sample": true})
		return
	}
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	key := func(l map[string]string) string { return firstNonEmpty(l["pod"], l["instance"], "victoriametrics") }
	qs := map[string]string{
		"data":   `sum by (pod, instance) (vm_data_size_bytes{job!~"vmagent.*"})`,
		"free":   `max by (pod, instance) (vm_free_disk_space_bytes)`,
		"series": `max by (pod, instance) (vm_cache_entries{type="storage/hour_metric_ids"})`,
		"rows":   `sum by (pod, instance) (rate(vm_rows_inserted_total[5m]))`,
	}
	res := map[string]map[string]float64{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	for k, q := range qs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := s.instant(ctx, q, key)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
			}
			res[k] = m
		}()
	}
	wg.Wait()
	names := map[string]bool{}
	for k := range res["data"] {
		names[k] = true
	}
	for k := range res["free"] {
		names[k] = true
	}
	out := []vmCopy{}
	pick := func(m map[string]float64, k string) *float64 {
		if v, ok := m[k]; ok {
			return &v
		}
		return nil
	}
	for _, n := range slices.Sorted(func(yield func(string) bool) {
		for k := range names {
			if !yield(k) {
				return
			}
		}
	}) {
		out = append(out, vmCopy{Name: n, DataBytes: pick(res["data"], n), FreeBytes: pick(res["free"], n), Series: pick(res["series"], n), RowsPerS: pick(res["rows"], n)})
	}
	resp := map[string]any{"copies": out}
	if len(out) == 0 && firstErr != nil {
		resp["error"] = firstErr.Error()
	}
	writeJSON(w, resp)
}
