package ontaprest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// What a NetApp address is. The user gives an address and an account;
// SANset finds out which of these answers there (Detect).
const (
	KindONTAP   = "ontap"   // a cluster's management LIF: /api/cluster
	KindAIQUM   = "aiqum"   // Active IQ Unified Manager / OCUM 9.x: /api/datacenter/..., /api/gateways
	KindConsole = "console" // NetApp Console (BlueXP) agent, private or restricted mode: /occm/api/...
	KindHarvest = "harvest" // a Harvest exporter: /metrics with Harvest series
)

const (
	pathUMClusters   = "/api/datacenter/cluster/clusters"
	pathUMGateways   = "/api/gateways"
	pathUMEvents     = "/api/management-server/events"
	pathConsoleWEs   = "/occm/api/onprem/working-environments"
	pathConsoleVols  = "/occm/api/onprem/volumes"
	pathConsoleAbout = "/occm/api/occm/system/about"
)

// Detected is what an address turned out to be.
type Detected struct {
	Kind    string
	Version string // the product's version when it says (ONTAP, Console)
	Why     string // the call that told
}

// KindName is the plain name of a kind (Settings, probe).
func KindName(k string) string {
	switch k {
	case KindONTAP:
		return "ONTAP cluster"
	case KindAIQUM:
		return "Active IQ Unified Manager (OCUM)"
	case KindConsole:
		return "NetApp Console agent"
	case KindHarvest:
		return "Harvest exporter"
	}
	return k
}

// errUnknown: nothing NetApp answered at the address.
var errUnknown = errors.New("no ONTAP, Unified Manager, Console or Harvest API answers at this address")

// Detect asks, cheapest first, which NetApp API the address has: ONTAP's
// /api/cluster, Unified Manager's cluster list, Console's about page, a
// Harvest exporter's /metrics. One to four small GETs; src.ONTAP.Kind skips it.
func Detect(ctx context.Context, src config.Source, transport http.RoundTripper) (Detected, error) {
	if k := src.ONTAP.Kind; k != "" && k != "auto" {
		return Detected{Kind: k, Why: "set in config (ontap.kind)"}, nil
	}
	var errs []error
	// ONTAP.
	if c, err := newKind(src, transport, KindONTAP); err == nil {
		cl, _, err := c.ReadCluster(ctx)
		if err == nil && cl.Name != "" {
			return Detected{Kind: KindONTAP, Version: cl.Version.Full, Why: "GET /api/cluster names cluster " + cl.Name}, nil
		}
		if err != nil {
			if isAuthErr(err) {
				return Detected{}, err // an account problem: say it, don't guess on
			}
			errs = append(errs, err)
		}
	}
	// Unified Manager.
	if c, err := newKind(src, transport, KindAIQUM); err == nil {
		var p page[json.RawMessage]
		err := c.http.GetJSON(ctx, pathUMClusters+"?max_records=1&fields=name", &p)
		if err == nil && (p.NumRecords > 0 || p.Records != nil) {
			return Detected{Kind: KindAIQUM, Why: "GET " + pathUMClusters + " answers"}, nil
		}
		if err != nil {
			if isAuthErr(err) {
				return Detected{}, err
			}
			errs = append(errs, err)
		}
	}
	// Console agent.
	if c, err := newKind(src, transport, KindConsole); err == nil {
		var about map[string]any
		err := c.http.GetJSON(ctx, pathConsoleAbout, &about)
		if err == nil && len(about) > 0 {
			return Detected{Kind: KindConsole, Version: anyString(about, "version", "occmVersion", "agentVersion"), Why: "GET " + pathConsoleAbout + " answers"}, nil
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	// Harvest exporter.
	if ss, _, err := metrics.ScrapeExporter(ctx, plainHTTP(src, transport), src.URL, time.Now()); err == nil || len(ss) > 0 {
		for _, s := range ss {
			if strings.HasSuffix(s.Name, "_labels") || strings.HasPrefix(s.Name, "metadata_") {
				return Detected{Kind: KindHarvest, Why: "GET /metrics has Harvest series"}, nil
			}
		}
	} else {
		errs = append(errs, err)
	}
	return Detected{}, fmt.Errorf("%w: %v", errUnknown, errors.Join(errs...))
}

// plainHTTP is a plain client for a Harvest exporter's /metrics.
func plainHTTP(src config.Source, transport http.RoundTripper) *http.Client {
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		if src.InsecureSkipVerify {
			t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the user's own setting
		}
		transport = t
	}
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

// anyString is the first of keys that holds a string (or number) in m.
func anyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64:
			return fmt.Sprint(v)
		case map[string]any:
			if s := anyString(v, "full", "name", "value"); s != "" {
				return s
			}
		}
	}
	return ""
}

// isAuthErr: the account was refused (401/403) or sign-ins are on hold.
func isAuthErr(err error) bool {
	var se *httpx.StatusError
	if errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
		return true
	}
	return httpx.IsAuthPaused(err)
}

func errorsAs(err error, target any) bool { return err != nil && errors.As(err, target) }
