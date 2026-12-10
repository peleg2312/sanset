package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestNetAppExcludeDropsSeries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[
{"metric":{"cluster":"a","svm":"s1"},"values":[[1,"1"]]},
{"metric":{"cluster":"a","svm":"s2"},"values":[[1,"1"]]},
{"metric":{"cluster":"b","vserver":"s1"},"values":[[1,"1"]]},
{"metric":{"cluster":"c","svm":"s1"},"values":[[1,"1"]]},
{"metric":{"svm":"s1"},"values":[[1,"1"]]}]}}`))
	}))
	defer srv.Close()
	SetNetAppExclude([]config.NetAppExclude{{Cluster: "a", SVM: "s1"}, {Cluster: "b"}})
	defer SetNetAppExclude(nil)
	c := &VMClient{URL: srv.URL}
	now := time.Now()
	got, err := c.QueryRange(context.Background(), "max by (cluster, svm) (lun_labels)", now, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, s := range got {
		keys = append(keys, s.Labels["cluster"]+"/"+s.Labels["svm"])
	}
	if want := "[a/s2 c/s1 /s1]"; fmtKeys(keys) != want {
		t.Errorf("kept %v, want %s", keys, want)
	}
	all, _ := c.QueryRange(WithAllNetApp(context.Background()), "max by (cluster, svm) (lun_labels)", now, now, time.Minute)
	if len(all) != 5 {
		t.Errorf("WithAllNetApp kept %d, want 5", len(all))
	}
	// SANset's own metrics are never filtered.
	own, _ := c.QueryRange(context.Background(), "sanset_pull_calls", now, now, time.Minute)
	if len(own) != 5 {
		t.Errorf("sanset_ query kept %d, want 5", len(own))
	}
	if !NetAppExcluded("b", "") || !NetAppExcluded("b", "x") || NetAppExcluded("c", "s1") || !NetAppExcluded("a", "s1") {
		t.Error("NetAppExcluded wrong")
	}
}

func fmtKeys(k []string) string {
	s := "["
	for i, x := range k {
		if i > 0 {
			s += " "
		}
		s += x
	}
	return s + "]"
}
