package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestExcludedClusterNowhere walks the list endpoints with a NetApp cluster
// (or one SVM) left out on Settings > NetApp and checks that nothing of it
// shows: no cluster name, SVM, volume, LUN or NAA in any answer. Taking the
// exclude off brings them back (the walk sees them again).
func TestExcludedClusterNowhere(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Full)
	l := e.NALuns[0]
	naa := ontap.NAAPrefix + l.Serial
	run := func(ex []config.NetAppExclude) map[string]string {
		metrics.SetNetAppExclude(ex)
		defer metrics.SetNetAppExclude(nil)
		in := e.Inputs
		if in.ONTAP != nil {
			c := *in.ONTAP
			c.Volumes = append([]ontap.Volume(nil), c.Volumes...)
			c.LUNs = append([]ontap.LUN(nil), c.LUNs...)
			c.LIFs = append([]ontap.LIF(nil), c.LIFs...)
			c.Excluded = nil
			c.DropExcluded()
			in.ONTAP = &c
		}
		in.EMS = nil // the collector drops excluded clusters' events on load (ontap.LoadEvents)
		for _, ev := range e.Inputs.EMS {
			if !metrics.NetAppExcluded(ev.Cluster, ev.SVM) {
				in.EMS = append(in.EMS, ev)
			}
		}
		db := filepath.Join(t.TempDir(), "topology.db")
		if len(ex) > 0 { // the snapshot built before the exclude was set: its history carries on
			metrics.SetNetAppExclude(nil)
			before := e.Inputs
			if _, err := topology.Build(context.Background(), db, e.Exports, before); err != nil {
				t.Fatal(err)
			}
			metrics.SetNetAppExclude(ex)
		}
		if _, err := topology.Build(context.Background(), db, e.Exports, in); err != nil {
			t.Fatal(err)
		}
		vm := httptest.NewServer(&demo.Metrics{E: e})
		defer vm.Close()
		snaps := &Snapshots{}
		if err := snaps.LoadFile(db); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(snaps.Close)
		srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}
		h := srv.Handler()
		out := map[string]string{}
		for _, p := range walkPaths(l.Cluster, l.LUN, l.Volume, naa) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
			out[p] = rec.Body.String()
		}
		return out
	}
	needles := []string{l.Cluster, naa, strings.ToLower(l.Serial), l.Volume}
	hit := func(body string, needles []string) string {
		b := strings.ToLower(body)
		for _, n := range needles {
			if n != "" && strings.Contains(b, strings.ToLower(n)) {
				return n
			}
		}
		return ""
	}
	// Control: with nothing left out the walk does see the cluster.
	seen := 0
	for _, body := range run(nil) {
		if hit(body, needles) != "" {
			seen++
		}
	}
	if seen < 5 {
		t.Fatalf("control walk sees the cluster in only %d answers: the test checks nothing", seen)
	}
	for _, c := range []struct {
		name    string
		ex      []config.NetAppExclude
		needles []string // an SVM left out leaves the rest of its cluster: only its own LUN and volume must go
	}{
		{"cluster", []config.NetAppExclude{{Cluster: l.Cluster}}, needles},
		{"svm", []config.NetAppExclude{{Cluster: l.Cluster, SVM: l.SVM}}, needles[1:]},
	} {
		for p, body := range run(c.ex) {
			if p == "/api/settings/netapp" || strings.HasPrefix(p, "/api/arrays/") {
				continue
			}
			if n := hit(body, c.needles); n != "" {
				i := strings.Index(strings.ToLower(body), strings.ToLower(n))
				t.Errorf("%s excluded: %s still shows %q: ...%s...", c.name, p, n, body[max(0, i-60):min(len(body), i+80)])
			}
		}
	}
}

// walkPaths are the list and detail endpoints the exclude walks read.
func walkPaths(cluster, lun, volume, naa string) []string {
	return []string{
		"/api/luns?limit=500", "/api/luns?array=" + cluster, "/api/luns/" + naa, "/api/luns/" + naa + "/health",
		"/api/search?q=" + url.QueryEscape(lun), "/api/search?q=" + url.QueryEscape(volume), "/api/search?q=" + url.QueryEscape(cluster),
		"/api/summary", "/api/arrays", "/api/arrays/" + cluster, "/api/groups", "/api/facets", "/api/problems", "/api/insights",
		"/api/capacity?window=30d", "/api/capacity/summary", "/api/capacity/overview", "/api/capacity/groups", "/api/capacity/owners",
		"/api/reclaim?limit=500", "/api/reclaim/idle", "/api/reclaim/netapp", "/api/health/scores?limit=500", "/api/heatmap",
		"/api/estate", "/api/estate/slow", "/api/ontap/events", "/api/ontap/volumes", "/api/protection", "/api/ransomware",
		"/api/replication", "/api/events", "/api/changes", "/api/checks", "/api/alerts", "/api/brief", "/api/report",
		"/api/sources", "/api/freshness", "/api/clusters", "/api/neighbours", "/api/contention", "/api/lunstats", "/api/ontapstats",
		"/api/export/estate/luns", "/api/export/estate/arrays", "/api/outliers", "/api/sites/objects", "/api/fabric/devices", "/api/triage",
	}
}

// A source taken out of the config leaves every topology answer at the next
// build (its saved inventory stays on disk, topology.Inputs.Only).
func TestRemovedSourceNowhere(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 64, VMs: 800})
	if len(e.Inputs.PowerMax) < 2 {
		t.Fatalf("demo has %d PowerMax sources", len(e.Inputs.PowerMax))
	}
	gone := e.Inputs.PowerMax[0]
	var arrays []string
	for _, a := range gone.Arrays {
		arrays = append(arrays, a.Array)
	}
	in := e.Inputs
	in.PowerMax = nil
	for _, p := range e.Inputs.PowerMax {
		if p.Source != gone.Source {
			in.PowerMax = append(in.PowerMax, p)
		}
	}
	walk := func(in topology.Inputs) map[string]string {
		db := filepath.Join(t.TempDir(), "topology.db")
		if _, err := topology.Build(context.Background(), db, e.Exports, in); err != nil {
			t.Fatal(err)
		}
		snaps := &Snapshots{}
		if err := snaps.LoadFile(db); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(snaps.Close)
		// No metrics store: the series of a removed source stay there for hours
		// (bounded by each page's look-back); the topology must not keep it at all.
		h := (&Server{Snaps: snaps}).Handler()
		out := map[string]string{}
		for _, p := range walkPaths(arrays[0], "", "", "naa.x") {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
			out[p] = rec.Body.String()
		}
		return out
	}
	seen := 0
	for _, body := range walk(e.Inputs) {
		if strings.Contains(body, arrays[0]) {
			seen++
		}
	}
	if seen < 3 {
		t.Fatalf("control walk sees array %s in only %d answers", arrays[0], seen)
	}
	for p, body := range walk(in) {
		body = naaToken.ReplaceAllString(body, "naa.") // a device vCenter still reports carries its array in its NAA
		if strings.HasPrefix(p, "/api/arrays/") || strings.HasPrefix(p, "/api/search") {
			continue // asking for a name that is gone says so
		}
		for _, n := range append(arrays, gone.Source) {
			if i := strings.Index(body, n); i >= 0 {
				t.Errorf("source %s removed: %s still shows %q: ...%s...", gone.Source, p, n, body[max(0, i-60):min(len(body), i+80)])
				break
			}
		}
	}
}

var naaToken = regexp.MustCompile(`naa\.[0-9a-fA-F]+`)
