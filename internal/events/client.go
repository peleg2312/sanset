package events

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Store is where SANset reads the event stream. Both reads are bounded: at
// most limit rows come back, whatever the log volume.
type Store interface {
	// Events returns the lines that can be storage events (EventsFilter)
	// between start and end, at most limit.
	Events(ctx context.Context, start, end time.Time, limit int) ([]Line, error)
	// Templates returns the log lines between start and end grouped by
	// source, app and message with numbers collapsed, each with its count
	// and one raw sample, the most frequent first, at most limit rows.
	Templates(ctx context.Context, start, end time.Time, limit int) ([]Line, error)
}

// EventsFilter is the substrings (any case) of lines that may be storage
// events: only these lines leave VictoriaLogs. A regexp filter, not word
// filters, because NX-OS mnemonics run words together (IF_DOWN_LINK_FAILURE).
var EventsFilter = []string{
	"QUEUE FULL", "TASK SET FULL", "D:0x28", "D:0x8 ", "Valid sense data", "Failed: H:", "to dead", "pathstate.dead", "marked as dead",
	"redundancy", "All Paths Down", ".apd.", "permanently inaccessible", "permanentloss", "Lost access to volume",
	"%PMON", "port monitor", "portguard", "LINK_FAILURE", "Link failure", "loss of sync", "loss of signal", "IF_DOWN", "IF_ERRDIS",
	"credit loss", "CREDIT_LOSS", "FPIN", "congestion notification", "%ZONE", "SDC disconnected",
	// ESXi host-side causes (aborts, thin pool space, VMFS heartbeat, reservations): lines the
	// words above miss (no "Failed: H:" or sense data in them).
	"state in doubt", "Power-on Reset", "Cancelled from device layer", "D:0x18", "reservation conflict",
	"thinprov", "space allocation failed", "ATS Miscompare", "HB at offset", "vmfs.heartbeat", "restored access to volume",
}

// Noise is failed commands every ESXi host logs all day and nobody acts on:
// the host asks a device for a page or ATA pass-through it does not support
// (0x85, 0x4d, 0x1a, 0x12, 0x9e, 0xa3) and gets ILLEGAL REQUEST back.
var Noise = regexp.MustCompile(`Cmd\(0x[0-9a-f]+\) 0x(85|4d|1a|12|9e|a3),`)

// EventsQuery is the LogsQL query for Events.
func EventsQuery() string {
	parts := make([]string, len(EventsFilter))
	for i, w := range EventsFilter {
		parts[i] = regexp.QuoteMeta(w)
	}
	return "~" + strconv.Quote("(?i)"+strings.Join(parts, "|")) + " !~" + strconv.Quote(Noise.String()) + " | fields _time, _msg, hostname, app_name, sanset_src"
}

// TemplatesQuery is the LogsQL query for Templates: numbers collapsed in
// VictoriaLogs (collapse_nums), counted there, so only the top rows travel.
func TemplatesQuery(limit int) string {
	return fmt.Sprintf(`* | copy _msg as raw | replace_regexp ("\\b([HDP]):0x", "$1:sc") at _msg | collapse_nums at _msg | stats by (sanset_src, app_name, _msg) count() hits, any(raw) sample | sort by (hits desc) | limit %d`, limit)
}

// LogsQL reads a VictoriaLogs (or anything that serves its query API:
// /select/logsql/query, JSON lines). Read-only.
type LogsQL struct {
	URL     string
	Client  *http.Client
	Auth    func(*http.Request)
	Timeout time.Duration // per query; default 30 s
}

// Read is how to reach VictoriaLogs.
type Read struct {
	URL                string
	Username           string
	PasswordFile       string
	BearerTokenFile    string
	CAFile             string
	InsecureSkipVerify bool
}

// NewLogsQL builds the client. Credentials are read on each call, so a
// rotated Secret applies at once.
func NewLogsQL(r Read) (*LogsQL, error) {
	if r.URL == "" {
		return nil, errors.New("events: no url")
	}
	c := &LogsQL{URL: strings.TrimRight(r.URL, "/"), Client: &http.Client{Transport: &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 4}}}
	if r.CAFile != "" || r.InsecureSkipVerify {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: r.InsecureSkipVerify}
		if r.CAFile != "" {
			pem, err := os.ReadFile(r.CAFile)
			if err != nil {
				return nil, fmt.Errorf("events: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("events: no certificates in %s", r.CAFile)
			}
			cfg.RootCAs = pool
		}
		c.Client.Transport = &http.Transport{Proxy: nil, TLSClientConfig: cfg, MaxIdleConnsPerHost: 4}
	}
	switch {
	case r.BearerTokenFile != "":
		f := r.BearerTokenFile
		c.Auth = func(req *http.Request) {
			b, _ := os.ReadFile(f)
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
		}
	case r.Username != "":
		u, f := r.Username, r.PasswordFile
		c.Auth = func(req *http.Request) {
			b, _ := os.ReadFile(f)
			req.SetBasicAuth(u, strings.TrimRight(string(b), "\r\n"))
		}
	}
	return c, nil
}

// Events implements Store.
func (c *LogsQL) Events(ctx context.Context, start, end time.Time, limit int) ([]Line, error) {
	return c.query(ctx, EventsQuery(), start, end, limit)
}

// Templates implements Store.
func (c *LogsQL) Templates(ctx context.Context, start, end time.Time, limit int) ([]Line, error) {
	return c.query(ctx, TemplatesQuery(limit), start, end, limit)
}

// maxLineBytes caps one JSON row (a runaway line must not hold the reader).
const maxLineBytes = 64 << 10

func (c *LogsQL) query(ctx context.Context, q string, start, end time.Time, limit int) ([]Line, error) {
	to := c.Timeout
	if to == 0 {
		to = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	form := url.Values{"query": {q}, "start": {start.UTC().Format(time.RFC3339)}, "end": {end.UTC().Format(time.RFC3339)}, "limit": {strconv.Itoa(limit)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/select/logsql/query", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.Auth != nil {
		c.Auth(req)
	}
	hc := c.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("victorialogs: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("victorialogs: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return ReadRows(resp.Body, limit)
}

// ReadRows reads VictoriaLogs' JSON lines answer (stops after limit rows).
func ReadRows(r io.Reader, limit int) ([]Line, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	var out []Line
	for sc.Scan() && len(out) < limit {
		var row map[string]string
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			continue // one bad row is skipped, not the answer
		}
		l := Line{Host: row["hostname"], App: row["app_name"], Src: row["sanset_src"], Msg: row["_msg"], Sample: row["sample"]}
		if t, err := time.Parse(time.RFC3339Nano, row["_time"]); err == nil {
			l.Time = t
		}
		if h, err := strconv.Atoi(row["hits"]); err == nil {
			l.Hits = h
		}
		out = append(out, l)
	}
	if err := sc.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return out, err
	}
	return out, nil
}
