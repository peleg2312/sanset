package api

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// collectorSourceError is one entry of the collector's GET /sources/errors
// (metrics.SourceError): the last failed or partial cycle of a source.
type collectorSourceError struct {
	Source, Instance string
	Error            string
	At, Since        time.Time
	Fails            int
	Partial          bool
}

// sourceErrors asks the active collector why sources fail. Best effort: a
// collector that cannot be reached (or an older one without the endpoint)
// leaves the Sources page as it was, with the pull metrics only.
func (s *Server) sourceErrors(ctx context.Context) map[string]collectorSourceError {
	if s.CollectorURL == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var list []collectorSourceError
	if err := s.collectorGet(ctx, "/sources/errors", nil, &list); err != nil {
		slog.Debug("source errors from the collector", "err", err)
		return nil
	}
	out := make(map[string]collectorSourceError, len(list))
	for _, e := range list {
		out[e.Source+"/"+e.Instance] = e
	}
	return out
}

// applySourceError puts the collector's last error on a status row.
func applySourceError(st *SourceStatus, e collectorSourceError) {
	st.LastError = e.Error
	if !e.At.IsZero() {
		t := e.At.Unix()
		st.LastErrorAt = &t
	}
	if !e.Since.IsZero() {
		t := e.Since.Unix()
		st.FailingSince = &t
	}
	st.Partial = e.Partial
	st.Hint = errorHint(st.Type, e.Error)
}

// errorHint says in plain words what an error means and what to fix. The
// texts follow what Go's net/http and crypto/tls return (dial errors,
// x509 errors, timeouts) and the vendors' own status codes.
func errorHint(typ, msg string) string {
	m := strings.ToLower(msg)
	who := map[string]string{"aria": "Aria", "unisphere": "Unisphere", "mds": "the switch (NX-API)", "ucs": "UCS Central",
		"powerflex": "the PowerFlex gateway", "openshift": "the OpenShift API", "kuparashit": "kuparashit"}[typ]
	if who == "" {
		who = "the source"
	}
	switch {
	case strings.Contains(m, "connection refused"):
		return fmt.Sprintf("Nothing answers on that address and port: check the URL and port in Settings and that %s is running.", who)
	case strings.Contains(m, "no such host"), strings.Contains(m, "server misbehaving"):
		return "The host name does not resolve from the cluster: check the URL, or use the IP address."
	case strings.Contains(m, "expired or is not yet valid"):
		return fmt.Sprintf("The TLS certificate of %s has expired (or a clock is wrong): renew it on the source, or check the node and source clocks.", who)
	case strings.Contains(m, "x509: certificate is valid for"):
		return "The certificate does not name the host in the URL: put the name the certificate carries in the URL."
	case strings.Contains(m, "x509"), strings.Contains(m, "certificate"):
		return fmt.Sprintf("The TLS certificate of %s is not trusted: set its CA file in Settings (or skip the check in a lab).", who)
	case strings.Contains(m, "http 401"), strings.Contains(m, "unauthorized"):
		return fmt.Sprintf("%s refused the sign-in: check the username and password (the Kubernetes Secret).", upperFirst(who))
	case strings.Contains(m, "http 403"), strings.Contains(m, "forbidden"):
		return fmt.Sprintf("Signed in, but the account may not read this: give it a read-only or monitor role on %s.", who)
	case strings.Contains(m, "http 404"):
		return fmt.Sprintf("%s does not know that path: check the URL and the version (docs/sources.md lists what each version needs).", upperFirst(who))
	case strings.Contains(m, "http 429"), strings.Contains(m, "http 503"):
		return fmt.Sprintf("%s says it is busy or a part of it is not available: SANset slows down and asks again.", upperFirst(who))
	case strings.Contains(m, "http 5"):
		return fmt.Sprintf("%s answered with a server error: see its own logs; SANset asks again next cycle.", upperFirst(who))
	case strings.Contains(m, "deadline exceeded"), strings.Contains(m, "timeout"), strings.Contains(m, "i/o timeout"):
		return fmt.Sprintf("No answer in time: a firewall dropping the traffic, or %s too slow for the cycle.", who)
	case strings.Contains(m, "connection reset"), strings.Contains(m, "eof"):
		return "The connection was cut: a proxy, load balancer or firewall in between, or the service restarting."
	}
	return ""
}
