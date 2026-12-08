package api

import (
	"cmp"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// The slow-VM list's filters and sort, done here rather than in the browser:
// GET /api/estate/slow?q=&vc=&cluster=&app=&cause=&sort=now|normal|ratio|name&desc=0|1.
// Without any of them the answer is as before (slowest first), so Home and the
// list share one cached answer.

type slowQuery struct {
	q, vc, cluster, app, cause, sort string
	desc                             bool
}

func slowQueryOf(r *http.Request) (slowQuery, bool) {
	v := r.URL.Query()
	f := slowQuery{q: strings.ToLower(v.Get("q")), vc: v.Get("vc"), cluster: v.Get("cluster"), app: v.Get("app"),
		cause: v.Get("cause"), sort: v.Get("sort"), desc: v.Get("desc") != "0"}
	on := f.q != "" || f.vc != "" || f.cluster != "" || f.app != "" || f.cause != "" || (f.sort != "" && f.sort != "now") || !f.desc
	return f, on
}

// filterSlow cuts and orders out.Slow in place. A cause filter needs the root
// causes, so it waits for the (cached) estate.
func (s *Server) filterSlow(f slowQuery, t *topology.Snapshot, out *slowResp) error {
	var causeOf map[string]string
	if f.cause != "" {
		e, err := s.estateFor(t, false)
		if err != nil {
			return err
		}
		causeOf = make(map[string]string, len(e.Slow))
		for _, v := range e.Slow {
			causeOf[vmKey(v.VC, v.Name)] = v.Cause
		}
	}
	rows := out.Slow[:0:0]
	for _, v := range out.Slow {
		if f.q != "" && !strings.Contains(strings.ToLower(v.Name), f.q) ||
			f.vc != "" && v.VC != f.vc || f.cluster != "" && v.Cluster != f.cluster {
			continue
		}
		if f.app == "-" && v.App != "" || f.app != "" && f.app != "-" && !strings.EqualFold(v.App, f.app) {
			continue
		}
		if causeOf != nil {
			v.Cause = causeOf[vmKey(v.VC, v.Name)]
			if v.Cause != f.cause {
				continue
			}
		}
		rows = append(rows, v)
	}
	sortSlow(rows, f.sort, f.desc)
	out.Slow = rows
	return nil
}

// sortSlow is a stable sort, as the list had it: a VM with no number sorts as
// -1, a ratio with no normal as +Inf.
func sortSlow(rows []SlowVM, key string, desc bool) {
	val := func(v SlowVM) float64 {
		switch key {
		case "normal":
			if v.Normal == nil {
				return -1
			}
			return *v.Normal
		case "ratio":
			if v.Normal == nil || *v.Normal == 0 {
				return math.Inf(1)
			}
			if v.Now == nil {
				return 0
			}
			return *v.Now / *v.Normal
		default:
			if v.Now == nil {
				return -1
			}
			return *v.Now
		}
	}
	slices.SortStableFunc(rows, func(a, b SlowVM) int {
		c := 0
		if key == "name" {
			c = cmp.Compare(a.Name, b.Name)
		} else {
			c = cmp.Compare(val(a), val(b))
		}
		if desc {
			return -c
		}
		return c
	})
}
