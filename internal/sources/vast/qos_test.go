package vast

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sim"
)

func TestQoSPolicyOf(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     QoSPolicy
	}{
		{"flat, policy_type, strings", `{"id":7,"name":"p","policy_type":"STATIC","max_reads_iops":"3000","max_writes_iops":1000,"max_reads_bw_mbps":0}`,
			QoSPolicy{ID: "7", Name: "p", Mode: "static", ReadIOPS: 3000, WriteIOPS: 1000}},
		{"static_limits, total", `{"id":1,"name":"g","mode":"STATIC","static_limits":{"max_iops":20000,"max_reads_iops":null,"min_reads_iops":100}}`,
			QoSPolicy{ID: "1", Name: "g", Mode: "static", TotalIOPS: 20000}},
		{"static_limits bw", `{"id":2,"name":"bw","static_limits":{"max_reads_bw_mbps":1000,"max_writes_bw_mbps":500}}`,
			QoSPolicy{ID: "2", Name: "bw", Mode: "static", ReadMBs: 1000, WriteMBs: 500}},
		{"capacity per TB", `{"id":3,"name":"c","mode":"USED_CAPACITY","capacity_limits":{"max_reads_iops_per_tb":500,"max_writes_bw_mbps_per_tb":25}}`,
			QoSPolicy{ID: "3", Name: "c", Mode: "used_capacity", PerTB: true, ReadIOPS: 500, WriteMBs: 25}},
		{"flat per TB, no mode", `{"id":4,"max_iops_per_tb":100}`,
			QoSPolicy{ID: "4", Mode: "capacity", PerTB: true, TotalIOPS: 100}},
		{"no limits", `{"id":5,"name":"none","mode":"STATIC","static_limits":{}}`,
			QoSPolicy{ID: "5", Name: "none", Mode: "static"}},
	} {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.in), &m); err != nil {
			t.Fatal(err)
		}
		if got := qosPolicyOf(obj(m)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestQoSSamples(t *testing.T) {
	inv := &Inventory{Name: "v", Cluster: "vast-01", QoSRead: true,
		QoSPolicies: []QoSPolicy{{ID: "1", Name: "gold", Mode: "static", TotalIOPS: 20000}, {ID: "2", Name: "bw", Mode: "static", ReadMBs: 1000, WriteMBs: 500}},
		Views:       []View{{ID: "4", Path: "/block/ss-01", QoSPolicy: "1"}, {ID: "5", Path: "/k8s", QoSPolicy: "bw"}, {ID: "6", Path: "/x", QoSPolicy: "gone"}, {ID: "7", Name: "only-name"}},
	}
	got := rows(State(inv, time.Now()), "sanset_vast_view_qos_", "sanset_vast_qos_policies")
	want := []string{
		"sanset_vast_qos_policies{} 2",
		"sanset_vast_view_qos_info{mode=static policy=bw view=/k8s} 1",
		"sanset_vast_view_qos_info{mode=static policy=gold view=/block/ss-01} 1",
		"sanset_vast_view_qos_max_iops{dir=total policy=gold view=/block/ss-01} 20000",
		"sanset_vast_view_qos_max_mbs{dir=read policy=bw view=/k8s} 1000",
		"sanset_vast_view_qos_max_mbs{dir=write policy=bw view=/k8s} 500",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Not read (404): no QoS series at all, not even the count.
	inv.QoSRead = false
	if got := rows(State(inv, time.Now()), "sanset_vast_view_qos_", "sanset_vast_qos_policies"); len(got) != 0 {
		t.Errorf("not read: %v", got)
	}
}

// rows prints the samples whose name starts with one of the prefixes, with
// labels other than instance and cluster, sorted.
func rows(ss []metrics.Sample, prefixes ...string) []string {
	var out []string
	for _, s := range ss {
		ok := false
		for _, p := range prefixes {
			ok = ok || strings.HasPrefix(s.Name, p)
		}
		if !ok {
			continue
		}
		var ls []string
		for _, l := range s.Labels {
			if l.Name != "instance" && l.Name != "cluster" {
				ls = append(ls, l.Name+"="+l.Value)
			}
		}
		out = append(out, fmt.Sprintf("%s{%s} %g", s.Name, strings.Join(ls, " "), s.Value))
	}
	sort.Strings(out)
	return out
}

// Every sim release: policies read in one call, views joined to them by
// the label the volumes carry; on the bad day vast-01's block view volumes
// sit near the 20000 IOPS cap. A VMS without qospolicies (404) is absent.
func TestQoSFromSim(t *testing.T) {
	for _, bad := range []bool{false, true} {
		e := sim.New(sim.Small, 1)
		if bad {
			e.MakeBadDay()
		}
		for k := range 3 {
			srv := httptest.NewServer(e.VAST(k))
			c, err := New(source(t, srv.URL, k == 2), nil)
			if err != nil {
				t.Fatal(err)
			}
			col := NewCollector(c, t.TempDir())
			r, err := col.Cycle(context.Background(), time.Now())
			srv.Close()
			if err != nil {
				t.Fatalf("%d: %v", k, err)
			}
			info := rows(r.State, "sanset_vast_view_qos_info")
			want := []string{fmt.Sprintf("sanset_vast_view_qos_info{mode=static policy=bw-1000r-500w view=/block/ss-%02d} 1", k+1)}
			if k == 0 {
				want = []string{"sanset_vast_view_qos_info{mode=static policy=block-20k-iops view=/block/ss-01} 1",
					"sanset_vast_view_qos_info{mode=used_capacity policy=per-tb-capacity view=/k8s} 1"}
			}
			if strings.Join(info, "\n") != strings.Join(want, "\n") {
				t.Errorf("vast %d: %v, want %v", k, info, want)
			}
			if k != 0 {
				continue
			}
			// The volumes carry the same view label; on the bad day they sum near the cap.
			var sum float64
			for _, s := range r.Samples {
				if (s.Name == "sanset_vast_volume_read_iops" || s.Name == "sanset_vast_volume_write_iops") && label(s, "view") == "/block/ss-01" {
					sum += s.Value
				}
			}
			ratio := sum / sim.VASTQoSIOPS
			if bad && (ratio < 0.95 || ratio > 0.99) || !bad && ratio > 0.9 {
				t.Errorf("bad=%v: block view volumes at %.2f of the cap", bad, ratio)
			}
		}
	}
	// No qospolicies on this VMS: absent, no QoS series.
	e := sim.New(sim.Small, 1)
	h := e.VAST(0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/qospolicies/") {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL, false), nil)
	inv, err := c.ReadInventory(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if inv.QoSRead || !strings.Contains(strings.Join(inv.Absent, ","), "qospolicies") || len(inv.Problems) != 0 {
		t.Errorf("absent %v problems %v read %v", inv.Absent, inv.Problems, inv.QoSRead)
	}
}

func label(s metrics.Sample, n string) string {
	for _, l := range s.Labels {
		if l.Name == n {
			return l.Value
		}
	}
	return ""
}
