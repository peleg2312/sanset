package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeProm answers instant queries from a map (query -> value); a query
// not in the map has an empty result.
func fakeProm(t *testing.T, ans map[string]string, vecs map[string]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if v, ok := vecs[q]; ok {
			io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[`+v+`]}}`)
			return
		}
		res := ""
		if v, ok := ans[q]; ok {
			res = fmt.Sprintf(`{"metric":{},"value":[1,%q]}`, v)
		}
		io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[`+res+`]}}`)
	}))
}

// The Settings test of Harvest's database says why NetApp pages would stay
// empty: vserver instead of svm, a global_prefix, no lun or path label.
func TestCheckHarvestDBLabels(t *testing.T) {
	const all = "count(last_over_time(lun_labels[2h]))"
	svm := `count(last_over_time(lun_labels{svm!=""}[2h]))`
	vs := `count(last_over_time(lun_labels{vserver!=""}[2h]))`
	cl := `count(last_over_time(lun_labels{cluster!=""}[2h]))`
	lp := `count(last_over_time(lun_labels{lun!=""}[2h]) or last_over_time(lun_labels{path!=""}[2h]))`
	pre := `count by (__name__) (last_over_time({__name__=~".+_lun_labels"}[2h]))`
	for _, tc := range []struct {
		name   string
		ans    map[string]string
		vecs   map[string]string
		ok     bool
		detail string
		warn   string
	}{
		{"good", map[string]string{all: "24000", svm: "24000", cl: "24000", lp: "24000"}, nil, true, "24000 LUNs", ""},
		{"vserver template", map[string]string{all: "100", vs: "100", cl: "100", lp: "100"}, nil, true, "100 LUNs", "exports 'vserver'"},
		{"some without svm", map[string]string{all: "100", svm: "60", cl: "100", lp: "100"}, nil, true, "", "40 of 100 LUNs have no 'svm'"},
		{"no cluster label", map[string]string{all: "100", svm: "100", lp: "100"}, nil, true, "", "no 'cluster' label"},
		{"no lun or path", map[string]string{all: "100", svm: "100", cl: "100"}, nil, true, "", "neither a 'lun' nor a 'path'"},
		{"global_prefix", nil, map[string]string{pre: `{"metric":{"__name__":"netapp_lun_labels"},"value":[1,"5"]}`}, false, "global_prefix", ""},
		{"nothing", nil, nil, false, "Is it Harvest's?", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeProm(t, tc.ans, tc.vecs)
			defer srv.Close()
			c := checkHarvestDB(context.Background(), srv.Client(), func(*http.Request) {}, srv.URL)
			if c.OK != tc.ok || !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("ok %v detail %q, want %v %q", c.OK, c.Detail, tc.ok, tc.detail)
			}
			if (tc.warn == "") != (c.Warning == "") || !strings.Contains(c.Warning, tc.warn) {
				t.Errorf("warning %q, want %q", c.Warning, tc.warn)
			}
		})
	}
}

// The same lines for an exporter read directly.
func TestCheckExporterLabels(t *testing.T) {
	for _, tc := range []struct{ name, body, warn string }{
		{"good", `lun_labels{cluster="c",svm="s",volume="v",lun="l"} 1` + "\n", ""},
		{"vserver", `lun_labels{cluster="c",vserver="s",volume="v",lun="l"} 1` + "\n", "exports 'vserver'"},
		{"prefix", `netapp_lun_labels{cluster="c",svm="s",volume="v",lun="l"} 1` + "\n", "global_prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tc.body) }))
			defer srv.Close()
			c := checkExporter(context.Background(), srv.Client(), srv.URL)
			if !c.OK {
				t.Fatalf("%+v", c)
			}
			if (tc.warn == "") != (c.Warning == "") || !strings.Contains(c.Warning, tc.warn) {
				t.Errorf("warning %q, want %q", c.Warning, tc.warn)
			}
		})
	}
}
