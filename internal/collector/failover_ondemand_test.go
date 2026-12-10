package collector

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// During a failover a live read reaches a standby that knows no leader, or
// one whose leader just died. Before, the answers were "no MDS source on
// this collector" (404) and a bare 502; now a 503 that says what is going on.
func TestOndemandDuringFailover(t *testing.T) {
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.PeerService = "0.0.1"      // holder "127" + "." + this = 127.0.0.1
	cfg.Collector.Listen = "127.0.0.1:21101" // nothing listens here (slot 7 port block)
	c, _ := New(cfg, &memSink{})
	h := c.Handler()
	for _, tc := range []struct {
		name, holder, want string
	}{
		{"no leader known", "", "no collector is leading right now"},
		{"leader gone", "127", "the leading collector 127 does not answer"},
	} {
		holder := tc.holder
		c.mu.Lock()
		c.leading, c.holder = false, func() string { return holder }
		c.mu.Unlock()
		for _, path := range []string{"/ondemand/mds/itl?source=mds-a&side=initiator&port=fc1/1&vsan=10&initiator=x", "/ondemand/powermax/device?source=u1&array=1&device=00A"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), tc.want) || rec.Header().Get("Retry-After") == "" {
				t.Errorf("%s %s: %d %q, want 503 saying %q", tc.name, path, rec.Code, rec.Body.String(), tc.want)
			}
		}
	}
	// Without election (holder nil) the process serves itself, as before.
	c.mu.Lock()
	c.leading, c.holder = false, nil
	c.mu.Unlock()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ondemand/mds/itl?source=mds-a", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("no election: %d, want the local 404", rec.Code)
	}
}
