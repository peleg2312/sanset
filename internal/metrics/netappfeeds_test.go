package metrics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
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

// TestNetAppSplitOverTime: a range query reads each reader for the time it
// fed: Harvest before the direct reader's first marker, the direct reader
// after, never both for one step; the answers join into one series. Harvest
// has no c1 now (else Harvest wins throughout: it is the main NetApp source).
func TestNetAppSplitOverTime(t *testing.T) {
	const step = 300
	t0 := time.Unix(1_800_000_000/step*step, 0) // aligned
	start, end := t0, t0.Add(6*step*time.Second)
	directFrom := t0.Unix() + 3*step // the direct reader's first marker
	type ask struct {
		q          string
		start, end int64
	}
	var mu sync.Mutex
	var asks []ask
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		q := r.Form.Get("query")
		s, _ := strconv.ParseInt(r.Form.Get("start"), 10, 64)
		e, _ := strconv.ParseInt(r.Form.Get("end"), 10, 64)
		res := []any{}
		vals := func(from, to int64, v string) [][2]any {
			var out [][2]any
			for ts := max(from, s); ts <= min(to, e); ts += step {
				out = append(out, [2]any{ts, v})
			}
			return out
		}
		switch {
		case strings.Contains(q, "sanset_ontap_direct_info"):
			res = append(res, map[string]any{"metric": map[string]string{"cluster": "c1", "sanset_source": "ontap-rest", "kinds": "inventory,paths,perf,events", "prefer": "direct"},
				"values": vals(directFrom, e, "1")})
		case strings.Contains(q, "group by (cluster)"):
			// Harvest has c2 only (c1 left Harvest when the direct reader came).
			res = append(res, map[string]any{"metric": map[string]string{"cluster": "c2"}, "values": vals(s, e, "1")})
		default:
			mu.Lock()
			asks = append(asks, ask{q, s, e})
			mu.Unlock()
			v := "2" // Harvest
			if strings.Contains(q, `sanset_source="ontap-rest"`) {
				v = "1"
			}
			res = append(res, map[string]any{"metric": map[string]string{}, "values": vals(s, e, v)})
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": res}})
	}))
	defer srv.Close()
	c := &VMClient{URL: srv.URL}
	SetNetAppDirect(true)
	defer SetNetAppDirect(false)
	if err := RefreshNetAppDirect(context.Background(), c, end); err != nil {
		t.Fatal(err)
	}
	ser, err := c.queryNetAppSplit(context.Background(), `max(lun_avg_write_latency{cluster="c1"})`, start, end, step*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(ser) != 1 {
		t.Fatalf("%d series, want 1 joined: %+v", len(ser), ser)
	}
	var got []string
	for _, p := range ser[0].Points {
		got = append(got, strconv.FormatInt(int64(p[0])-t0.Unix(), 10)+"="+strconv.FormatFloat(p[1], 'f', -1, 64))
	}
	want := "0=2 300=2 600=2 900=1 1200=1 1500=1 1800=1"
	if strings.Join(got, " ") != want {
		t.Errorf("points %v, want %s (asks %+v)", got, want, asks)
	}
	for _, a := range asks {
		direct := strings.Contains(a.q, `sanset_source="ontap-rest",cluster=~`)
		switch {
		case direct && a.start < directFrom:
			t.Errorf("direct asked before its first marker: %+v", a)
		case !direct && strings.Contains(a.q, `sanset_source=""}`) && a.end >= directFrom:
			t.Errorf("Harvest (all clusters) asked for the direct reader's time: %+v", a)
		}
	}
}

// TestNetAppSplitSegmentsSteady: with the same readers throughout, one query per
// reader over the whole range (as before).
func TestNetAppSplitSegmentsSteady(t *testing.T) {
	m := []Series{{Labels: map[string]string{"cluster": "c1", "sanset_source": "ontap-rest", "kinds": "perf"}, Points: [][2]float64{{0, 1}, {60, 1}, {120, 1}}}}
	segs := netAppSegmentsOf(m, nil, false, time.Unix(0, 0), time.Unix(120, 0), time.Minute)
	if len(segs) != 1 || segs[0].win["c1"]["perf"] != "ontap-rest" {
		t.Fatalf("segs %+v", segs)
	}
	// Down for a while (the 15-minute lookback ran out): Harvest's in between.
	m[0].Points = [][2]float64{{0, 1}, {180, 1}}
	segs = netAppSegmentsOf(m, nil, false, time.Unix(0, 0), time.Unix(180, 0), time.Minute)
	if len(segs) != 3 || segs[1].win["c1"]["perf"] != "" || segs[1].from.Unix() != 60 || segs[1].to.Unix() != 120 {
		t.Fatalf("segs %+v", segs)
	}
	// Harvest has perf for c1: Harvest wins throughout (Harvest first; a direct
	// reader only fills what Harvest lacks).
	segs = netAppSegmentsOf(m, map[string]map[string]bool{"c1": {"perf": true}}, false, time.Unix(0, 0), time.Unix(180, 0), time.Minute)
	if len(segs) != 1 || segs[0].win["c1"]["perf"] != "" {
		t.Fatalf("segs %+v", segs)
	}
}
