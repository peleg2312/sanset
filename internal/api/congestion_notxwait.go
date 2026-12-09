package api

import (
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// noTxWait lists the switches whose ports have a load reading but not one
// TxWait reading (congestionResp.NoTxWait).
func noTxWait(ports []topology.FabricPort, c congCounters) []string {
	tw := map[string]bool{}
	for k := range c.txw {
		sw, _, _ := strings.Cut(k, "/")
		tw[sw] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range ports {
		if seen[p.Switch] || tw[p.Switch] {
			continue
		}
		if _, ok := c.util[p.Switch+"/"+p.Port]; ok {
			seen[p.Switch] = true
			out = append(out, p.Switch)
		}
	}
	sort.Strings(out)
	return out
}
