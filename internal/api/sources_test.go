package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestSources(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		one := func(src, inst string, v float64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":%q,"instance":%q%s},"values":[[%d,"%g"]]}`, src, inst, extra, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "last_success"):
			res = []string{one("aria", "aria-1", float64(now-120), ""), one("unisphere", "unis07", float64(now-3600), ""), one("kuparashit", "/kuparashit", float64(now-600), "")}
		case strings.Contains(q, "progress"):
			res = []string{one("aria", "aria-1", 1, ""), one("unisphere", "unis07", 1, "")}
		case strings.Contains(q, "source_info"):
			res = []string{one("unisphere", "unis07", 1, `,"version":"T10.1.0.468"`)}
		case strings.Contains(q, "failures"):
			res = []string{one("unisphere", "unis07", 4, ""), one("mds", "mds-a1", 12, "")}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	mk := func(name, typ string) config.Source {
		s := config.Source{Name: name, Type: typ, URL: "https://" + name, Username: "secret-user", PasswordFile: "/secret"}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL},
		Sources: SourceList([]config.Source{mk("aria-1", "aria"), mk("unis07", "unisphere"), mk("mds-a1", "mds"), mk("pflex-1", "powerflex")})}
	var out sourcesResp
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/sources", nil))
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatal("credentials leaked into /api/sources")
	}
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	for name, want := range map[string]string{"aria-1": "healthy", "unis07": "failing", "mds-a1": "failing", "pflex-1": "unknown", "/kuparashit": "healthy"} {
		if by[name].Status != want {
			t.Errorf("%s: %s (%s), want %s", name, by[name].Status, by[name].Why, want)
		}
	}
	if by["unis07"].Version != "T10.1.0.468" || out.Sources[0].Status != "failing" {
		t.Errorf("version %q, first %+v", by["unis07"].Version, out.Sources[0])
	}
}
