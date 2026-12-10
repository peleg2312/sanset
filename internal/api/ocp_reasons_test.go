package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// The Sources page and the OpenShift page say why a source fails, in the
// collector's words (sanset_source_last_error_timestamp): the newest error wins.
func TestSourceReasons(t *testing.T) {
	now := time.Now().Unix()
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		one := func(inst string, v float64, extra string) string {
			return fmt.Sprintf(`{"metric":{"source":"openshift","instance":%q%s},"values":[[%d,"%g"]]}`, inst, extra, now, v)
		}
		var res []string
		switch {
		case strings.Contains(q, "last_success"):
			res = []string{one("ocp-a", float64(now-7200), ""), one("ocp-b", float64(now-60), "")}
		case strings.Contains(q, "failures"):
			res = []string{one("ocp-a", 12, ""), one("ocp-c", 3, "")}
		case strings.Contains(q, "sanset_source_last_error_timestamp"):
			res = []string{
				one("ocp-a", float64(now-7300), `,"kind":"failed","reason":"old"`),
				one("ocp-a", float64(now-60), `,"kind":"failed","reason":"the source refused the user name or password (HTTP 401)"`),
				one("ocp-b", float64(now-60), `,"kind":"partial","reason":"partly failed: pods cannot be listed (HTTP 403)"`),
				one("ocp-c", float64(now-60), `,"kind":"failed","reason":"the host name does not resolve (DNS) (api.ocp-c)"`),
			}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	mk := func(name string) config.Source {
		s := config.Source{Name: name, Type: config.TypeOCP, URL: "https://" + name}
		s.Interval.Duration = 5 * time.Minute
		return s
	}
	srv := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{mk("ocp-a"), mk("ocp-b"), mk("ocp-c")})}
	var out sourcesResp
	if code := get(t, srv.Handler(), "/api/sources", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	by := map[string]SourceStatus{}
	for _, s := range out.Sources {
		by[s.Name] = s
	}
	if s := by["ocp-a"]; s.Status != "failing" || !strings.Contains(s.Why, "no success for") || !strings.Contains(s.Why, "HTTP 401") {
		t.Errorf("ocp-a %+v", s)
	}
	if s := by["ocp-b"]; s.Status != "late" || !strings.Contains(s.Why, "partly failed: pods cannot be listed") {
		t.Errorf("ocp-b %+v", s)
	}
	if s := by["ocp-c"]; s.Status != "failing" || !strings.Contains(s.Why, "never succeeded: the host name does not resolve") {
		t.Errorf("ocp-c %+v", s)
	}
	// The OpenShift page: ocp-a has data (with its failure), ocp-c was never read.
	sum := srv.ocpWithReasons(&topology.OCPSummary{Clusters: []topology.OCPCluster{{Name: "ocp-a"}, {Name: "ocp-b"}}})
	if c := sum.Clusters[0]; c.Result != "failed" || !strings.Contains(c.Reason, "401") {
		t.Errorf("cluster a %+v", c)
	}
	if len(sum.Unread) != 1 || sum.Unread[0].Name != "ocp-c" || !strings.Contains(sum.Unread[0].Reason, "DNS") {
		t.Errorf("unread %+v", sum.Unread)
	}
}
