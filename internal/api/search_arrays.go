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
			known[strings.ToLower(h.Name)] = true
		}
	}
	var exact, prefix []topology.Hit
	for _, r := range set.rows {
		n := strings.ToLower(r.Name)
		if known[n] || !strings.HasPrefix(n, q) {
			continue
		}
		known[n] = true
		where := arrayPlatLabel[r.Platform]
		if r.Platform == topology.PlatONTAP {
			where = "NetApp cluster"
		}
		h := topology.Hit{Kind: "array", Ref: "/arrays/" + url.PathEscape(r.Name), Name: r.Name, Where: where}
		if n == q {
			exact = append(exact, h)
		} else {
			prefix = append(prefix, h)
		}
	}
	return append(exact, prefix...)
}
