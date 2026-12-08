package api

// The site filter for every list that does not filter itself (docs/sites.md).
// With site= on a GET under /api/, the answer's lists lose the rows that
// name an object at another site: a row's VC, Array, System, Switch, Host,
// Ref, Refs, Object, Link and similar fields are looked up (whole, by their
// first path segment, or after a "kind:" prefix) among the names that say
// where something is (topology.NameSites). A row that names nothing known
// stays. Handlers that filter themselves set SiteHeader and are passed
// through; pages of one object (a VM, a host, a LUN, an array, a switch)
// are never cut, so a link from another site still opens whole.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/peleg2312/sanset/internal/topology"
)

// siteRowFields are the fields whose values name where a row is.
var siteRowFields = map[string]bool{
	"VC": true, "Array": true, "System": true, "Switch": true, "Host": true, "Ref": true, "Refs": true, "Object": true,
	"Where": true, "Member": true, "Element": true, "Initiator": true, "Target": true, "Domain": true, "Cluster": true,
	"NAA": true, "Link": true, "Name": true, "Source": true, "Remote": false, "vc": true, "array": true, "switch": true,
	"host": true, "system": true, "object": true, "link": true, "ref": true,
}

// siteSkip: answers the site filter leaves alone. One object's own page,
// settings and system pages, AI and memory.
var siteSkip = regexp.MustCompile(`^/api/(sites|settings|me|version|system|brain|memory|ai|export|alerts|advisories|triage|sources|freshness|expiries)(/|$)` +
	`|^/api/(vms|hosts|luns|arrays|incidents|investigations|plans|health/scores)/.` +
	`|^/api/fabric/[^/]+(/config)?$`)

// siteListPaths under /api/fabric/ are lists, not a switch.
var siteFabricLists = map[string]bool{"/api/fabric/congestion": true, "/api/fabric/optics": true, "/api/fabric/switch-health": true, "/api/fabric/health": true}

var nameSitesCache struct {
	sync.Mutex
	t *topology.Snapshot
	m map[string]string
}

func nameSitesOf(r *http.Request, t *topology.Snapshot) map[string]string {
	c := &nameSitesCache
	c.Lock()
	defer c.Unlock()
	if c.t != t {
		c.t, c.m = t, t.NameSites(r.Context())
	}
	return c.m
}

// siteFilter wraps the API routes (Handler).
func (s *Server) siteFilter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := strings.TrimSpace(r.URL.Query().Get("site"))
		p := r.URL.Path
		if site == "" || r.Method != http.MethodGet || !strings.HasPrefix(p, "/api/") || (siteSkip.MatchString(p) && !siteFabricLists[p]) {
			next.ServeHTTP(w, r)
			return
		}
		ref, err := s.Snaps.Acquire()
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		defer ref.Release()
		t := ref.Snap
		if _, err := siteParam(nil, r, t); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		site, _ = t.HasSite(r.Context(), site)
		bw := &siteBuf{w: w, code: http.StatusOK}
		next.ServeHTTP(bw, r)
		if bw.passed {
			return
		}
		h := w.Header()
		if bw.code != http.StatusOK || h.Get(SiteHeader) != "" || !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
			bw.flushRaw()
			return
		}
		dec := json.NewDecoder(bytes.NewReader(bw.buf.Bytes()))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			bw.flushRaw()
			return
		}
		names := nameSitesOf(r, t)
		v = cutSite(v, site, names)
		out, err := json.Marshal(v)
		if err != nil {
			bw.flushRaw()
			return
		}
		h.Del("Content-Length")
		h.Set(SiteHeader, site)
		w.WriteHeader(http.StatusOK)
		w.Write(append(out, '\n'))
	})
}

// cutSite drops, from every list in v, the rows at another site.
func cutSite(v any, site string, names map[string]string) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, 0, len(x))
		for _, e := range x {
			if m, ok := e.(map[string]any); ok && !rowAt(m, site, names) {
				continue
			}
			if cells, ok := e.([]any); ok && !cellsAt(cells, site, names) {
				continue // a table row (the report's tables)
			}
			out = append(out, cutSite(e, site, names))
		}
		return out
	case map[string]any:
		for k, e := range x {
			x[k] = cutSite(e, site, names)
		}
		return x
	}
	return v
}

// rowAt says whether a row may stay: it names nothing at another site, or
// it names something at site.
func rowAt(m map[string]any, site string, names map[string]string) bool {
	other := false
	for k, e := range m {
		if !siteRowFields[k] {
			continue
		}
		var vals []string
		switch x := e.(type) {
		case string:
			vals = []string{x}
		case []any:
			for _, y := range x {
				if s, ok := y.(string); ok {
					vals = append(vals, s)
				}
			}
		}
		for _, val := range vals {
			switch at := siteOfName(val, names); {
			case at == site:
				return true
			case at != "":
				other = true
			}
		}
	}
	return !other
}

// siteOfName finds the site a value names: the whole value, after a
// "kind:" prefix, or a path segment ("vc01/esx-1", "/arrays/000197900123").
func siteOfName(v string, names map[string]string) string {
	if v == "" {
		return ""
	}
	if s, ok := names[v]; ok {
		return s
	}
	if i := strings.IndexByte(v, ':'); i > 0 && i < 12 && !strings.ContainsAny(v[:i], "/ ") {
		if s := siteOfName(v[i+1:], names); s != "" {
			return s
		}
	}
	if strings.IndexByte(v, '/') >= 0 {
		v, _, _ = strings.Cut(v, "?")
		for _, seg := range strings.Split(v, "/") {
			if s := names[seg]; s != "" {
				return s
			}
		}
	}
	return ""
}

// siteBuf holds an answer until the filter has read it. A streamed answer
// (Server-Sent Events) passes straight through.
type siteBuf struct {
	w      http.ResponseWriter
	buf    bytes.Buffer
	code   int
	wrote  bool
	passed bool
}

func (b *siteBuf) Header() http.Header { return b.w.Header() }

func (b *siteBuf) WriteHeader(code int) {
	if b.wrote {
		return
	}
	b.wrote, b.code = true, code
	if strings.HasPrefix(b.w.Header().Get("Content-Type"), "text/event-stream") {
		b.passed = true
		b.w.WriteHeader(code)
	}
}

func (b *siteBuf) Write(p []byte) (int, error) {
	if !b.wrote {
		b.WriteHeader(http.StatusOK)
	}
	if b.passed {
		return b.w.Write(p)
	}
	return b.buf.Write(p)
}

func (b *siteBuf) Flush() {
	if b.passed {
		if f, ok := b.w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (b *siteBuf) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := b.w.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (b *siteBuf) flushRaw() {
	b.w.WriteHeader(b.code)
	b.w.Write(b.buf.Bytes())
}

// findingAt says whether a check finding may stay at site: its object or
// one of its refs is there, or it names nothing at another site.
func findingAt(f topology.Finding, site string, names map[string]string) bool {
	m := map[string]any{"Object": f.Object}
	refs := make([]any, len(f.Refs))
	for i, r := range f.Refs {
		refs[i] = r
	}
	m["Refs"] = refs
	return rowAt(m, site, names)
}

// findingsAt keeps one check's findings at the site= asked for.
func findingsAt(w http.ResponseWriter, r *http.Request, t *topology.Snapshot, all []topology.Finding) ([]topology.Finding, error) {
	site, err := siteParam(w, r, t)
	if err != nil || site == "" {
		return all, err
	}
	names := nameSitesOf(r, t)
	out := make([]topology.Finding, 0, len(all))
	for _, f := range all {
		if findingAt(f, site, names) {
			out = append(out, f)
		}
	}
	return out, nil
}

// cellsAt is rowAt for a table row of plain cells.
func cellsAt(cells []any, site string, names map[string]string) bool {
	other := false
	for _, c := range cells {
		v, ok := c.(string)
		if !ok {
			continue
		}
		switch at := siteOfName(v, names); {
		case at == site:
			return true
		case at != "":
			other = true
		}
	}
	return !other
}

// pickedSite is the site= of a request, for the model's prompt: a plain
// short name only.
func pickedSite(r *http.Request) string {
	v := strings.TrimSpace(r.URL.Query().Get("site"))
	if v == "" || len(v) > 64 || strings.ContainsAny(v, "\n\r[]") {
		return ""
	}
	return v
}
