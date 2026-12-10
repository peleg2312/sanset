package ocp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
)

// jwt is a service account token shaped like one (signature not checked).
func jwt(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + enc([]byte(claims)) + "." + enc([]byte("sig"))
}

func TestTokenExpiry(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, tok string
		ok        bool
		note      string // part of TokenNote, "" for none
	}{
		{"bound 1h, 59 min left", jwt(fmt.Sprintf(`{"exp":%d,"sub":"system:serviceaccount:sanset:reader"}`, now.Add(59*time.Minute).Unix())), true, "expires at 2026-12-09T10:59:00Z"},
		{"expired", jwt(fmt.Sprintf(`{"exp":%d}`, now.Add(-time.Minute).Unix())), true, "expired at"},
		{"exp as float", jwt(fmt.Sprintf(`{"exp":%d.0}`, now.Add(-time.Hour).Unix())), true, "expired at"},
		{"one year (oc create token --duration)", jwt(fmt.Sprintf(`{"exp":%d}`, now.Add(365*24*time.Hour).Unix())), true, ""},
		{"legacy secret token: no exp", jwt(`{"iss":"kubernetes/serviceaccount","sub":"x"}`), false, ""},
		{"not a jwt", "sha256~abcdef", false, ""},
		{"padded payload", strings.Replace(jwt(`{"exp":1}`), ".", ".", 1) + "", true, "expired at"},
		{"garbage payload", "a.!!!.c", false, ""},
	} {
		_, ok := TokenExpiry(tc.tok)
		if ok != tc.ok {
			t.Errorf("%s: ok %v", tc.name, ok)
		}
		n := TokenNote("the API token", tc.tok, now)
		if (tc.note == "") != (n == "") || !strings.Contains(n, tc.note) {
			t.Errorf("%s: note %q, want %q", tc.name, n, tc.note)
		}
	}
}

// vector is a Thanos instant answer with one series per (labels, value).
func vector(series ...[2]string) []byte {
	var res []string
	for _, s := range series {
		res = append(res, fmt.Sprintf(`{"metric":{%s},"value":[1765200000.5,%q]}`, s[0], s[1]))
	}
	return []byte(`{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(res, ",") + `]}}`)
}

func TestParseVectorSite(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
		want map[string]float64 // namespace/pvc -> value
		err  error
	}{
		{"cluster's own thanos (no cluster label)", vector([2]string{`"namespace":"a","persistentvolumeclaim":"d"`, "5"}), map[string]float64{"a/d": 5}, nil},
		{"one cluster label (external label)", vector([2]string{`"cluster":"ocp-prod","namespace":"a","persistentvolumeclaim":"d"`, "5"}), map[string]float64{"a/d": 5}, nil},
		{"shared thanos: two clusters, none is ours", vector(
			[2]string{`"cluster":"east","namespace":"a","persistentvolumeclaim":"d"`, "5"},
			[2]string{`"cluster":"west","namespace":"a","persistentvolumeclaim":"d"`, "9"}), nil, ErrThanosShared},
		{"shared thanos: ours found by the cluster label", vector(
			[2]string{`"cluster":"ocp-prod","namespace":"a","persistentvolumeclaim":"d"`, "5"},
			[2]string{`"cluster":"ocp-dev","namespace":"a","persistentvolumeclaim":"d"`, "9"}), map[string]float64{"a/d": 5}, nil},
		{"scraped without honor_labels: exported_namespace", vector(
			[2]string{`"namespace":"kube-system","exported_namespace":"billing","persistentvolumeclaim":"db"`, "7"}), map[string]float64{"billing/db": 7}, nil},
		{"both forms of one claim: the larger", vector(
			[2]string{`"namespace":"billing","persistentvolumeclaim":"db"`, "7"},
			[2]string{`"namespace":"kube-system","exported_namespace":"billing","persistentvolumeclaim":"db"`, "8"}), map[string]float64{"billing/db": 8}, nil},
	} {
		var v promVector
		if err := json.Unmarshal(tc.body, &v); err != nil {
			t.Fatal(err)
		}
		ss, err := ParseVector(&v, "sanset_pvc_used_bytes", "ocp-prod")
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: err %v, want %v", tc.name, err, tc.err)
			continue
		}
		got := map[string]float64{}
		for _, s := range ss {
			l := map[string]string{}
			for _, x := range s.Labels {
				l[x.Name] = x.Value
			}
			if l["instance"] != "ocp-prod" || l["cluster"] != "" {
				t.Errorf("%s: labels %v", tc.name, l)
			}
			got[l["namespace"]+"/"+l["pvc"]] = s.Value
		}
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v", tc.name, k, got[k], v)
			}
		}
	}
}

func TestPVCQuerySelector(t *testing.T) {
	q := PVCQuery("sanset_pvc_used_bytes", "")
	if q != PVCQueries["sanset_pvc_used_bytes"] {
		t.Errorf("no selector: %s", q)
	}
	for _, sel := range []string{`cluster="ocp-prod"`, ` {cluster="ocp-prod"} `} {
		if q := PVCQuery("sanset_pvc_capacity_bytes", sel); !strings.HasSuffix(q, `(kubelet_volume_stats_capacity_bytes{cluster="ocp-prod"})`) {
			t.Errorf("selector %q: %s", sel, q)
		}
	}
}

func problems(kind string) uint64 {
	return metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_source_problems_total{source=%q,instance=%q,kind=%q}`, "openshift", "ocp-prod", kind)).Get()
}

// TestThanosRefusedShows: a Thanos that refuses the token (403: no
// cluster-monitoring-view) or answers for several clusters is a source
// problem and a probe WARN, not only a log line; a selector fixes the shared case.
func TestThanosRefusedShows(t *testing.T) {
	srv := fakeAPI(t)
	defer srv.Close()
	mode := "403"
	var queries []string
	th := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		queries = append(queries, q)
		switch {
		case mode == "403":
			w.WriteHeader(403)
			w.Write([]byte("Forbidden"))
		case strings.Contains(q, `cluster="ocp-prod"`):
			w.Write(vector([2]string{`"cluster":"ocp-prod","namespace":"a","persistentvolumeclaim":"d"`, "5"}))
		default:
			w.Write(vector([2]string{`"cluster":"east","namespace":"a","persistentvolumeclaim":"d"`, "5"},
				[2]string{`"cluster":"west","namespace":"a","persistentvolumeclaim":"d"`, "9"}))
		}
	}))
	defer th.Close()
	src := source(t, srv.URL)
	src.OCP.ThanosURL = th.URL
	src.Budget.Retries = new(int)
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, t.TempDir())
	now := time.Now()
	before := problems("pvc_fullness")
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if problems("pvc_fullness") != before+1 {
		t.Error("a refused Thanos is not a source problem")
	}
	rep := c.Probe(context.Background(), now)
	if !hasCheck(rep, "pvc fullness", "cluster-monitoring-view") {
		t.Errorf("probe checks %+v", rep.Checks)
	}
	mode = "shared"
	r, _ := col.Cycle(context.Background(), now.Add(5*time.Minute))
	if len(r.Perf) != 0 || problems("pvc_fullness") != before+2 {
		t.Errorf("shared Thanos stored %d samples as this cluster's", len(r.Perf))
	}
	if rep := c.Probe(context.Background(), now); !hasCheck(rep, "pvc fullness", "thanos_selector") {
		t.Errorf("probe checks %+v", rep.Checks)
	}
	src.OCP.ThanosSelector = `cluster="ocp-prod"`
	c, _ = New(src, nil)
	col = NewCollector(c, t.TempDir())
	if r, _ := col.Cycle(context.Background(), now); len(r.Perf) != 2 {
		t.Errorf("with a selector: %d samples, want 2; queries %q", len(r.Perf), queries[len(queries)-2:])
	}
}

func hasCheck(r *probe.Report, name, part string) bool {
	for _, c := range r.Checks {
		if c.Name == name && c.Level == probe.Warn && strings.Contains(c.Detail, part) {
			return true
		}
	}
	return false
}

// TestExpiredTokenNamed: a bound token (`oc create token`, 1 h) that has
// expired makes every list 401; the cycle's error and the probe say so.
func TestExpiredTokenNamed(t *testing.T) {
	tok := jwt(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(-10*time.Minute).Unix()))
	srv := fakeAPI(t) // wants "sa-token": answers 401
	defer srv.Close()
	src := source(t, srv.URL)
	f := filepath.Join(t.TempDir(), "token")
	os.WriteFile(f, []byte(tok+"\n"), 0o600)
	src.PasswordFile = f
	src.Budget.Retries = new(int)
	c, _ := New(src, nil)
	before := problems("token")
	_, err := NewCollector(c, "").Cycle(context.Background(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "expired at") || !strings.Contains(err.Error(), "401") {
		t.Errorf("cycle error %v", err)
	}
	if problems("token") != before+1 {
		t.Error("expired token is not a source problem")
	}
	if rep := c.Probe(context.Background(), time.Now()); !hasCheck(rep, "token expiry", "expired at") {
		t.Errorf("probe checks %+v", rep.Checks)
	}
}
