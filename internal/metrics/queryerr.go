package metrics

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

// A refused query, in words a page can show. VictoriaMetrics answers a
// query over one of its limits with HTTP 422 (400 for -search.maxQueryLen)
// and a JSON error of 300+ characters naming index partitions and tag
// filters; pages printed it whole. vmauth and proxies answer with plain
// text or HTML, which the JSON decoder turned into "invalid character '<'".
// Texts are VictoriaMetrics v1.158's own (docs/versions.md, Vendor behaviour).

// answerError reads a non-200 answer of base: the database's own reason.
func answerError(base string, status int, body io.Reader) error {
	b, _ := io.ReadAll(io.LimitReader(body, 16<<10))
	var e struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return limitError(hostOf(base), status, e.Error)
	}
	text := strings.Join(strings.Fields(string(b)), " ")
	if strings.HasPrefix(strings.ToLower(text), "<") { // an HTML page: a proxy or a login portal
		return fmt.Errorf("metrics: HTTP %d from %s: a web page, not the Prometheus query API (a proxy or a wrong URL?)", status, hostOf(base))
	}
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	hint := ""
	switch {
	case status == 404 || strings.Contains(text, "unsupported path"):
		hint = " (check the metrics URL path: a VictoriaMetrics cluster reads on vmselect's /select/<tenant>/prometheus)"
	case status == 405:
		hint = " (a proxy in front of the metrics database refuses POST queries)"
	case status == 413:
		hint = " (a proxy in front of the metrics database caps the request size)"
	}
	if text == "" {
		return fmt.Errorf("metrics: HTTP %d from %s with an empty answer (no reason)%s", status, hostOf(base), hint)
	}
	return fmt.Errorf("metrics: HTTP %d from %s: %s%s", status, hostOf(base), text, hint)
}

var (
	reExceeds    = regexp.MustCompile(`matching timeseries exceeds (\d+)`)
	reFlagValue  = regexp.MustCompile(`-search\.(max[A-Za-z]+)=(\d+)`)
	reQueryBytes = regexp.MustCompile(`got (\d+) bytes`)
)

// limitError names the VictoriaMetrics limit a query hit, the flag to raise
// on host, and keeps the original text short. Other errors pass through.
func limitError(host string, status int, msg string) error {
	flag, n := "", ""
	if m := reFlagValue.FindStringSubmatch(msg); m != nil {
		flag, n = m[1], m[2]
	}
	switch {
	case strings.Contains(msg, "matching timeseries exceeds") || strings.Contains(msg, "maxUniqueTimeseries"):
		if m := reExceeds.FindStringSubmatch(msg); m != nil {
			n = m[1]
		}
		return &LimitError{Host: host, Flag: "maxUniqueTimeseries", Limit: n, Status: status,
			What: "the query matches more than " + orSome(n) + " series"}
	case strings.Contains(msg, "maxSamplesPerQuery"):
		return &LimitError{Host: host, Flag: "maxSamplesPerQuery", Limit: n, Status: status,
			What: "the query reads more than " + orSome(n) + " samples"}
	case strings.Contains(msg, "maxQueryLen"):
		what := "too long query"
		if m := reQueryBytes.FindStringSubmatch(msg); m != nil {
			what = "too long query: " + m[1] + " bytes, over " + orSome(n)
		}
		return &LimitError{Host: host, Flag: "maxQueryLen", Limit: n, Status: status, What: what}
	case strings.Contains(msg, "maxPointsPerTimeseries"):
		return &LimitError{Host: host, Flag: "maxPointsPerTimeseries", Status: status,
			What: "the chart asks for more points per line than the database allows"}
	case strings.Contains(msg, "maxSeries"):
		return &LimitError{Host: host, Flag: "maxSeries", Limit: n, Status: status,
			What: "the series list is longer than " + orSome(n)}
	case strings.Contains(msg, "maxQueryDuration") || strings.Contains(msg, "request timeout reached"):
		return &LimitError{Host: host, Flag: "maxQueryDuration", Status: status,
			What: "the query ran out of time"}
	case flag != "":
		return &LimitError{Host: host, Flag: flag, Limit: n, Status: status, What: "the query is over a limit"}
	}
	if msg == "" {
		return fmt.Errorf("metrics: HTTP %d from %s without a reason", status, host)
	}
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	if status/100 != 2 {
		return fmt.Errorf("metrics: HTTP %d: %s", status, msg)
	}
	return fmt.Errorf("metrics: %s", msg)
}

func orSome(n string) string {
	if n == "" {
		return "its limit"
	}
	return n
}

// LimitError is a query VictoriaMetrics refused because of one of its
// -search.* limits.
type LimitError struct {
	Host, Flag, Limit, What string
	Status                  int
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("metrics database %s refused the query (HTTP %d): %s (VictoriaMetrics -search.%s); raise -search.%s there or narrow the page's filter",
		e.Host, e.Status, e.What, e.Flag, e.Flag)
}

func hostOf(base string) string {
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		return u.Host
	}
	return base
}
