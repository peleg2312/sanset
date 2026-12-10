package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

func fbSource(name, typ string) config.Source {
	s := config.Source{Name: name, Type: typ, URL: "https://" + name}
	s.Interval.Duration = 5 * time.Minute
	return s
}

// With the metrics store down, the Sources page still says why a source
// fails: the reasons come from the collector's memory, with the same httpx
// kind text and hint as when they come from the store.
func TestSourcesFallBackToCollectorStatus(t *testing.T) {
	now := time.Now()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) }))
	defer vm.Close()
	until := now.Add(20 * time.Minute).Unix()
	col := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status/sources" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode([]metrics.SourceNow{
			{Source: "mds", Instance: "sw1", Kind: "failed", Error: httpx.KindText(httpx.KindRefused), Hint: "check the address", At: now.Unix() - 30, LastSuccess: now.Unix() - 3600, PausedUntil: until},
			{Source: "mds", Instance: "sw2", LastSuccess: now.Unix() - 30},
			{Source: "mds", Instance: "sw3", Kind: "partial", Error: "3 of 200 ports missing", At: now.Unix() - 30, LastSuccess: now.Unix() - 30},
		})
	}))
	defer col.Close()
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, CollectorURL: col.URL,
		Sources: SourceList([]config.Source{fbSource("sw1", "mds"), fbSource("sw2", "mds"), fbSource("sw3", "mds")})}
	out := srv.loadSources(t.Context(), now)
	if out.Error == "" || out.Fallback == "" {
		t.Errorf("must still say the store is down: error %q fallback %q", out.Error, out.Fallback)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	s1 := by["sw1"]
	if s1.Status != "failing" || s1.ErrorKind != "failed" || s1.Error != httpx.KindText(httpx.KindRefused) || s1.Hint == "" ||
		s1.PausedUntil == nil || *s1.PausedUntil != until {
		t.Errorf("sw1: %+v", s1)
	}
	if s2 := by["sw2"]; s2.Status != "healthy" || s2.State != "working" {
		t.Errorf("sw2: %q %q %q", s2.Status, s2.State, s2.Why)
	}
	if s3 := by["sw3"]; s3.State != "half working" || !strings.Contains(s3.Why, "3 of 200 ports missing") {
		t.Errorf("sw3: %q %q", s3.State, s3.Why)
	}
}

// Without a collector to ask, the rows stay "not readable".
func TestSourcesNotReadableWithoutCollector(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) }))
	defer vm.Close()
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{fbSource("sw1", "mds")})}
	out := srv.loadSources(t.Context(), time.Now())
	if len(out.Sources) != 1 || out.Sources[0].State != "not readable" || out.Fallback != "" {
		t.Errorf("%+v", out)
	}
}
