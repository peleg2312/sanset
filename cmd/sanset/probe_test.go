package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
)

// fakeVM answers the read-only VictoriaMetrics calls the Harvest coverage makes.
func fakeVM(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reads only: GET, or a POST form to the query endpoints (the
		// collector's query client posts long PromQL as a form).
		readPost := r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/query")
		if r.Method != http.MethodGet && !readPost {
			t.Errorf("non-GET %s %s", r.Method, r.URL.Path)
		}
		r.ParseForm()
		q := r.Form
		switch r.URL.Path {
		case "/api/v1/query":
			n := "0"
			if strings.Contains(q.Get("query"), "lun_labels") {
				n = "24000"
			}
			metric := map[string]string{}
			if strings.Contains(q.Get("query"), "by (cluster)") {
				metric["cluster"] = "ontap-prod-01"
				if strings.Contains(q.Get("query"), "fcp_util") {
					n = "0" // no fcp template: a WARN
				} else {
					n = "3"
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{map[string]any{"metric": metric, "value": []any{1, n}}}}})
		case "/flags":
			w.Write([]byte("-retentionPeriod=\"400d\"\n-search.maxQueryLen=\"1MB\"\n"))
		case "/api/v1/labels":
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": []string{"__name__", "cluster", "svm", "volume", "lun", "path", "serial_hex"}})
		case "/api/v1/series":
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": []any{map[string]string{"__name__": "lun_labels", "cluster": "ontap-prod-01", "svm": "svm_ora", "path": "/vol/vol_ora/lun1", "serial_hex": "804f3a2b1c"}}})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestProbeSiteDay(t *testing.T) {
	vm := fakeVM(t)
	defer vm.Close()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("collector:\n  kuparashit_dir: ../../internal/sources/kuparashit/testdata\napi:\n  vmauth_url: "+vm.URL+"\n"), 0o600)
	capDir := filepath.Join(dir, "capture")
	var out bytes.Buffer
	if err := runProbe(context.Background(), []string{"-config", cfg, "-format", "markdown", "-capture", capDir}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	s := out.String()
	for _, want := range []string{"## Field check", "esx.*.pwwns", "## Harvest metrics in VictoriaMetrics", "| `lun_labels` | 24000 | cluster svm volume lun serial_hex | node |", "per-path state",
		"## Site checks", "| H8 retentionPeriod | ok | 400d |", "| H8 search.maxQueryDuration | WARN |", "| H6 fcp_util_percent | WARN | missing on ontap-prod-01",
		"| H3 ONTAP clusters with no serial_hex on lun_labels | ok |", "| K11 duplicate VM names |", "| Result | Source | Instance | Why |", "| CHECK | harvest | victoriametrics | H", "| local | this machine |", "capture:"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	md, err := os.ReadFile(filepath.Join(capDir, "probe.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(md), "vc-a") || !strings.Contains(string(md), "## Field check") || !strings.Contains(string(md), "names a path") {
		t.Errorf("sanitized probe.md:\n%s", md)
	}
	var files []string
	filepath.Walk(capDir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b, _ := os.ReadFile(p)
			for _, leak := range []string{"ontap-prod", "svm_ora", "vol_ora", "804f3a2b1c", "esx-a1", "CL-PROD"} {
				if bytes.Contains(b, []byte(leak)) {
					t.Errorf("%s leaks %q", p, leak)
				}
			}
			files = append(files, strings.TrimPrefix(p, capDir))
		}
		return nil
	})
	if len(files) < 8 {
		t.Errorf("few files: %v", files)
	}
	if err := runProbe(context.Background(), []string{"-config", cfg, "-capture", capDir}, &out); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("reused capture dir: %v", err)
	}
}

// -format json with -capture: stdout is one JSON document with a verdict per source.
func TestProbeJSONWithCapture(t *testing.T) {
	vm := fakeVM(t)
	defer vm.Close()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("collector:\n  kuparashit_dir: ../../internal/sources/kuparashit/testdata\napi:\n  vmauth_url: "+vm.URL+"\n"), 0o600)
	var out bytes.Buffer
	if err := runProbe(context.Background(), []string{"-config", cfg, "-format", "json", "-capture", filepath.Join(dir, "c")}, &out); err != nil {
		t.Fatal(err)
	}
	var reports []struct {
		Source, Status string
	}
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out.String())
	}
	for _, r := range reports {
		if r.Status == "" {
			t.Errorf("%s has no status", r.Source)
		}
	}
}

// A typo in -source names the choices instead of only "no sources matched".
func TestProbeUnknownSourceListsNames(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte("collector:\n  kuparashit_dir: "+dir+"\nsources:\n  - {name: aria-1, type: aria, url: \"https://127.0.0.1:1\", username: u, password_env: SANSET_TEST_NOPE}\n"), 0o600)
	var out bytes.Buffer
	err := runProbe(context.Background(), []string{"-config", cfg, "-source", "arria-1"}, &out)
	if err == nil || !strings.Contains(err.Error(), `"arria-1"`) || !strings.Contains(err.Error(), "aria-1") || !strings.Contains(err.Error(), "harvest") {
		t.Errorf("err = %v, want the names -source accepts", err)
	}
}

type panicProber struct{}

func (panicProber) Probe(context.Context, time.Time) *probe.Report {
	var m map[string]int
	m["x"] = 1
	return nil
}

type nilProber struct{}

func (nilProber) Probe(context.Context, time.Time) *probe.Report { return nil }

// A parser that panics on odd real data is one FAILED line; the other sources still report.
func TestSafeProbe(t *testing.T) {
	src := config.Source{Name: "pf", Type: config.TypePowerFlex}
	r := safeProbe(context.Background(), panicProber{}, src, time.Now())
	if r == nil || !strings.Contains(r.Err, "internal error") || r.Source != "powerflex" || r.Instance != "pf" {
		t.Errorf("panic report = %+v", r)
	}
	r = safeProbe(context.Background(), nilProber{}, src, time.Now())
	if r == nil || r.Err == "" {
		t.Errorf("nil report = %+v", r)
	}
}
