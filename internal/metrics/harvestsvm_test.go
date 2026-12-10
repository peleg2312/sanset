package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestHarvestSVMQuery(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"by", `sum by (cluster, svm, volume) (lun_total_ops)`, `sum by (cluster, svm, vserver, volume) (lun_total_ops)`},
		{"by last", `max by (cluster,svm) (volume_size)`, `max by (cluster,svm, vserver) (volume_size)`},
		{"already", `max by (cluster, svm, vserver, volume) (lun_size)`, `max by (cluster, svm, vserver, volume) (lun_size)`},
		{"on", `a_x / on (cluster, svm, volume) lun_size`, `a_x / on (cluster, svm, vserver, volume) lun_size`},
		{"no svm", `sum by (cluster) (lun_size)`, `sum by (cluster) (lun_size)`},
		{"not harvest", `sum by (svm) (sanset_x)`, `sum by (svm) (sanset_x)`},
		{"mixed with sanset", `sum by (svm) (lun_size) * on (svm) sanset_x`, `sum by (svm) (lun_size) * on (svm) sanset_x`},
		{"two", `max by (svm) (lun_size) / on (svm) max by (svm) (lun_size)`, `max by (svm, vserver) (lun_size) / on (svm, vserver) max by (svm, vserver) (lun_size)`},
	} {
		if got := HarvestSVMQuery(c.in); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// QueryRange sends the rewritten query once and fills svm from vserver.
func TestQueryRangeVserver(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		v, _ := url.ParseQuery(string(b))
		queries = append(queries, v.Get("query"))
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[` +
			`{"metric":{"cluster":"c","vserver":"s1","volume":"v"},"values":[[1,"2"]]},` +
			`{"metric":{"cluster":"c","svm":"s2","volume":"w"},"values":[[1,"3"]]}]}}`))
	}))
	defer srv.Close()
	c := &VMClient{URL: srv.URL}
	got, err := c.QueryRange(context.Background(), `sum by (cluster, svm, volume) (lun_total_ops)`, time.Unix(0, 0), time.Unix(60, 0), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 1 || queries[0] != `sum by (cluster, svm, vserver, volume) (lun_total_ops)` {
		t.Fatalf("queries %q", queries)
	}
	if len(got) != 2 || got[0].Labels["svm"] != "s1" || got[1].Labels["svm"] != "s2" {
		t.Fatalf("series %+v", got)
	}
}
