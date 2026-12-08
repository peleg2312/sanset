package incidents

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"sort"
	"strings"
	"time"
)

// GrafanaAlert is one alert of a Grafana webhook contact point message
// (Grafana-managed alerting; the Alertmanager webhook has the same fields).
type GrafanaAlert struct {
	Status       string            `json:"status"` // firing | resolved
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
	ValueString  string            `json:"valueString"`
}

type grafanaMsg struct {
	Status string         `json:"status"`
	Alerts []GrafanaAlert `json:"alerts"`
}

// MaxAlerts bounds one webhook message.
const MaxAlerts = 1000

// ParseGrafana reads a webhook message (at most 4 MiB, MaxAlerts alerts).
func ParseGrafana(r io.Reader) ([]GrafanaAlert, error) {
	var m grafanaMsg
	if err := json.NewDecoder(io.LimitReader(r, 4<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("not a Grafana webhook message: %w", err)
	}
	if m.Alerts == nil {
		return nil, errors.New("not a Grafana webhook message: no alerts")
	}
	if len(m.Alerts) > MaxAlerts {
		m.Alerts = m.Alerts[:MaxAlerts]
	}
	return m.Alerts, nil
}

// Fingerprint is the alert's identity: Grafana's own, else a hash of its labels.
func (a GrafanaAlert) Key() string {
	if a.Fingerprint != "" {
		return "grafana:" + a.Fingerprint
	}
	keys := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := fnv.New64a()
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\x00", k, a.Labels[k])
	}
	return fmt.Sprintf("grafana:%016x", h.Sum64())
}

// Signal is the alert as a signal, without its elements (the API maps the
// labels to topology objects).
func (a GrafanaAlert) Signal(now time.Time) Signal {
	name := cmp.Or(a.Labels["alertname"], "Grafana alert")
	title := cmp.Or(a.Annotations["summary"], name)
	if title != name && !strings.Contains(title, name) {
		title = name + ": " + title
	}
	sev := "warn"
	switch strings.ToLower(cmp.Or(a.Labels["severity"], a.Labels["priority"])) {
	case "critical", "crit", "high", "p1", "page", "error":
		sev = "crit"
	case "info", "low", "none":
		sev = "info"
	}
	s := Signal{Key: a.Key(), Source: SrcGrafana, Title: clip(title, 200), Detail: clip(cmp.Or(a.Annotations["description"], a.ValueString), 400),
		Severity: sev, Start: a.StartsAt.UTC(), Labels: a.Labels}
	if s.Start.IsZero() || s.Start.After(now) {
		s.Start = now
	}
	if strings.EqualFold(a.Status, "resolved") {
		e := a.EndsAt
		if e.IsZero() || e.Year() < 2000 || e.After(now) {
			e = now
		}
		e = e.UTC() // one zone in the state, whatever offset Grafana wrote
		s.End = &e
	}
	return s
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
