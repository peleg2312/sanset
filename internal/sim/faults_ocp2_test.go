package sim

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/ocp"
)

// Each round-2 OpenShift mode changes the fake's answer.
func TestOCPFault2Answers(t *testing.T) {
	get := func(e *Estate, idx int, path string) (int, string) {
		w := httptest.NewRecorder()
		e.OpenShift(idx).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	used := "/api/v1/query?query=" + url.QueryEscape(ocp.PVCQuery("sanset_pvc_used_bytes", ""))
	for _, tc := range []struct {
		mode, path string
		idx        int
		want       string
	}{
		{FaultOCPThanosShared, used, 0, `"cluster":"ocp-other"`},
		{FaultOCPThanosForbidden, used, 1, `Forbidden`},
		{FaultOCPThanosExported, used, 0, `"exported_namespace":"ns`},
		{FaultOCPClaimReused, "/api/v1/persistentvolumes?limit=500", 0, `"data-00049"`},
	} {
		e := New(ocpScale(), 1)
		_, before := get(e, tc.idx, tc.path)
		if err := e.SetFaults(tc.mode); err != nil {
			t.Fatal(err)
		}
		_, after := get(e, tc.idx, tc.path)
		if strings.Count(before, tc.want) >= strings.Count(after, tc.want) {
			t.Errorf("%s: %q not only in the faulted answer", tc.mode, tc.want)
		}
	}
}

// The real collector against the Thanos modes: a shared Thanos is read by
// its cluster label (only ocp-1's claims stored, same as with
// thanos_selector); exported_namespace claims keep their own namespace.
func TestOCPFault2Collector(t *testing.T) {
	e := New(ocpScale(), 1)
	if err := e.SetFaults(FaultOCPThanosShared + "," + FaultOCPThanosExported); err != nil {
		t.Fatal(err)
	}
	col, srv := ocpCollector(t, e, 0)
	now := time.Now()
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	auto := len(r.Perf)
	if auto == 0 {
		t.Fatal("shared Thanos: ocp-1's series are not found by the cluster label")
	}
	c, err := ocp.New(srcWithSelector(t, srv.URL, `cluster="ocp-1"`), nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err = ocp.NewCollector(c, t.TempDir()).Cycle(context.Background(), now)
	if err != nil || len(r.Perf) != auto {
		t.Fatalf("with selector: %v, %d samples, by label %d", err, len(r.Perf), auto)
	}
	for _, s := range r.Perf {
		for _, l := range s.Labels {
			if l.Name == "namespace" && !strings.HasPrefix(l.Value, "ns") {
				t.Fatalf("namespace %q: exported_namespace not used", l.Value)
			}
		}
		if s.Value == 1 {
			t.Fatal("ocp-other's value stored")
		}
	}
}

func srcWithSelector(t *testing.T, u, sel string) config.Source {
	t.Setenv("SIM_PW", "x")
	return config.Source{Name: "ocp-1", Type: config.TypeOCP, URL: u, PasswordEnv: "SIM_PW",
		Budget: config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}, OCP: config.OCPOptions{ThanosURL: u, ThanosSelector: sel}}
}
