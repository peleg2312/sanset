package aria

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// Sweep 2026-12-10: every read has a way to say "not on this version", and
// the ways to read the same thing differ between vRealize Operations 8.x,
// Aria Operations 8.12-8.18 and VCF Operations 9.x (docs/vendor/aria.md).
//
//  1. The resource list is read with GET /resources?adapterKind&resourceKind.
//     When that answers 400, 404, 405, 501, 303 (no usable Location), or an
//     HTML page (a load balancer's login page), the same list is read with
//     POST /resources/query (what VMware's own integration SDK uses), then
//     with GET and the resource kind only. The one that worked is kept per
//     server for an hour.
//  2. A stats query refused with 400 naming the optional "metrics" field is
//     asked again without it (kept for the hour).
//  3. GET /versions/current (optional, never fails the source) names the
//     release for the log. It is the first call after the sign-in, so it also
//     finds the token scheme (OpsToken, or vRealizeOpsToken on a 401).
//
// An optional read that fails never fails the source.

const (
	pathResQuery = "/suite-api/api/resources/query"
	pathVersion  = "/suite-api/api/versions/current"
	learnTTL     = time.Hour
)

// List modes, in the order they are tried.
const (
	listGet     = iota // GET adapterKind + resourceKind
	listPost           // POST /resources/query
	listKindGet        // GET resourceKind only
	listModes
)

var listModeName = [listModes]string{"GET /resources", "POST /resources/query", "GET /resources (resource kind only)"}

type learnedMode struct {
	mode int
	at   time.Time
}

type learnState struct {
	mu          sync.Mutex
	list        map[string]learnedMode // by resource kind
	dropMetrics time.Time              // stats refused the "metrics" field
	noted       map[string]bool        // said once
}

func (l *learnState) get(kind string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.list[kind]
	if ok && time.Since(e.at) > learnTTL {
		delete(l.list, kind)
		return 0, false
	}
	return e.mode, ok
}

func (l *learnState) set(kind string, mode int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.list == nil {
		l.list = map[string]learnedMode{}
	}
	l.list[kind] = learnedMode{mode, time.Now()}
}

func (l *learnState) forget(kind string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.list, kind)
}

// once says a thing one time per client.
func (l *learnState) once(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.noted[key] {
		return false
	}
	if l.noted == nil {
		l.noted = map[string]bool{}
	}
	l.noted[key] = true
	return true
}

func (l *learnState) metricsDropped() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.dropMetrics.IsZero() && time.Since(l.dropMetrics) < learnTTL
}

func (l *learnState) dropMetricsNow() {
	l.mu.Lock()
	l.dropMetrics = time.Now()
	l.mu.Unlock()
}

// notHere: the answer means "this path/way does not exist on this version".
func notHere(err error) bool {
	if err == nil {
		return false
	}
	var se *httpx.StatusError
	if errors.As(err, &se) {
		switch se.Code {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented,
			http.StatusSeeOther, http.StatusMovedPermanently, http.StatusFound,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			return true
		}
		return false
	}
	var syn *json.SyntaxError
	return errors.Is(err, httpx.ErrHTMLAnswer) || errors.As(err, &syn)
}

func isBadRequest(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code == http.StatusBadRequest
}

// fetchPage reads one page of the resource list in the way this server
// answers. On page 0 it tries the other ways when one is "not here"; what
// worked is kept. Later pages use the way page 0 used.
func (c *Client) fetchPage(ctx context.Context, kind string, page, size int) (listPage, error) {
	try := func(mode int) (listPage, error) {
		var p listPage
		err := c.authed(ctx, func() error {
			p = listPage{}
			q := url.Values{"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(size)}}
			switch mode {
			case listPost:
				body := map[string]any{"adapterKind": []string{"VMWARE"}, "resourceKind": []string{kind}}
				return c.http.PostJSON(ctx, pathResQuery+"?"+q.Encode(), body, &p)
			case listKindGet:
				q.Set("resourceKind", kind)
			default:
				q.Set("adapterKind", "VMWARE")
				q.Set("resourceKind", kind)
			}
			return c.http.GetJSON(ctx, pathList+"?"+q.Encode(), &p)
		})
		return p, err
	}
	first, learned := c.learn.get(kind)
	order := []int{first}
	if !learned {
		order = order[:0]
	}
	for m := 0; m < listModes; m++ {
		if !learned || m != first {
			order = append(order, m)
		}
	}
	if page > 0 && learned {
		order = order[:1] // the way that gave page 0
	} else if page > 0 {
		order = []int{listGet}
	}
	var lastErr error
	for i, m := range order {
		p, err := try(m)
		if err == nil {
			if !learned || first != m {
				c.learn.set(kind, m)
				if m != listGet && c.learn.once("list/"+kind+"/"+strconv.Itoa(m)) {
					slog.Warn("aria: the resource list is not answered by GET with adapterKind on this server; reading it with another way",
						"instance", c.src.Name, "kind", kind, "way", listModeName[m])
				}
			}
			return p, nil
		}
		lastErr = err
		if !(notHere(err) || isBadRequest(err)) || page > 0 {
			if learned && i == 0 && notHere(err) {
				c.learn.forget(kind) // what worked an hour ago no longer does
			}
			return p, err
		}
		if learned && i == 0 {
			c.learn.forget(kind)
		}
	}
	return listPage{}, fmt.Errorf("list %s: none of the ways to read the list works on this server (%s); last: %w", kind, strings.Join(listModeName[:], ", "), lastErr)
}

// ReleaseName reads GET /versions/current, e.g. "8.12.1" or "9.0.0", for the
// log and the first token scheme. An optional read: a failure is only "".
func (c *Client) ReleaseName(ctx context.Context) string {
	var v struct {
		ReleaseName string `json:"releaseName"`
		Major       int    `json:"major"`
		Minor       int    `json:"minor"`
		MinorMinor  int    `json:"minorMinor"`
	}
	if err := c.authed(ctx, func() error {
		v = struct {
			ReleaseName string `json:"releaseName"`
			Major       int    `json:"major"`
			Minor       int    `json:"minor"`
			MinorMinor  int    `json:"minorMinor"`
		}{}
		return c.http.GetJSON(ctx, pathVersion, &v)
	}); err != nil {
		slog.Debug("aria: release not read (optional)", "instance", c.src.Name, "err", err)
		return ""
	}
	name := strings.TrimSpace(v.ReleaseName)
	if name == "" && v.Major > 0 {
		name = fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.MinorMinor)
	}
	return name
}
