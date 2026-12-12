package collector

// The collector's part of SANset's own health strip (Settings > System,
// docs/settings.md): the Lease as this replica sees it, its last
// transitions, and the free space where topology.db is built.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sched"
)

// countTransition counts each leadership change this replica saw, so Grafana
// can alert on a flapping leader.
func countTransition(lease string) func(sched.Transition) {
	return func(t sched.Transition) {
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_leader_transitions_total{lease=%q,reason=%q}`, lease, t.Reason)).Inc()
	}
}

// volume measures the topology build dir (and exports sanset_volume_free_bytes).
func (c *Collector) volume() api.VolumeFree {
	p := c.cfg.Collector.TopologyPath
	dir := ""
	if p != "" {
		dir = filepath.Dir(p)
	}
	var size int64
	if st, err := os.Stat(p); err == nil {
		size = st.Size()
	}
	return api.MeasureVolume("collector", "topology build dir", dir, size)
}

func (c *Collector) watchVolume(ctx context.Context) {
	for {
		c.volume()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// selfStatus answers GET /status/self from memory; a standby hands it to the
// leader, whose history names its own step-downs.
func (c *Collector) selfStatus(w http.ResponseWriter, r *http.Request) {
	if p := c.leaderProxy(r); p != nil {
		p.ServeHTTP(w, r)
		return
	}
	pod, _ := os.Hostname()
	out := api.CollectorSelf{Pod: pod, Leases: []sched.LeaseStatus{}, Volumes: []api.VolumeFree{c.volume()}}
	c.mu.RLock()
	el := c.elector
	c.mu.RUnlock()
	if el != nil {
		out.Election = true
		out.Leases = append(out.Leases, el.Status())
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
