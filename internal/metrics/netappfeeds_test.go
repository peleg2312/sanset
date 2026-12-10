package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// feedFake answers the chooser's marker and Harvest queries, and records the rest.
type feedFake struct {
	mu   sync.Mutex
	seen []string
}

func (f *feedFake) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]Series, error) {
	one := func(l map[string]string) Series { return Series{Labels: l, Points: [][2]float64{{0, 1}}} }
	switch {
	case strings.Contains(q, "sanset_ontap_direct_info"):
		return []Series{
			// c1: read directly (all kinds) and by Unified Manager: direct wins.
			one(map[string]string{"cluster": "c1", "sanset_source": "ontap-rest", "kinds": "inventory,paths,perf,events", "prefer": "direct"}),
			one(map[string]string{"cluster": "c1", "sanset_source": "aiqum", "kinds": "inventory,paths,perf,events", "prefer": "direct"}),
			// c2: Console (inventory only) and Harvest (inventory, perf): Harvest wins both.
			one(map[string]string{"cluster": "c2", "sanset_source": "console", "kinds": "inventory", "prefer": "direct"}),
			// c3: Console only for inventory; Harvest has only perf for it.
			one(map[string]string{"cluster": "c3", "sanset_source": "console", "kinds": "inventory", "prefer": "direct"}),
		}, nil
	case strings.Contains(q, "volume_labels|lun_labels"):
		return []Series{one(map[string]string{"cluster": "c2"}), one(map[string]string{"cluster": "h1"})}, nil
	case strings.Contains(q, "lun_total_ops|lun_read_ops"):
		return []Series{one(map[string]string{"cluster": "c2"}), one(map[string]string{"cluster": "c3"}), one(map[string]string{"cluster": "h1"})}, nil
	case strings.Contains(q, "group by (cluster)"):
		return nil, nil
	}
	f.mu.Lock()
	f.seen = append(f.seen, q)
	f.mu.Unlock()
	return nil, nil
}

// TestNetAppFeedsPerKind: per cluster and kind the best reader that has the
// data wins, and each query asks every reader only for what it wins.
func TestNetAppFeedsPerKind(t *testing.T) {
	f := &feedFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		ser, _ := f.QueryRange(r.Context(), r.Form.Get("query"), time.Time{}, time.Time{}, 0)
		res := []any{}
		for _, s := range ser {
			res = append(res, map[string]any{"metric": s.Labels, "values": [][2]any{{1, "1"}}})
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": res}})
	}))
	defer srv.Close()
	c := &VMClient{URL: srv.URL}
	SetNetAppDirect(true)
	defer SetNetAppDirect(false)
	if err := RefreshNetAppDirect(context.Background(), c, time.Now()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"c1/inventory": "ontap-rest", "c1/perf": "ontap-rest", "c1/events": "ontap-rest",
		"c2/inventory": "harvest", "c2/perf": "harvest",
		"c3/inventory": "console", "c3/perf": "harvest",
	}
	got := map[string]string{}
	for _, fd := range NetAppFeeds() {
		got[fd.Cluster+"/"+fd.Kind] = fd.Source
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q (all %v)", k, got[k], v, got)
		}
	}
	if _, err := c.queryNetAppSplit(context.Background(), `sum by (cluster) (lun_total_ops) and on (cluster) volume_labels`, time.Now(), time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.seen, "\n")
	for _, s := range []string{
		`lun_total_ops{sanset_source="ontap-rest",cluster=~"c1"}`,
		`volume_labels{sanset_source="ontap-rest",cluster=~"c1"}`,
		`volume_labels{sanset_source="console",cluster=~"c3"}`,
		`lun_total_ops{sanset_source="console",cluster="__sanset_none__"}`,
	} {
		if !strings.Contains(joined, s) {
			t.Errorf("no %s in\n%s", s, joined)
		}
	}
	if strings.Contains(joined, `sanset_source="aiqum"`) {
		t.Errorf("Unified Manager asked though the direct read wins everything:\n%s", joined)
	}
	if !strings.Contains(joined, `lun_total_ops{sanset_source="",cluster!~"c1"}`) || !strings.Contains(joined, `volume_labels{sanset_source="",cluster!~"c1|c3"}`) {
		t.Errorf("Harvest half not limited per kind:\n%s", joined)
	}
	if NetAppKind("lun_map_labels") != "paths" || NetAppKind("ems_events") != "events" || NetAppKind("volume_size") != "inventory" || NetAppKind("lun_avg_read_latency") != "perf" {
		t.Errorf("kinds wrong")
	}
}
