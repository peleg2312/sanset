package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// How the writer treats each answer of vmagent, vmauth or an external
// VictoriaMetrics (docs/metrics-write.md "Vendor behaviour"): busy answers
// are retried, wrong ones are not, and every error names the target and
// says what to check.
func TestWriterAnswers(t *testing.T) {
	defer func(d time.Duration) { writeBackoff = d }(writeBackoff)
	writeBackoff = time.Millisecond
	for _, tc := range []struct {
		name     string
		codes    []int // answer per post, the last repeats
		body     string
		wantErr  string // "" = no error
		posts    int
		notInErr string
	}{
		{"vmauth 429 then ok", []int{429, 204}, "too many concurrent requests", "", 2, ""},
		{"503 then ok", []int{503, 204}, "", "", 2, ""},
		{"429 forever", []int{429}, "too many concurrent requests", "busy", 4, ""},
		{"401", []int{401}, "Unauthorized", "username and password", 1, "vmagent"},
		{"400 unsupported path (vmselect)", []int{400}, `unsupported path requested: "/select/0/prometheus/api/v1/import/prometheus"`, "/insert/<tenant>/prometheus", 1, ""},
		{"409 conflict", []int{409}, "", "HTTP 409", 1, ""},
		{"html error page on one line", []int{502}, "<html>\n<body>\n<h1>502 Bad Gateway</h1>\n</body>\n</html>", "<html> <body> <h1>502", 4, "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(n.Add(1)) - 1
				code := tc.codes[min(i, len(tc.codes)-1)]
				if code == 429 {
					w.Header().Set("Retry-After", "0")
				}
				w.WriteHeader(code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			w := &Writer{URL: srv.URL + "/api/v1/import/prometheus"}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := w.Write(ctx, []Sample{NewSample("m", 1, time.Unix(1, 0))})
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("err %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("err %v, want %q", err, tc.wantErr)
			case err != nil && tc.notInErr != "" && strings.Contains(err.Error(), tc.notInErr):
				t.Fatalf("err %q has %q", err, tc.notInErr)
			case err != nil && !strings.Contains(err.Error(), strings.TrimPrefix(srv.URL, "http://")):
				t.Fatalf("err %q does not name the target", err)
			}
			if got := int(n.Load()); got != tc.posts {
				t.Fatalf("%d posts, want %d", got, tc.posts)
			}
		})
	}
}

func TestRetryAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "x": 0, "-1": 0, "2": 2 * time.Second, "600": 30 * time.Second} {
		if got := retryAfter(in); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

// A cluster URL typed on the Settings screen reads on /select/ and writes
// on /insert/ (vmauth routing both by path).
func TestWriteBase(t *testing.T) {
	for in, want := range map[string]string{
		"http://vm01:8428":                               "http://vm01:8428",
		"http://vm01:8428/":                              "http://vm01:8428",
		"http://vmauth:8427/select/0/prometheus":         "http://vmauth:8427/insert/0/prometheus",
		"https://vmauth:8427/select/7:3/prometheus/":     "https://vmauth:8427/insert/7:3/prometheus",
		"http://vmauth/vm/select/multitenant/prometheus": "http://vmauth/vm/insert/multitenant/prometheus",
		"http://vmauth/select/prometheus":                "http://vmauth/select/prometheus",
		"http://vm/prometheus":                           "http://vm/prometheus",
	} {
		if got := WriteBase(in); got != want {
			t.Errorf("WriteBase(%q) = %q, want %q", in, got, want)
		}
	}
	w, err := NewExternalWriter("http://vmauth:8427/select/0/prometheus", config.MetricsRead{})
	if err != nil || w.URL != "http://vmauth:8427/insert/0/prometheus/api/v1/import/prometheus" {
		t.Fatalf("%v %v", w, err)
	}
}

// Real VictoriaMetrics answers (v1.158.0, measured): a query refused for
// its length is JSON with status 400; a path it does not serve is plain
// text. Both must say what to fix, not "invalid character".
func TestQueryRangeRefused(t *testing.T) {
	for _, tc := range []struct {
		name, ctype, body string
		code              int
		want              string
	}{
		{"too long query", "application/json", `{"status":"error","errorType":"400","error":"too long query; got 20016 bytes; mustn't exceed ` + "`-search.maxQueryLen=16384`" + ` bytes"}`, 400, "raise -search.maxQueryLen"},
		{"unsupported path", "text/plain", `unsupported path requested: "/select/0/prometheus/api/v1/query_range"` + "\n", 400, "check the metrics URL path"},
		{"html 404", "text/html", "<html><body>404 Not Found</body></html>", 404, "HTTP 404 from"},
		{"proxy refuses POST", "text/html", "Method Not Allowed", 405, "refuses POST"},
		{"422 bad query", "application/json", `{"status":"error","errorType":"422","error":"cannot parse query"}`, 422, "HTTP 422: cannot parse query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			_, err := (&VMClient{URL: srv.URL}).QueryRange(context.Background(), "up", time.Unix(0, 0), time.Unix(60, 0), time.Minute)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "invalid character") {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

// The default write client never uses a proxy from the environment.
func TestWriteClientNoProxy(t *testing.T) {
	tr, ok := writeClient.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || writeClient.Timeout == 0 {
		t.Fatalf("write client %+v", writeClient)
	}
}
