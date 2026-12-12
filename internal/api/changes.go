package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// changes serves the change history (GET /api/changes):
//
//	kind=login,zone   only these kinds
//	q=text            text in the object or detail
//	since=24h|7d|30d  or from=/to= (RFC 3339)
//	ref=wwpn:..       touches this object (repeatable)
//	related=vm:vc/name | host:vc/name | lun:naa | switch:name
//	                  touches anything on that object's storage path
func (s *Server) changes(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	q := r.URL.Query()
	cq := topology.ChangeQuery{Q: q.Get("q"), From: q.Get("from"), To: q.Get("to"), Refs: q["ref"]}
	for _, k := range strings.Split(q.Get("kind"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			cq.Kinds = append(cq.Kinds, k)
		}
	}
	if v := q.Get("since"); v != "" {
		d, err := parseSince(v)
		if err != nil {
			return nil, httpErr{http.StatusBadRequest, err}
		}
		cq.From = time.Now().Add(-d).UTC().Format(time.RFC3339)
	}
	if rel := q.Get("related"); rel != "" {
		kind, key, ok := strings.Cut(rel, ":")
		if !ok || key == "" {
			return nil, httpErr{http.StatusBadRequest, errors.New("related: want kind:key, e.g. vm:vc-a/db01")}
		}
		refs, err := t.RelatedRefs(r.Context(), kind, key)
		if err != nil {
			return nil, err
		}
		cq.Refs = append(cq.Refs, refs...)
		cq.PathOnly = true // what changed on its path, not what SANset learned
	}
	p := page(r)
	return t.Changes(r.Context(), cq, p)
}

// parseSince reads 30m, 24h, 7d.
func parseSince(v string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(v, "d"); ok {
		d, err := time.ParseDuration(n + "h")
		return d * 24, err
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, errors.New("since: want a duration like 24h or 7d")
	}
	return d, nil
}
