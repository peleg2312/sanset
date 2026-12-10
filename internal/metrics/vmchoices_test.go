package metrics

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestWriteTarget(t *testing.T) {
	for _, tc := range []struct{ read, write, want string }{
		{"http://vm:8428", "", "http://vm:8428"},
		{"http://vmauth:8427/select/0/prometheus", "", "http://vmauth:8427/insert/0/prometheus"},
		// vmselect and vminsert on different ports: a host-only write URL takes the tenant of the read URL
		{"http://vmselect:8481/select/0/prometheus", "http://vminsert:8480", "http://vminsert:8480/insert/0/prometheus"},
		{"http://vmselect:8481/select/7:3/prometheus/", "http://vminsert:8480/", "http://vminsert:8480/insert/7:3/prometheus"},
		// a full write URL is used as typed (a /select/ one is converted)
		{"http://vmselect:8481/select/0/prometheus", "http://vminsert:8480/insert/5/prometheus", "http://vminsert:8480/insert/5/prometheus"},
		{"http://vm:8428", "http://other:8428", "http://other:8428"},
	} {
		if got := WriteTarget(tc.read, tc.write); got != tc.want {
			t.Errorf("WriteTarget(%q,%q) = %q, want %q", tc.read, tc.write, got, tc.want)
		}
	}
}

// A cluster read URL with no write_url writes on the same host; when that is
// wrong the log says to set write_url. With write_url it goes there.
func TestExternalWriterWriteURL(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	ins := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer ins.Close()
	sel := httptest.NewServer(http.NotFoundHandler()) // vmselect: no import path
	defer sel.Close()
	writeBackoff.Store(int64(time.Millisecond))
	defer writeBackoff.Store(int64(time.Second))
	s := []Sample{NewSample("m", 1, time.Now())}
	read := sel.URL + "/select/0/prometheus"

	w, err := NewExternalWriter(read, "", config.MetricsRead{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(context.Background(), s); err == nil || !strings.Contains(err.Error(), "write_url") {
		t.Fatalf("want an error that names write_url, got %v", err)
	}
	w, err = NewExternalWriter(read, ins.URL, config.MetricsRead{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/insert/0/prometheus/api/v1/import/prometheus" {
		t.Fatalf("paths %v", paths)
	}
}

// fakeVMAuth serves /replica/<i>/api/v1/query with each replica's newest
// heartbeat (0 = none, -1 = down) and records query_range paths.
func fakeVMAuth(beats []int64, routes bool) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var seen []string
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i int
		if _, err := fmt.Sscanf(r.URL.Path, "/replica/%d/api/v1/query", &i); err == nil && strings.HasSuffix(r.URL.Path, "/api/v1/query") {
			if !routes || i >= len(beats) {
				http.Error(w, "unsupported path", 400)
				return
			}
			if beats[i] < 0 {
				http.Error(w, "down", 502)
				return
			}
			if beats[i] == 0 {
				fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
				return
			}
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"%d"]}]}}`, beats[i])
			return
		}
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[]}}`)
	})), &seen
}

func TestReplicaPicker(t *testing.T) {
	now := time.Now()
	n := now.Unix()
	for _, tc := range []struct {
		name   string
		beats  []int64
		routes bool
		want   string
	}{
		{"both current: normal path", []int64{n, n - 30}, true, ""},
		{"replica 0 read-only and stale: read replica 1", []int64{n - 3600, n}, true, "/replica/1"},
		{"replica 1 stale: keep vmauth's order", []int64{n, n - 3600}, true, ""},
		{"replica 0 down: read replica 1", []int64{-1, n}, true, "/replica/1"},
		{"no heartbeat yet", []int64{0, 0}, true, ""},
		{"external database, no replica routes", []int64{n, n}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := fakeVMAuth(tc.beats, tc.routes)
			defer srv.Close()
			p := &ReplicaPicker{}
			own := &VMClient{URL: srv.URL}
			p.Check(context.Background(), own, now)
			if got := p.Prefix(); got != tc.want {
				t.Fatalf("prefix %q, want %q (%s)", got, tc.want, p.Found())
			}
			if p.Found() == "" {
				t.Fatal("no one-line finding")
			}
			c := &VMClient{URL: srv.URL, Replica: p}
			if _, err := c.QueryRange(context.Background(), "up", now.Add(-time.Hour), now, time.Minute); err != nil {
				t.Fatal(err)
			}
			if got := (*seen)[len(*seen)-1]; got != tc.want+"/api/v1/query_range" {
				t.Fatalf("read went to %q", got)
			}
		})
	}
	var nilp *ReplicaPicker
	if nilp.Prefix() != "" || nilp.Found() != "" {
		t.Fatal("nil picker")
	}
}

// A failed read on the preferred replica drops the preference at once.
func TestReplicaPickerFail(t *testing.T) {
	p := &ReplicaPicker{}
	s := "/replica/1"
	p.prefix.Store(&s)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 502) }))
	defer srv.Close()
	c := &VMClient{URL: srv.URL, Replica: p}
	if _, err := c.QueryRange(context.Background(), "up", time.Now().Add(-time.Hour), time.Now(), time.Minute); err == nil {
		t.Fatal("want an error")
	}
	if p.Prefix() != "" {
		t.Fatalf("prefix kept: %q", p.Prefix())
	}
}

func TestNetAppSites(t *testing.T) {
	defer SetNetAppSites(nil)
	defer SetNetAppDatacenters(nil)
	SetNetAppSites([]string{"maof", "fn"})
	// no collision found yet: nothing changes
	if got := QualifyNetApp("ntap1", "maof"); got != "ntap1" {
		t.Fatal(got)
	}
	q := `max by (cluster, svm, volume) (volume_total_ops{cluster=~"ntap1|ntap2"})`
	if netAppSiteQuery(q) != q {
		t.Fatal("query changed without a shared name")
	}
	SetNetAppDatacenters(map[string][]string{
		"ntap1": {"maof", "FN"},   // two sites: shared
		"ntap2": {"sim", "sim-b"}, // one cluster polled twice: not site names
		"ntap3": {"maof"},         // one site
	})
	if got := SharedNetAppClusters(); len(got) != 1 || got[0] != "ntap1" {
		t.Fatalf("shared %v", got)
	}
	for _, tc := range []struct{ c, dc, want string }{
		{"ntap1", "maof", "ntap1@maof"}, {"ntap1", "FN", "ntap1@fn"}, {"ntap1", "", "ntap1"}, {"ntap1", "other", "ntap1"},
		{"ntap2", "sim", "ntap2"}, {"ntap3", "maof", "ntap3"},
	} {
		if got := QualifyNetApp(tc.c, tc.dc); got != tc.want && !(tc.dc == "FN" && got == "ntap1@fn") {
			t.Errorf("Qualify(%s,%s) = %s, want %s", tc.c, tc.dc, got, tc.want)
		}
	}
	if c, s := SplitNetApp("ntap1@maof"); c != "ntap1" || s != "maof" {
		t.Fatal(c, s)
	}
	if c, s := SplitNetApp("odd@name"); c != "odd@name" || s != "" {
		t.Fatal(c, s)
	}
	for in, want := range map[string]string{
		`max by (cluster, svm, volume) (x)`:        `max by (cluster, svm, volume, datacenter) (x)`,
		`sum by (cluster, datacenter) (x)`:         `sum by (cluster, datacenter) (x)`,
		`x{cluster="ntap1@maof",volume="v"}`:       `x{cluster="ntap1",datacenter=~"(?i)maof",volume="v"}`,
		`x{cluster=~"ntap1@fn|ntap3",volume=~"v"}`: `x{cluster=~"ntap1|ntap3",volume=~"v"}`,
		`x{cluster="ntap3"}`:                       `x{cluster="ntap3"}`,
	} {
		if got := netAppSiteQuery(in); got != want {
			t.Errorf("rewrite %q\n got %q\nwant %q", in, got, want)
		}
	}
	ser := []Series{{Labels: map[string]string{"cluster": "ntap1", "datacenter": "maof"}}, {Labels: map[string]string{"cluster": "ntap1", "datacenter": "fn"}},
		{Labels: map[string]string{"cluster": "ntap3", "datacenter": "maof"}}}
	qualifyNetAppSeries(ser)
	if ser[0].Labels["cluster"] != "ntap1@maof" || ser[1].Labels["cluster"] != "ntap1@fn" || ser[2].Labels["cluster"] != "ntap3" {
		t.Fatalf("%v", ser)
	}
	// an exclude of "ntap1" leaves out both sites
	SetNetAppExclude([]config.NetAppExclude{{Cluster: "ntap1"}})
	defer SetNetAppExclude(nil)
	if !NetAppExcluded("ntap1@maof", "") || NetAppExcluded("ntap3", "") {
		t.Fatal("exclude by plain name")
	}
}

// Through the client: a Harvest read names the datacenter, and two sites'
// clusters of one name come back as two keys.
func TestNetAppSitesThroughClient(t *testing.T) {
	defer SetNetAppSites(nil)
	defer SetNetAppDatacenters(nil)
	SetNetAppSites([]string{"maof", "fn"})
	SetNetAppDatacenters(map[string][]string{"ntap1": {"maof", "fn"}})
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = r.Form.Get("query")
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"matrix","result":[
{"metric":{"cluster":"ntap1","datacenter":"maof","volume":"v"},"values":[[1,"1"]]},
{"metric":{"cluster":"ntap1","datacenter":"fn","volume":"v"},"values":[[1,"2"]]}]}}`)
	}))
	defer srv.Close()
	c := &VMClient{URL: srv.URL}
	ser, err := c.QueryRange(context.Background(), `max by (cluster, volume) (volume_total_ops{cluster="ntap1@fn"})`, time.Now(), time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `by (cluster, volume, datacenter)`) || !strings.Contains(got, `datacenter=~"(?i)fn"`) {
		t.Fatalf("query sent: %s", got)
	}
	if len(ser) != 2 || ser[0].Labels["cluster"] != "ntap1@maof" || ser[1].Labels["cluster"] != "ntap1@fn" {
		t.Fatalf("%v", ser)
	}
}
