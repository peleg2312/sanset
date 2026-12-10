package ocp

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
)

// TokenExpiry reads the expiry ("exp") of a service account token. Tokens
// from `oc create token` (and projected ones) are bound tokens that last one
// hour by default; the old Secret-based tokens carry no exp. Nothing is
// verified: the claim is only read to tell the user. ok is false for a
// token that is no JWT or has no exp.
func TokenExpiry(tok string) (exp time.Time, ok bool) {
	parts := strings.Split(strings.TrimSpace(tok), ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var c struct {
		Exp json.Number `json:"exp"`
	}
	if json.Unmarshal(b, &c) != nil || c.Exp == "" {
		return time.Time{}, false
	}
	f, err := c.Exp.Float64()
	if err != nil || f <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(f), 0).UTC(), true
}

// TokenNote says when tok expires, for the probe and the problems list:
// "" for a token without an expiry (a long-lived Secret token) or one that
// lasts more than 30 days.
func TokenNote(what, tok string, now time.Time) string {
	exp, ok := TokenExpiry(tok)
	if !ok {
		return ""
	}
	left := exp.Sub(now)
	switch {
	case left <= 0:
		return fmt.Sprintf("%s expired at %s (a bound token, e.g. from `oc create token`, lasts 1 h by default): put a long-lived service account token Secret's token in the file", what, exp.Format(time.RFC3339))
	case left < 30*24*time.Hour:
		return fmt.Sprintf("%s expires at %s (in %s): a bound token stops working then; use a long-lived service account token Secret", what, exp.Format(time.RFC3339), left.Round(time.Minute))
	}
	return ""
}

// unauthorized is a 401 from the API server or Thanos.
func unauthorized(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code == http.StatusUnauthorized
}

// forbidden is a 403 from the API server or Thanos.
func forbidden(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code == http.StatusForbidden
}

// thanosWhy is the plain line for a failed PVC fullness read.
func thanosWhy(src config.Source, err error, now time.Time) string {
	line := "PVC fullness not read: " + err.Error()
	switch {
	case unauthorized(err):
		tok, _ := src.ThanosToken()
		line += "; " + cmp.Or(TokenNote("the Thanos token", tok, now), "the Thanos token was refused (401)")
	case forbidden(err):
		line += "; the Thanos token needs the cluster-monitoring-view ClusterRole"
	case missingOrRefused(err):
		line += "; the Thanos URL should be the querier itself (the thanos-querier route, https://thanos-querier-openshift-monitoring.apps.<domain>), with no path: SANset adds /api/v1/query; an answer that is not Prometheus JSON usually means a login page or the wrong route"
	}
	return line
}
