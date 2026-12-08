package api

import (
	"cmp"
	"math"
	"net/http"
	"slices"
	"strings"
)

// The slow-VM list's filters and sort, done here rather than in the browser:
// GET /api/estate/slow?q=&vc=&cluster=&cause=&sort=now|normal|ratio|name&desc=0|1.
// Without any of them the answer is as before (slowest first), so Home and the
// list share one cached answer.

type slowQuery struct {
	q, vc, cluster, cause, sort string
	desc                        bool
}

func slowQueryOf(r *http.Request) (slowQuery, bool) {
	v := r.URL.Query()
	f := slowQuery{q: strings.ToLower(v.Get("q")), vc: v.Get("vc"), cluster: v.Get("cluster"),
		cause: v.Get("cause"), sort: v.Get("sort"), desc: v.Get("desc") != "0"}
	on := f.q != "" || f.vc != "" || f.cluster != "" || f.cause != "" || (f.sort != "" && f.sort != "now") || !f.desc
	return f, on
}

// slowKeysMatching is the slow VM keys (slowest first) that can match f
// before the topology rows are read: vCenter and name from the key, the cause
// from causeOf (every slow VM's root cause). The cluster is checked later.
func slowKeysMatching(keys []string, f slowQuery, causeOf map[string]string) []string {
	out := keys[:0:0]
	for _, k := range keys {
		vc, name := splitVMKey(k)
		if f.vc != "" && vc != f.vc || f.q != "" && !strings.Contains(strings.ToLower(name), f.q) ||
			f.cause != "" && causeOf[k] != f.cause {
			continue
		}
		out = append(out, k)
	}
	return out
}

// matchSlow keeps the rows that match f, in order, with their cause set.
func matchSlow(in []SlowVM, f slowQuery, causeOf map[string]string) []SlowVM {
	rows := in[:0:0]
	for _, v := range in {
		if f.q != "" && !strings.Contains(strings.ToLower(v.Name), f.q) ||
			f.vc != "" && v.VC != f.vc || f.cluster != "" && v.Cluster != f.cluster {
			continue
		}
		if f.cause != "" {
			v.Cause = causeOf[vmKey(v.VC, v.Name)]
			if v.Cause != f.cause {
				continue
			}
		}
		rows = append(rows, v)
	}
	return rows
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
