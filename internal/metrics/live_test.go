package metrics

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestIsHarvestQuery(t *testing.T) {
	for _, c := range []struct {
		q    string
		want bool
	}{
		{`max by (cluster, svm) (last_over_time(lun_labels[2h]))`, true},
		{`sum(rate(volume_total_ops{cluster="a"}[5m]))`, true},
		{`snapmirror_lag_time`, true},
		// SANset's own Harvest template (FC LIF WWPNs) is in Harvest's database too.
		{`max by (cluster, svm, lif, wwpn, home_node, home_port, state) (last_over_time(fc_lif_labels[6h]))`, true},
		{`max(sanset_powermax_volume_write_latency_ms{volume="lun_01"})`, false}, // in quotes
		{`max by (lun, volume) (sanset_aria_vm_latency_ms)`, false},              // label names
		{`max(avg_over_time(sanset_mds_port_tx_bytes[5m]))`, false},
		{`x{a='lun_x'} or headroom_cpu_current_utilization`, true},
		// Label names are not metric names.
		{`sum by (volume_name) (sanset_x)`, false},
		{`sum(sanset_x) by (volume_name, node_name)`, false},
		{`sum without (node_name) (sanset_x)`, false},
		{`sanset_x{node_name="a"}`, false},
		{`sanset_x{node_name=~"a|b", volume_uuid!="c"}`, false},
		{`x{node_name="a"}`, false},
		{`a / on(node_name) group_left(volume_name) b`, false},
		{`a / ignoring(lun_id) group_right(svm_name) b`, false},
		{`rate(volume_read_ops[5m])`, true},
		{`rate(volume_read_ops{svm="s"}[5m] offset 1h)`, true},
		{`max_over_time(node_cpu_busy[1h:5m])`, true},
		{`lun_avg_latency{cluster="c"} / on(node) group_left node_labels`, true},
		{`lun_avg_latency{cluster="c"} * on(node) group_left(node_name) node_labels`, true},
		{`{__name__="volume_size", svm="s"}`, true},
		{`{__name__="sanset_x", volume="v"}`, false},
		// Regex name matchers (iomix, the NetApp delay centers) route too.
		{`sum by (cluster, svm, volume, lun) (avg_over_time({__name__=~"lun_read_ops|lun_write_ops",cluster=~"c1"}[15m]))`, true},
		{`sum by (x) (avg_over_time({__name__=~"lun_read_ops",cluster=~"c1"}[15m]))`, true},
		{`max by (cluster) (avg_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",svm=~"a|b"}[15m])) / 1000`, true},
		{`count by (version) (last_over_time({__name__=~"poller_status|metadata_component_status",version!=""}[2h]))`, true},
		{`{__name__=~"^(lun_.*)$"}`, true},
		{`sum(avg_over_time({__name__=~"sanset_powerflex_volume_(read|write)_iops",system=~"p"}[15m]))`, false},
		{`{__name__=~"lun_read_ops|sanset_x"}`, false}, // mixed: stays on SANset's
		{`{__name__!~"lun_.*", a="b"}`, false},
		{`label_replace(volume_size, "node_x", "$1", "volume", "(.*)")`, true},
		{`count_values("volume_x", sanset_y)`, false},
		{`sum by (lun) (sanset_aria_vm_latency_ms) > bool 5`, false},
		// sanset_ metrics are never read from Harvest's database.
		{`sanset_x / on(volume) lun_labels`, false},
		{`sanset_powerflex_volume_write_latency_ms`, false},
		{`max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m]))`, false},
	} {
		if got := IsHarvestQuery(c.q); got != c.want {
			t.Errorf("%s: got %v", c.q, got)
		}
	}
}

// fakeVM answers query_range with one series naming which server it is.
func fakeVM(t *testing.T, name string, hits *[]string, mu *sync.Mutex) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*hits = append(*hits, name)
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{
			map[string]any{"metric": map[string]string{"from": name}, "values": [][2]any{{1, "1"}}}}}})
	}))
}

func TestRoutes(t *testing.T) {
	var hits []string
	var mu sync.Mutex
	builtin, ext, harv := fakeVM(t, "builtin", &hits, &mu), fakeVM(t, "external", &hits, &mu), fakeVM(t, "harvest", &hits, &mu)
	defer builtin.Close()
	defer ext.Close()
	defer harv.Close()
	rt := &Routes{}
	c := &VMClient{URL: builtin.URL, Routes: rt}
	q := func(s string) string {
		ser, err := c.QueryRange(context.Background(), s, time.Unix(0, 0), time.Unix(60, 0), time.Minute)
		if err != nil || len(ser) != 1 {
			t.Fatalf("%s: %v", s, err)
		}
		return ser[0].Labels["from"]
	}
	for _, c := range []struct {
		main, harvest *VMClient
		q, want       string
	}{
		{nil, nil, "lun_labels", "builtin"},
		{&VMClient{URL: ext.URL}, nil, "lun_labels", "external"},
		{&VMClient{URL: ext.URL}, nil, "sanset_x", "external"},
		{nil, &VMClient{URL: harv.URL}, "lun_labels", "harvest"},
		{nil, &VMClient{URL: harv.URL}, "sanset_x", "builtin"},
		{&VMClient{URL: ext.URL}, &VMClient{URL: harv.URL}, "volume_size", "harvest"},
		{&VMClient{URL: ext.URL}, &VMClient{URL: harv.URL}, "sanset_x", "external"},
	} {
		rt.Set(c.main, c.harvest)
		if got := q(c.q); got != c.want {
			t.Errorf("%s: got %s want %s", c.q, got, c.want)
		}
	}
}

func TestTeeWritesBoth(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	var extAuth string
	srv := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			zr, _ := gzip.NewReader(r.Body)
			b, _ := io.ReadAll(zr)
			mu.Lock()
			got[name] += string(b)
			if name == "ext" {
				extAuth = r.Header.Get("Authorization") + " " + r.URL.Path
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	prim, ext := srv("prim"), srv("ext")
	defer prim.Close()
	defer ext.Close()
	tok := t.TempDir() + "/tok"
	os.WriteFile(tok, []byte("s3cret\n"), 0o600)
	tee := &Tee{Primary: &Writer{URL: prim.URL}}
	w, err := NewExternalWriter(ext.URL+"/", "", config.MetricsRead{BearerTokenFile: tok})
	if err != nil {
		t.Fatal(err)
	}
	tee.SetExtra(w, ext.URL)
	defer tee.SetExtra(nil, "")
	s := []Sample{NewSample("sanset_x", 1, time.UnixMilli(1000), L("a", "b"))}
	if err := tee.Write(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		done := got["ext"] != ""
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	want := `sanset_x{a="b"} 1 1000` + "\n"
	if got["prim"] != want || got["ext"] != want {
		t.Fatalf("prim %q ext %q", got["prim"], got["ext"])
	}
	if extAuth != "Bearer s3cret /api/v1/import/prometheus" {
		t.Fatalf("ext auth/path %q", extAuth)
	}
}

func TestTeeExtraDownNeverFailsPrimary(t *testing.T) {
	prim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer prim.Close()
	tee := &Tee{Primary: &Writer{URL: prim.URL}}
	tee.SetExtra(&Writer{URL: "http://127.0.0.1:1/api/v1/import/prometheus"}, "down")
	defer tee.SetExtra(nil, "")
	for range 200 { // more than the queue holds: oldest batches drop, nothing blocks
		if err := tee.Write(context.Background(), []Sample{NewSample("x", 1, time.Now())}); err != nil {
			t.Fatal(err)
		}
	}
	if tee.Extra() != "down" {
		t.Fatal(tee.Extra())
	}
}

func TestParseExposition(t *testing.T) {
	in := `# HELP lun_labels x
# TYPE lun_labels gauge
lun_labels{cluster="c1",svm="s",lun="l\"1",path="/vol/v/l1"} 1
volume_size{cluster="c1",volume="v",instance="h:1",} 1.5e+09
up 1 1700000000000
`
	now := time.UnixMilli(5000)
	s, err := ParseExposition(strings.NewReader(in), now, []Label{{"instance", "harvest01:12990"}, {"job", "harvest"}})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, x := range s {
		x.AppendText(&b)
	}
	want := `lun_labels{cluster="c1",instance="harvest01:12990",job="harvest",lun="l\"1",path="/vol/v/l1",svm="s"} 1 5000
volume_size{cluster="c1",instance="h:1",job="harvest",volume="v"} 1.5e+09 5000
up{instance="harvest01:12990",job="harvest"} 1 1700000000000
`
	if b.String() != want {
		t.Fatalf("got\n%s", b.String())
	}
	if _, err := ParseExposition(strings.NewReader("bad line here\n"), now, nil); err == nil {
		t.Fatal("want error")
	}
}

func TestScrapeExporter(t *testing.T) {
	var method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		io.WriteString(w, "lun_labels{cluster=\"c1\"} 1\n")
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	s, n, err := ScrapeExporter(context.Background(), srv.Client(), host, time.Unix(60, 0))
	if err != nil || len(s) != 1 || n == 0 {
		t.Fatal(s, n, err)
	}
	if method != "GET" || path != "/metrics" {
		t.Fatal(method, path)
	}
	if s[0].Key() != `lun_labels{cluster="c1",instance="`+host+`",job="harvest"}` {
		t.Fatal(s[0].Key())
	}
}
