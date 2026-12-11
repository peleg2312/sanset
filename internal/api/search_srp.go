package api

import (
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// srpHitCache holds the PowerMax SRPs (array, pool) search can find. SRPs are
// not in the topology (Unisphere's group list does not say which SRP a group
// uses); their names come from the SRP capacity series. Search never waits on
// VictoriaMetrics: it reads the last list and, when that is older than
// srpHitsTTL, starts one refresh in the background.
type srpHitCache struct {
	mu      sync.Mutex
	at      time.Time
	loading bool
	srps    [][2]string // array, srp
}

const srpHitsTTL = 10 * time.Minute

// srpSearchHits are the SRPs whose name starts with q (one word, "SRP_1", "srp"),
// each opening its pool page on its array.
func (s *Server) srpSearchHits(q string) []topology.Hit {
	q = strings.ToLower(strings.TrimSpace(q))
	if s.Metrics == nil || strings.ContainsAny(q, " \t") || !strings.HasPrefix(q, "srp") {
		return nil
	}
	c := &s.srpHits
	c.mu.Lock()
	if time.Since(c.at) > srpHitsTTL && !c.loading {
		c.loading = true
		go s.loadSRPHits()
	}
	srps := c.srps
	c.mu.Unlock()
	var out []topology.Hit
	for _, x := range srps {
		if strings.HasPrefix(strings.ToLower(x[1]), q) {
			out = append(out, topology.Hit{Kind: "srp", Ref: objHref("pmax-srp", "array", x[0], "srp", x[1]), Name: x[1], Where: "PowerMax " + x[0]})
		}
	}
	return out
}

func (s *Server) loadSRPHits() {
	m := s.arraySRPs() // cached ten minutes (vmsrp.go)
	c := &s.srpHits
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loading = false
	if m == nil {
		return // tried again on the next search after the TTL
	}
	var out [][2]string
	for a, l := range m {
		for _, srp := range l {
			out = append(out, [2]string{a, srp})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i][1] != out[j][1] {
			return out[i][1] < out[j][1]
		}
		return out[i][0] < out[j][0]
	})
	c.srps, c.at = out, time.Now()
}
