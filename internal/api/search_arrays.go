package api

import (
	"net/url"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// arraySearchHits are the arrays of the Arrays page whose name starts with
// q (one word) that the topology search did not return: a NetApp cluster
// known only from Harvest's numbers has no topology row, so search said
// "No name matches" for a cluster the Arrays page lists. A hit opens the
// array's page. Only an arrays answer already built is read (search never
// waits on VictoriaMetrics).
func arraySearchHits(set *arraySet, q string, have []topology.Hit) []topology.Hit {
	q = strings.ToLower(strings.TrimSpace(q))
	if set == nil || len(q) < 2 || strings.ContainsAny(q, " \t") {
		return nil
	}
	known := map[string]bool{}
	for _, h := range have {
		if h.Kind == "array" {
			known[hitPlatform(h.Where)+"\x00"+strings.ToLower(h.Name)] = true
		}
	}
	// A name two platforms share (a NetApp cluster and a PowerFlex system
	// both "dc1-01") is two hits, and each hit says which it opens.
	shared := map[string]int{}
	for _, r := range set.rows {
		shared[strings.ToLower(r.Name)]++
	}
	var exact, prefix []topology.Hit
	for _, r := range set.rows {
		n := strings.ToLower(r.Name)
		key := r.Platform + "\x00" + n
		if known[key] || known["\x00"+n] || !strings.HasPrefix(n, q) {
			continue
		}
		known[key] = true
		where := arrayPlatLabel[r.Platform]
		if r.Platform == topology.PlatONTAP {
			where = "NetApp cluster"
		}
		h := topology.Hit{Kind: "array", Ref: "/arrays/" + url.PathEscape(r.Name), Name: r.Name, Where: where}
		if shared[n] > 1 {
			h.Ref += "?platform=" + r.Platform
		}
		if n == q {
			exact = append(exact, h)
		} else {
			prefix = append(prefix, h)
		}
	}
	return append(exact, prefix...)
}

// hitPlatform is the platform an array search hit's Where text names ("PowerMax · u4p-1", "PowerFlex", "NetApp cluster").
func hitPlatform(where string) string {
	switch {
	case strings.HasPrefix(where, "PowerMax"):
		return topology.PlatPowerMax
	case strings.HasPrefix(where, "PowerFlex"):
		return topology.PlatPowerFlex
	case strings.HasPrefix(where, "NetApp"):
		return topology.PlatONTAP
	}
	return ""
}
