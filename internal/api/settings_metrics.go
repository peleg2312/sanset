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
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// The metrics database section of the Settings screen. Live, no helm:
//   - no URL: the built-in VictoriaMetrics on the 3 nodes;
//   - a URL: the api reads from it and the collector also writes to it (the
//     built-in keeps getting every write, a safe fallback);
//   - Harvest: exporters the collector scrapes, or the database Harvest
//     already writes to, read only (SANset never writes there).
// A save runs the connection test first and is refused if any check fails.
// Passwords are never stored here: the section names keys of the mounted
// credentials Secret, like a source's password_file.

type metricsView struct {
	Live    config.MetricsLive `json:"live"`    // what runs now
	Saved   bool               `json:"saved"`   // set on this screen
	InUse   string             `json:"in_use"`  // one line: which database
	Harvest string             `json:"harvest"` // one line: where Harvest comes from
	Builtin config.MetricsDB   `json:"builtin"` // copies, retention (Helm values)
	// Replicas: what the freshest-replica check found, one line ("" = not checked).
	Replicas string `json:"replicas,omitempty"`
}

func harvestLine(m config.MetricsLive) string {
	switch h := m.Harvest; {
	case h.URL != "":
		return "Harvest: read from " + h.URL + " (read only)"
	case len(h.Exporters) > 0:
		return fmt.Sprintf("Harvest: %d exporter%s, scraped every minute", len(h.Exporters), plural(len(h.Exporters)))
	case h.SameDB:
		return "Harvest: in SANset's metrics database"
	}
	return "Harvest: not set. Give Harvest's own database so NetApp pages fill"
}

func buildMetricsView(base *config.Config, ov *config.Overlay) metricsView {
	m := ov.Apply(base).Metrics
	if m.Harvest.Exporters == nil {
		m.Harvest.Exporters = []string{}
	}
	return metricsView{Live: m, Saved: ov.Metrics != nil, InUse: m.InUse(), Harvest: harvestLine(m), Builtin: base.API.MetricsDB}
}

func cleanLive(in config.MetricsLive) config.MetricsLive {
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	in.WriteURL = strings.TrimRight(strings.TrimSpace(in.WriteURL), "/")
	in.Harvest.URL = strings.TrimRight(strings.TrimSpace(in.Harvest.URL), "/")
	ex := []string{}
	for _, t := range in.Harvest.Exporters {
		t = strings.TrimPrefix(strings.TrimSpace(t), "http://")
		if t != "" && !slices.Contains(ex, t) {
			ex = append(ex, t)
		}
	}
	in.Harvest.Exporters = ex
	if in.URL == "" {
		in.RemoteAuth = config.RemoteAuth{}
	}
	if in.Harvest.URL == "" {
		in.Harvest.RemoteAuth = config.RemoteAuth{}
	}
	return in
}

func setMetricsSection(ov *config.Overlay, v json.RawMessage, reset bool) (string, error) {
	if reset {
		if ov.Metrics == nil && ov.LegacyPlan == nil {
			return "", nil
		}
		ov.Metrics, ov.LegacyPlan = nil, nil
		return "Metrics database back to config.yaml", nil
	}
	var in config.MetricsLive
	d := json.NewDecoder(bytes.NewReader(v))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return "", fmt.Errorf("metrics: %w", err)
	}
	in = cleanLive(in)
	if err := in.Validate(); err != nil {
		return "", err
	}
	if ov.Metrics != nil && reflect.DeepEqual(*ov.Metrics, in) && ov.LegacyPlan == nil {
		return "", nil
	}
	ov.Metrics, ov.LegacyPlan = &in, nil
	return "Metrics: " + firstNonEmpty(in.URL, "built-in") + "; " + harvestLine(in), nil
}

// ---- Test connection ----

type connCheck struct {
	What   string `json:"what"` // write, read, harvest
	URL    string `json:"url"`
	OK     bool   `json:"ok"`
	Status int    `json:"status"`
	Ms     int64  `json:"ms"`
	Detail string `json:"detail"`
	// Warning passes the test but needs a confirm on the screen before Save.
	Warning string `json:"warning,omitempty"`
}

// typed are credentials typed on the screen: used for one test, never
// stored or logged. Empty: the mounted Secret keys are used.
type typedCreds struct {
	Password        string `json:"password"`
	Token           string `json:"token"`
	HarvestPassword string `json:"harvest_password"`
	HarvestToken    string `json:"harvest_token"`
}

// testMetrics checks a metrics section from this api pod, all reads but
// one empty import (VictoriaMetrics answers 204 and stores nothing).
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
		Live config.MetricsLive `json:"live"`
		typedCreds
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	live := cleanLive(in.Live)
	if err := live.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// The test sends the named keys to the URL: never SANset's own secrets.
	if sc.Base != nil {
		base, err := sc.Base()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		// Sources saved on the screen count too (their passwords are not
		// in config.yaml).
		chk := &config.Overlay{Metrics: &live}
		if data, _, err := sc.Store.Read(r.Context()); err == nil {
			if cur, err := config.ParseOverlay(data); err == nil && cur.Sources != nil {
				b2 := *base
				b2.Sources = append(slices.Clone(base.Sources), *cur.Sources...)
				base = &b2
			}
		}
		if err := config.CheckOverlay(base, chk); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
	}
	checks, notes := s.liveChecks(r.Context(), live, in.typedCreds)
	ok := 0
	for _, c := range checks {
		if c.OK {
			ok++
		}
	}
	_, _, user := s.canEditSettings(r)
	slog.Info("metrics connection test", "user", user, "ok", ok, "of", len(checks))
	writeJSON(w, map[string]any{"checks": checks, "notes": notes})
}

// verifyMetrics is the test a save must pass, with the mounted keys only.
func (s *Server) verifyMetrics(ctx context.Context, m config.MetricsLive) error {
	if s.Settings != nil && s.Settings.Demo {
		return nil
	}
	checks, notes := s.liveChecks(ctx, m, typedCreds{})
	var bad []string
	for _, c := range checks {
		if !c.OK {
			bad = append(bad, c.URL+": "+c.Detail)
		}
	}
	bad = append(bad, notes...) // a key or CA the pods cannot read would fail at run time
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("not saved, test failed: %s", strings.Join(bad, "; "))
}

func (s *Server) liveChecks(ctx context.Context, m config.MetricsLive, typed typedCreds) ([]connCheck, []string) {
	notes := []string{}
	out := []connCheck{}
	if s.Settings != nil && s.Settings.Demo {
		why := "not tested: the demo runs in your browser with no network"
		if m.URL != "" {
			out = append(out, connCheck{What: "write", URL: m.URL, Detail: why},
				connCheck{What: "read", URL: m.URL, Detail: why, Warning: "Demo: a real test shows here how much SANset history the database has. " + historyWarning(1)})
		}
		if m.Harvest.URL != "" {
			out = append(out, connCheck{What: "harvest", URL: m.Harvest.URL, Detail: why})
		}
		for _, t := range m.Harvest.Exporters {
			out = append(out, connCheck{What: "harvest", URL: t, Detail: why})
		}
		return out, notes
	}
	secrets := "/etc/sanset/secrets"
	if s.Settings != nil && s.Settings.Base != nil {
		if base, err := s.Settings.Base(); err == nil && base.API.Settings.SecretsDir != "" {
			secrets = base.API.Settings.SecretsDir
		}
	}
	client := func(a config.RemoteAuth, pw, tok string) (*http.Client, func(*http.Request)) {
		readKey := func(key string) string {
			if key == "" {
				return ""
			}
			b, err := os.ReadFile(filepath.Join(secrets, filepath.Base(key)))
			if err != nil {
				notes = append(notes, fmt.Sprintf("Secret key %s is not mounted yet: add it to the credentials Secret.", key))
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		if pw == "" {
			pw = readKey(a.PasswordKey)
		}
		if tok == "" {
			tok = readKey(a.BearerTokenKey)
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: a.InsecureSkipVerify}
		if a.CAFile != "" {
			if pem, err := os.ReadFile(filepath.Join(config.CADir, filepath.Base(a.CAFile))); err != nil {
				notes = append(notes, fmt.Sprintf("CA file %s is not mounted yet; testing with the system CAs.", a.CAFile))
			} else {
				pool := x509.NewCertPool()
				pool.AppendCertsFromPEM(pem)
				tlsCfg.RootCAs = pool
			}
		}
		hc := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsCfg},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		return hc, func(req *http.Request) {
			switch {
			case tok != "":
				req.Header.Set("Authorization", "Bearer "+tok)
			case a.Username != "":
				req.SetBasicAuth(a.Username, pw)
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var fns []func() connCheck
	if m.URL != "" {
		hc, auth := client(m.RemoteAuth, typed.Password, typed.Token)
		fns = append(fns, func() connCheck { return checkImport(ctx, hc, auth, m.URL, m.WriteURL) },
			func() connCheck { return checkRead(ctx, hc, auth, m.URL) })
	}
	if m.Harvest.URL != "" {
		hc, auth := client(m.Harvest.RemoteAuth, typed.HarvestPassword, typed.HarvestToken)
		fns = append(fns, func() connCheck { return checkHarvestDB(ctx, hc, auth, m.Harvest.URL) })
	}
	if len(m.Harvest.Exporters) > 0 {
		hc := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil}}
		for _, t := range m.Harvest.Exporters {
			fns = append(fns, func() connCheck { return checkExporter(ctx, hc, t) })
		}
	}
	checks := make([]connCheck, len(fns))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, f := range fns {
		wg.Add(1)
		go func() {
			defer logx.Recover("settings_metrics:296")
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			checks[i] = f()
		}()
	}
	wg.Wait()
	return checks, notes
}

// checkImport sends an empty Prometheus text import: nothing is stored.
func checkImport(ctx context.Context, hc *http.Client, auth func(*http.Request), base, writeURL string) connCheck {
	c := connCheck{What: "write", URL: base}
	wb := metrics.WriteTarget(base, writeURL) // a cluster's /select/ URL writes on /insert/; write_url when vminsert is elsewhere
	if wb != strings.TrimRight(base, "/") {
		c.URL = wb
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wb+"/api/v1/import/prometheus", strings.NewReader(""))
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	req.Header.Set("Content-Type", "text/plain")
	auth(req)
	t0 := time.Now()
	resp, err := hc.Do(req)
	c.Ms = time.Since(t0).Milliseconds()
	if err != nil {
		c.Detail = describe(err) + noWriteURLHint(base, writeURL)
		return c
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	c.Status = resp.StatusCode
	c.OK, c.Detail = statusDetail(resp.StatusCode, "takes writes")
	c.Detail += answerText(resp.StatusCode, msg)
	if !c.OK {
		c.Detail += noWriteURLHint(base, writeURL)
	}
	return c
}

// noWriteURLHint: a cluster read URL with no write_url assumes vminsert is on
// the same host and port; when the test fails, say where to set the other.
func noWriteURLHint(base, writeURL string) string {
	if writeURL != "" || metrics.WriteBase(base) == strings.TrimRight(base, "/") {
		return ""
	}
	return " (cluster read URL: if vminsert is on another host or port, set the write URL, e.g. http://vminsert:8480)"
}

// answerText is the server's own words for a refused test call (" : ..."),
// e.g. VictoriaMetrics' 400 'unsupported path requested', with a hint for
// a cluster URL. "" for a 2xx.
func answerText(code int, b []byte) string {
	if code/100 == 2 {
		return ""
	}
	var e struct {
		Error string `json:"error"`
	}
	msg := strings.Join(strings.Fields(string(b)), " ")
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	if strings.HasPrefix(msg, "<") { // a proxy's HTML page says nothing more than the code
		msg = ""
	}
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	out := ""
	if msg != "" {
		out = ": " + msg
	}
	if strings.Contains(msg, "unsupported path") {
		out += ". A VictoriaMetrics cluster: give vmselect's .../select/<tenant>/prometheus behind a vmauth that also routes /insert/ to vminsert"
	}
	return out
}

// checkHarvestDB asks Harvest's database, read only, how many LUNs it has.
func checkHarvestDB(ctx context.Context, hc *http.Client, auth func(*http.Request), base string) connCheck {
	c := connCheck{What: "harvest", URL: base}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?query="+url.QueryEscape("count(last_over_time(lun_labels[2h]))"), nil)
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
	if c.OK, c.Detail = statusDetail(resp.StatusCode, ""); !c.OK {
		return c
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) != nil || body.Status != "success" {
		c.OK, c.Detail = false, "answers, but not the Prometheus query API: use the base URL, no path"
		return c
	}
	n := "0"
	if len(body.Data.Result) > 0 {
		n, _ = body.Data.Result[0].Value[1].(string)
	}
	if n == "0" || n == "" {
		c.OK, c.Detail = false, "No NetApp LUNs found in this database. Is it Harvest's?"
		if p := harvestDBPrefix(ctx, hc, auth, base); p != "" {
			c.Detail = p
		}
	} else {
		c.Detail = "found lun_labels for " + n + " LUNs"
		total, _ := strconv.Atoi(n)
		if lc, err := harvestDBLabels(ctx, hc, auth, base, total); err == nil {
			c.Warning = harvestLabelWarning(lc)
		}
	}
	return c
}

// checkExporter reads one Harvest exporter's /metrics.
func checkExporter(ctx context.Context, hc *http.Client, target string) connCheck {
	c := connCheck{What: "harvest", URL: target}
	t0 := time.Now()
	s, _, err := metrics.ScrapeExporter(ctx, hc, target, t0)
	c.Ms = time.Since(t0).Milliseconds()
	bl := (*metrics.BadLines)(nil)
	if errors.As(err, &bl) {
		err = nil // the good lines are read; the bad ones are named below
	}
	if err != nil {
		c.Detail = describe(err)
		return c
	}
	luns := 0
	var lunLabelSets []map[string]string
	prefixed := map[string]int{}
	for _, x := range s {
		if x.Name == "lun_labels" {
			luns++
			l := make(map[string]string, len(x.Labels))
			for _, y := range x.Labels {
				l[y.Name] = y.Value
			}
			lunLabelSets = append(lunLabelSets, l)
		} else if strings.HasSuffix(x.Name, "_lun_labels") {
			prefixed[x.Name]++
		}
	}
	c.OK, c.Status = true, http.StatusOK
	if luns == 0 {
		c.Detail = fmt.Sprintf("%d samples, no lun_labels yet", len(s))
		c.Warning = "No NetApp LUNs from this exporter yet. Harvest's Rest poller runs hourly: test again later."
		if p := harvestPrefixDetail(prefixed); p != "" {
			c.Warning = p
		}
	} else {
		c.Detail = fmt.Sprintf("%d samples, lun_labels for %d LUNs", len(s), luns)
		c.Warning = harvestLabelWarning(exporterLabelCounts(lunLabelSets))
	}
	if bl != nil && c.Warning == "" {
		c.Warning = bl.Error()
	}
	return c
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
	if !c.OK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		c.Detail += answerText(resp.StatusCode, msg)
	}
	if c.OK {
		if v := buildVersion(ctx, hc, auth, base); v != "" {
			c.Detail += ", " + v
		}
		// A warning, not a failure: short queries work, so some pages do.
		c.Warning = strings.TrimSpace(checkBigQuery(ctx, hc, auth, base) + " " + checkHistory(ctx, hc, auth, base, time.Now()))
	}
	return c
}

// bigQueryLen is the length of the test query: more than VictoriaMetrics'
// default -search.maxQueryLen (16384 bytes), less than the 262144 SANset
// needs. SANset's own queries name hundreds of VMs or devices and run
// over 16 KB on a large estate.
const bigQueryLen = 20000

// checkBigQuery asks a query the way SANset does (POST
// /api/v1/query_range, a long selector) and returns why it was refused, ""
// when it was answered. A database with the default flags answers
// `query=1` but refuses the VM, LUN and heatmap pages with "too long
// query" (VictoriaMetrics v1.158.0: 400 JSON, measured); a proxy that only
// lets GET through answers 405.
func checkBigQuery(ctx context.Context, hc *http.Client, auth func(*http.Request), base string) string {
	sel := "sanset_test_query_len{vm=~\"" + strings.Repeat("x", bigQueryLen) + "\"}"
	now := time.Now().Unix()
	v := url.Values{"query": {sel}, "start": {strconv.FormatInt(now-300, 10)}, "end": {strconv.FormatInt(now, 10)}, "step": {"300s"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/query_range", strings.NewReader(v.Encode()))
	if err != nil {
		return err.Error()
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	auth(req)
	resp, err := hc.Do(req)
	if err != nil {
		return "A long query (as SANset's pages send) got no answer: " + describe(err) + "."
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	_ = json.Unmarshal(b, &body)
	switch {
	case resp.StatusCode/100 == 2 && body.Status == "success":
		return ""
	case strings.Contains(body.Error, "maxQueryLen"):
		return "Answers short queries but refuses SANset's long ones (" + body.Error + "): the VM, LUN and heatmap pages will fail. Start it with -search.maxQueryLen=262144 and the other flags in docs/deploy.md."
	case resp.StatusCode == http.StatusMethodNotAllowed:
		return "Refuses POST queries (HTTP 405): SANset sends its queries as POST, as Grafana does; allow POST to /api/v1/query_range."
	case resp.StatusCode == http.StatusRequestEntityTooLarge || resp.StatusCode == http.StatusRequestURITooLong:
		return fmt.Sprintf("A proxy refuses SANset's long queries (HTTP %d): allow request bodies of 256 KB.", resp.StatusCode)
	}
	if ok, d := statusDetail(resp.StatusCode, ""); !ok {
		return "A long query (as SANset's pages send) was refused, " + d + answerText(resp.StatusCode, b) + "."
	}
	return "A long query (as SANset's pages send) was refused" + answerText(400, b) + "."
}

// historyDays is how many 'Normal' needs (the 3-day baseline floor).
const historyDays = 3

func historyWarning(days int) string {
	return fmt.Sprintf("This database has %d day%s of SANset history. 'Normal' needs %d days; slow-VM checks use the plain ms limit until then.",
		days, plural(days), historyDays)
}

// checkHistory reads the oldest SANset sample of the last 28 days, one
// cheap query over the few sanset_pull_duration_seconds series (one per
// source instance). It warns when there is less than 3 days of history;
// it never blocks a save.
func checkHistory(ctx context.Context, hc *http.Client, auth func(*http.Request), base string, now time.Time) string {
	q := "min(tfirst_over_time(sanset_pull_duration_seconds[28d]))"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?query="+url.QueryEscape(q), nil)
	if err != nil {
		return ""
	}
	auth(req)
	resp, err := hc.Do(req)
	if err != nil {
		return "Could not read SANset history here (" + describe(err) + "). " + historyWarning(0)
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if resp.StatusCode/100 != 2 || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) != nil || body.Status != "success" {
		return "Could not read SANset history here (needs VictoriaMetrics). " + historyWarning(0)
	}
	days := 0
	if len(body.Data.Result) > 0 {
		v, _ := body.Data.Result[0].Value[1].(string)
		if t, err := strconv.ParseFloat(v, 64); err == nil && t > 0 {
			days = int(now.Sub(time.Unix(int64(t), 0)) / (24 * time.Hour))
		}
	}
	if days >= historyDays {
		return ""
	}
	return historyWarning(days)
}

// buildVersion names the database and its version, "" when unknown.
// VictoriaMetrics answers /api/v1/status/buildinfo with a fixed
// Prometheus-compatible version and nothing else ({"version":"2.24.0"},
// v1.158.0 measured), so that number is not its version: its own is
// vm_app_version{short_version} on /metrics (empty in a build without
// version flags; not reachable through vmauth or a cluster /select/ path).
// Prometheus also sends revision and branch.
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
			Version  string `json:"version"`
			Revision string `json:"revision"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&b) != nil || b.Data.Version == "" {
		return ""
	}
	if b.Data.Revision != "" {
		return "Prometheus " + b.Data.Version
	}
	if strings.HasPrefix(b.Data.Version, "v1.") { // a fake or a future VictoriaMetrics that tells its own
		return "VictoriaMetrics " + b.Data.Version
	}
	if v := vmAppVersion(ctx, hc, auth, base); v != "" {
		return "VictoriaMetrics " + v
	}
	return "VictoriaMetrics"
}

// vmAppVersion reads short_version of vm_app_version from base's /metrics.
func vmAppVersion(ctx context.Context, hc *http.Client, auth func(*http.Request), base string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/metrics", nil)
	if err != nil {
		return ""
	}
	auth(req)
	resp, err := hc.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "vm_app_version{") {
			continue
		}
		_, v, ok := strings.Cut(line, `short_version="`)
		if v, _, ok2 := strings.Cut(v, `"`); ok && ok2 {
			return v
		}
	}
	return ""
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
			defer logx.Recover("settings_metrics:584")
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

// MetricsRoutes is where s.Metrics sends queries; ApplyConfig sets it from
// the metrics section (external VictoriaMetrics, Harvest's own database).
func (s *Server) MetricsRoutes() *metrics.Routes { return &s.metricsRoutes }

func (s *Server) applyMetricsLive(c *config.Config) {
	m := c.Metrics
	s.metricsMu.Lock()
	defer s.metricsMu.Unlock()
	stamp := config.FileStamp(m) // a rotated CA file builds the clients again
	if s.metricsLive != nil && reflect.DeepEqual(*s.metricsLive, m) && s.metricsStamp == stamp {
		return
	}
	s.metricsLive, s.metricsStamp = &m, stamp
	dir := c.API.Settings.SecretsDir
	var main, harvest *metrics.VMClient
	if m.URL != "" {
		q, err := metrics.NewVMClient(m.URL, m.Read(dir))
		if err != nil {
			slog.Error("external VictoriaMetrics: reading the built-in", "url", m.URL, "err", err)
		} else {
			q.MaxConcurrent = metrics.ExternalMaxConcurrentQueries
			main = q
		}
	}
	if m.Harvest.URL != "" {
		q, err := metrics.NewVMClient(m.Harvest.URL, m.Harvest.Read(dir))
		if err != nil {
			slog.Error("harvest database: not read", "url", m.Harvest.URL, "err", err)
		} else {
			q.MaxConcurrent = metrics.ExternalMaxConcurrentQueries
			harvest = q
		}
	}
	s.metricsRoutes.Set(main, harvest)
	slog.Info("metrics database", "in_use", m.InUse(), "harvest", harvestLine(m))
}
