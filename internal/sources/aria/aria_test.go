package aria

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestFlatten(t *testing.T) {
	tests := []struct {
		fixture     string
		wantSamples int
		wantSeen    []string
		wantErr     bool
	}{
		{"stats.json", 4, []string{"vm-1", "vm-2"}, false},
		{"stats_mismatch.json", 0, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.fixture, func(t *testing.T) {
			var resp statsResponse
			b, err := os.ReadFile("testdata/" + tc.fixture)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &resp); err != nil {
				t.Fatal(err)
			}
			samples, seen, err := flatten(resp)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, wantErr %v", err, tc.wantErr)
			}
			if len(samples) != tc.wantSamples {
				t.Fatalf("%d samples, want %d", len(samples), tc.wantSamples)
			}
			for _, id := range tc.wantSeen {
				if !seen[id] {
					t.Errorf("resource %s not seen", id)
				}
			}
			// Source timestamp, never collection time (no-gap rule 2).
			if len(samples) > 0 && samples[0].Time != time.UnixMilli(1765087200000).UTC() {
				t.Errorf("first sample time %v", samples[0].Time)
			}
		})
	}
}

func fakeAria(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == pathAcquire:
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["password"] != "pw" {
				http.Error(w, "bad credentials", http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"token":"t0k","validity":1800000}`))
		case r.Header.Get("Authorization") != "OpsToken t0k":
			http.Error(w, "no token", http.StatusUnauthorized)
		case r.URL.Path == pathRelease:
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == pathList && r.Method == http.MethodGet:
			http.ServeFile(w, r, "testdata/resources_page"+r.URL.Query().Get("page")+".json")
		case r.URL.Path == pathQuery && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"rollUpType":"AVG"`) {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			http.ServeFile(w, r, "testdata/stats.json")
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
		}
	}))
}

func testSource(url string) config.Source {
	s := config.Source{Name: "aria-test", Type: config.TypeAria, URL: url, Username: "ro", PasswordEnv: "SANSET_TEST_ARIA_PW"}
	s.Interval.Duration = 5 * time.Minute
	s.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	s.Aria = config.AriaOptions{BatchSize: 2, PageSize: 2, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	return s
}

func TestProbe(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	srv := fakeAria(t)
	defer srv.Close()
	c, err := New(testSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1765087560000)
	r := c.Probe(context.Background(), now)
	if r.Err != "" {
		t.Fatalf("probe failed: %s", r.Err)
	}
	if r.Objects != 3 {
		t.Errorf("objects %d, want 3 (two pages)", r.Objects)
	}
	// login + 2 list pages + 2 stats batches + logout
	if r.Calls != 6 {
		t.Errorf("calls %d, want 6", r.Calls)
	}
	if r.Notes["lag"] != "1m0s" {
		t.Errorf("lag %q, want 1m0s", r.Notes["lag"])
	}
	if r.Notes["resources_without_data"] != "1" { // vm-3 is never in the fixture
		t.Errorf("resources_without_data %q, want 1", r.Notes["resources_without_data"])
	}
}

func TestProbeBadPassword(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "wrong")
	srv := fakeAria(t)
	defer srv.Close()
	c, _ := New(testSource(srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if !strings.Contains(r.Err, "401") {
		t.Fatalf("want 401 error, got %q", r.Err)
	}
}
