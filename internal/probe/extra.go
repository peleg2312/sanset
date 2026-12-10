package probe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources"
)

// ExtraChecks makes the few read-only calls a source's own probe cycle does
// not make, for the site checks: Unisphere array models and local/remote,
// Aria version and auth header. Other sources need no extra call. rt is the
// Clock's transport, so these answers count for the clock check too.
func ExtraChecks(ctx context.Context, src config.Source, rt http.RoundTripper) []Check {
	switch src.Type {
	case config.TypeUnisphere:
		return unisphereExtra(ctx, src, rt)
	case config.TypeAria:
		return ariaExtra(ctx, src, rt)
	case config.TypeOCP:
		tok, err := src.Password()
		if err != nil {
			return []Check{{"token expiry", Info, "cannot read the token: " + err.Error()}}
		}
		return TokenChecks(tok, time.Now())
	}
	return nil
}

func extraClient(src config.Source, rt http.RoundTripper, auth func(*http.Request), posts ...string) (*httpx.Client, error) {
	return httpx.New(httpx.Options{
		BaseURL: strings.TrimRight(src.URL, "/"), CAFile: src.CAFile, InsecureSkipVerify: src.InsecureSkipVerify,
		TLSServerName: src.TLSServerName, LegacyTLS: src.TLSLegacy,
		Budget: sched.NewBudget(1, max(1, src.Budget.MaxCallsPerSecond)), Retries: 1,
		Auth: auth, Transport: rt, PostAllowlist: posts,
	})
}

const maxExtraArrays = 40

func unisphereExtra(ctx context.Context, src config.Source, rt http.RoundTripper) []Check {
	pw, err := src.Password()
	if err != nil {
		return nil
	}
	h, err := extraClient(src, rt, func(r *http.Request) { r.SetBasicAuth(src.Username, pw) })
	if err != nil {
		return []Check{{"arrays (model, ucode)", Info, err.Error()}}
	}
	var v struct {
		APIVersion string `json:"api_version"`
	}
	if err := h.GetJSON(ctx, "/univmax/restapi/version", &v); err != nil || v.APIVersion == "" {
		return []Check{{"arrays (model, ucode)", Info, fmt.Sprint("version unreadable: ", err)}}
	}
	base := "/univmax/restapi/" + url.PathEscape(v.APIVersion) + "/sloprovisioning/symmetrix"
	var list struct {
		IDs []string `json:"symmetrixId"`
	}
	if err := h.GetJSON(ctx, base, &list); err != nil {
		return []Check{{"arrays (model, ucode)", Info, err.Error()}}
	}
	arrays := map[string]map[string]any{}
	for _, id := range list.IDs[:min(len(list.IDs), maxExtraArrays)] {
		var a map[string]any
		if err := h.GetJSON(ctx, base+"/"+url.PathEscape(id), &a); err != nil {
			a = map[string]any{"model": "?", "ucode": err.Error()}
		}
		arrays[id] = a
	}
	return UnisphereArrayChecks(arrays)
}

const (
	ariaAcquire = "/suite-api/api/auth/token/acquire"
	ariaRelease = "/suite-api/api/auth/token/release"
	ariaVersion = "/suite-api/api/versions/current"
)

func ariaExtra(ctx context.Context, src config.Source, rt http.RoundTripper) []Check {
	pw, err := src.Password()
	if err != nil {
		return nil
	}
	var mu sync.Mutex
	header := ""
	h, err := extraClient(src, rt, func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if header != "" {
			r.Header.Set("Authorization", header)
		}
	}, ariaAcquire, ariaRelease)
	if err != nil {
		return nil
	}
	body := map[string]string{"username": src.Username, "password": pw}
	if src.AuthSource != "" {
		body["authSource"] = src.AuthSource
	}
	var tok struct {
		Token string `json:"token"`
	}
	// The same sign-in guard as the probe's own login: after a refused
	// sign-in the extra checks do not make a second failed try (AD lockout).
	key := sources.AccountKey(config.TypeAria, src.URL, src.AuthSource, src.Username)
	err = sources.GuardedLogin(config.TypeAria, src.Name, key, src.Username, pw, func() error {
		return h.PostJSON(ctx, ariaAcquire, body, &tok)
	}, func(err error) bool {
		var se *httpx.StatusError
		return errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden)
	})
	if err != nil || tok.Token == "" {
		return []Check{{"aria version", Info, fmt.Sprint("login failed: ", err)}}
	}
	return AriaAuthChecks(func(scheme string) (map[string]any, error) {
		mu.Lock()
		header = scheme + " " + tok.Token
		mu.Unlock()
		var v map[string]any
		return v, h.GetJSON(ctx, ariaVersion, &v)
	}, func() { _ = h.PostJSON(context.WithoutCancel(ctx), ariaRelease, struct{}{}, nil) })
}

// AriaAuthChecks tries the OpsToken header, then vRealizeOpsToken on a 401,
// reads the version from /versions/current and releases the token with the
// header that worked.
func AriaAuthChecks(get func(scheme string) (map[string]any, error), release func()) []Check {
	var out []Check
	var v map[string]any
	var err error
	used := ""
	for _, scheme := range []string{"OpsToken", "vRealizeOpsToken"} {
		v, err = get(scheme)
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == http.StatusUnauthorized {
			out = append(out, Check{"auth header " + scheme, Info, "401"})
			continue
		}
		used = scheme
		break
	}
	switch {
	case used == "":
		return append(out, Check{"auth header", Warn, "both OpsToken and vRealizeOpsToken got 401"})
	case used == "OpsToken":
		out = append(out, Check{"auth header", OK, "OpsToken works"})
	default:
		out = append(out, Check{"auth header", Warn, "only vRealizeOpsToken works (old vROps): the collector sends OpsToken"})
	}
	release()
	if err != nil {
		return append(out, Check{"aria version", Info, "versions/current: " + err.Error()})
	}
	rel := firstOf(v, "releaseName", "humanlyReadableReleaseDate")
	num := firstOf(v, "major", "buildNumber")
	if mj, mn := firstOf(v, "major"), firstOf(v, "minor"); mj != "" {
		num = mj + "." + mn
	}
	d := strings.TrimSpace(rel + " " + num)
	a, b, _, ok := ver(num)
	switch {
	case !ok:
		return append(out, Check{"aria version", Info, d})
	case a == 8 && b >= 6 || a == 9 && b == 0:
		return append(out, Check{"aria version", OK, d})
	}
	return append(out, Check{"aria version", Warn, d + ": outside the tested Aria 8.6 to 8.18 and VCF Operations 9.0"})
}
