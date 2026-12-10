package sim

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontaprest"
)

// autoSource runs a type netapp source (found on its own) against h.
func autoSource(t *testing.T, name string, h *httptest.Server) *ontaprest.Auto {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("sim\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte(fmt.Sprintf("sources:\n  - {name: %s, type: netapp, url: %q, username: sim, password_file: %s, budget: {max_calls_per_second: 1000, max_sessions: 4}}\n", name, h.URL, pw)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].Type != config.TypeONTAPRest {
		t.Fatalf("type netapp read as %q, want %q", cfg.Sources[0].Type, config.TypeONTAPRest)
	}
	return ontaprest.NewAuto(cfg.Sources[0], h.Client().Transport)
}

func clusterOnly(ss []metrics.Sample, cluster string) []metrics.Sample {
	var out []metrics.Sample
	for _, s := range ss {
		for _, l := range s.Labels {
			if l.Name == "cluster" && l.Value == cluster && !strings.HasPrefix(s.Name, "sanset_netapp_") {
				out = append(out, s)
			}
		}
	}
	return out
}

func sourceOf(s metrics.Sample) string {
	for _, l := range s.Labels {
		if l.Name == ontaprest.SourceLabel {
			return l.Value
		}
	}
	return ""
}

// TestAIQUMMatchesDirect: a Unified Manager address is found on its own,
// every cluster behind it is read through the gateway, and its series equal
// the direct read of the same cluster, marked sanset_source="aiqum".
func TestAIQUMMatchesDirect(t *testing.T) {
	e := New(Small, 1)
	t0 := time.Date(2026, 12, 10, 10, 0, 30, 0, time.UTC)
	direct, _ := directCycle(t, e, 0, t0)
	ontaprest.ForgetDirect() // else the direct read keeps Unified Manager off ntap-01 (as it should)

	clock := t0
	ontapRestNow = func() time.Time { return clock } // directCycle's cleanup puts it back
	srv := httptest.NewTLSServer(e.AIQUM(2, false))
	defer srv.Close()
	a := autoSource(t, "aiqum-01", srv)
	a.SetClock(func() time.Time { return clock })
	ctx := context.Background()
	if _, err := a.Cycle(ctx, clock); err != nil {
		t.Fatalf("first cycle: %v", err)
	}
	if k := a.Detected().Kind; k != ontaprest.KindAIQUM {
		t.Fatalf("found %q, want aiqum", k)
	}
	clock = t0.Add(2 * time.Minute)
	r, err := a.Cycle(ctx, clock)
	if err != nil {
		t.Fatalf("second cycle: %v", err)
	}
	for _, s := range append(r.Samples, r.State...) {
		if strings.HasPrefix(s.Name, "sanset_netapp_") {
			continue
		}
		if v := sourceOf(s); v != ontaprest.ViaAIQUM {
			t.Fatalf("%s has sanset_source %q, want aiqum", s.Name, v)
		}
	}
	got := gotSeries(clusterOnly(r.Samples, ONTAPName(0)), clusterOnly(r.State, ONTAPName(0)))
	want := gotSeries(direct.Samples, direct.State)
	if len(got) == 0 || len(got) != len(want) {
		t.Fatalf("through Unified Manager %d series, directly %d; states %+v; warn %q", len(got), len(want), a.Clusters(), r.Pull.Warn)
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || (g != v && !(g-v < 1e-6 && v-g < 1e-6)) {
			t.Errorf("%s: through Unified Manager %v (present %v), directly %v", k, g, ok, v)
		}
	}
	if n := len(clusterOnly(r.State, ONTAPName(1))); n == 0 {
		t.Errorf("second cluster behind Unified Manager not read")
	}
	if st := a.Clusters(); len(st) != 2 || st[0].State != "read" {
		t.Errorf("cluster states %+v", st)
	}
}

// TestAIQUMExcludedNotPolled: an excluded cluster behind Unified Manager is
// not asked at all, and nothing of an excluded SVM is written.
func TestAIQUMExcludedNotPolled(t *testing.T) {
	e := New(Small, 1)
	metrics.SetNetAppExclude([]config.NetAppExclude{{Cluster: ONTAPName(1)}, {Cluster: ONTAPName(0), SVM: "svm_nas"}})
	defer metrics.SetNetAppExclude(nil)
	asked := map[string]int{}
	inner := e.AIQUM(2, false)
	srv := httptest.NewTLSServer(httpFunc(func(w httpRW, r *httpReq) {
		for i := 0; i < 2; i++ {
			if strings.Contains(r.URL.Path, simUUID("ontap/"+ONTAPName(i))) {
				asked[ONTAPName(i)]++
			}
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	a := autoSource(t, "aiqum-01", srv)
	r, err := a.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if asked[ONTAPName(1)] != 0 {
		t.Errorf("excluded cluster asked %d times", asked[ONTAPName(1)])
	}
	if asked[ONTAPName(0)] == 0 {
		t.Errorf("kept cluster not read")
	}
	for _, s := range append(r.Samples, r.State...) {
		for _, l := range s.Labels {
			if (l.Name == "svm" && l.Value == "svm_nas") || (l.Name == "cluster" && l.Value == ONTAPName(1) && !strings.HasPrefix(s.Name, "sanset_netapp_")) {
				t.Fatalf("excluded data written: %s %v", s.Name, s.Labels)
			}
		}
	}
	var ex bool
	for _, c := range a.Clusters() {
		ex = ex || (c.Name == ONTAPName(1) && c.State == "excluded")
	}
	if !ex {
		t.Errorf("excluded cluster not shown as excluded: %+v", a.Clusters())
	}
}

// TestAIQUMNoGateway: with the API gateway off, the clusters are listed with
// the plain reason, nothing else is asked.
func TestAIQUMNoGateway(t *testing.T) {
	e := New(Small, 1)
	srv := httptest.NewTLSServer(e.AIQUM(2, true))
	defer srv.Close()
	a := autoSource(t, "aiqum-01", srv)
	_, _ = a.Cycle(context.Background(), time.Now())
	st := a.Clusters()
	if len(st) != 2 || st[0].State != "no_gateway" || !strings.Contains(st[0].Why, "API Gateway") {
		t.Fatalf("states %+v", st)
	}
}

// TestConsoleVolumes: a Console agent is found on its own; its volumes come
// out as Harvest's volume series (inventory only), marked console.
func TestConsoleVolumes(t *testing.T) {
	e := New(Small, 1)
	srv := httptest.NewTLSServer(e.Console(2))
	defer srv.Close()
	a := autoSource(t, "console-01", srv)
	r, err := a.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if k := a.Detected().Kind; k != ontaprest.KindConsole {
		t.Fatalf("found %q, want console", k)
	}
	sizes := map[string]float64{}
	marker := false
	for _, s := range r.State {
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		if s.Name == "sanset_ontap_direct_info" && l["kinds"] == ontaprest.KindsConsole && l[ontaprest.SourceLabel] == ontaprest.ViaConsole {
			marker = true
		}
		if s.Name == "volume_size" && l["cluster"] == ONTAPName(0) {
			sizes[l["svm"]+"/"+l["volume"]] = s.Value
		}
	}
	if !marker {
		t.Errorf("no console marker with kinds=inventory")
	}
	vols := e.ONTAPVolumes(0)
	if len(sizes) != len(vols) {
		t.Fatalf("%d volume sizes, want %d", len(sizes), len(vols))
	}
	for _, v := range vols {
		if g := sizes[v.SVM+"/"+v.Name]; g != float64(v.Size) {
			t.Errorf("%s/%s size %v, want %d", v.SVM, v.Name, g, v.Size)
		}
	}
}

// TestDetectHarvestAndONTAP: a cluster address and a Harvest exporter are told apart.
func TestDetectHarvestAndONTAP(t *testing.T) {
	e := New(Small, 1)
	for _, tc := range []struct {
		h    *httptest.Server
		want string
	}{
		{httptest.NewTLSServer(e.ONTAPRest(0)), ontaprest.KindONTAP},
		{httptest.NewTLSServer(e.harvestBase(0)), ontaprest.KindHarvest},
	} {
		a := autoSource(t, "x", tc.h)
		_, _ = a.Cycle(context.Background(), time.Now())
		if k := a.Detected().Kind; k != tc.want {
			t.Errorf("found %q, want %q", k, tc.want)
		}
		tc.h.Close()
	}
}

type (
	httpRW  = http.ResponseWriter
	httpReq = http.Request
)

type httpFunc func(http.ResponseWriter, *http.Request)

func (f httpFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) { f(w, r) }
