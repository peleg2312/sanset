package api

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestGzip(t *testing.T) {
	big := strings.Repeat(`{"Name":"app-0001","Cluster":"GEN"},`, 100)
	ui := fstest.MapFS{
		"index.html":        {Data: []byte("<html>" + big + "</html>")},
		"assets/app.js":     {Data: []byte("var x='" + big + "';")},
		"assets/font.woff2": {Data: []byte(big)},
		"assets/tiny.js":    {Data: []byte("1")},
	}
	h := gzipped(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/big":
			writeJSON(w, big)
		case "/api/small":
			writeJSON(w, "ok")
		case "/api/err":
			writeErr(w, http.StatusBadGateway, io.EOF)
		default:
			spa(ui).ServeHTTP(w, r)
		}
	}))
	for _, tc := range []struct {
		path, accept string
		gz           bool
	}{
		{"/api/big", "gzip, deflate, br", true},
		{"/api/big", "", false},
		{"/api/big", "gzip;q=0", false},
		{"/api/small", "gzip", false},
		{"/api/err", "gzip", false},
		{"/", "gzip", true},
		{"/assets/app.js", "gzip", true},
		{"/assets/font.woff2", "gzip", false},
		{"/assets/tiny.js", "gzip", false},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		if tc.accept != "" {
			req.Header.Set("Accept-Encoding", tc.accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		res := rec.Result()
		if got := res.Header.Get("Content-Encoding") == "gzip"; got != tc.gz {
			t.Errorf("%s %q: gzip %v, want %v", tc.path, tc.accept, got, tc.gz)
			continue
		}
		if res.Header.Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s: Vary %q", tc.path, res.Header.Get("Vary"))
		}
		body := io.Reader(res.Body)
		if tc.gz {
			if res.Header.Get("Content-Length") != "" {
				t.Errorf("%s: Content-Length of the plain body kept", tc.path)
			}
			zr, err := gzip.NewReader(res.Body)
			if err != nil {
				t.Fatalf("%s: %v", tc.path, err)
			}
			body = zr
		}
		b, err := io.ReadAll(body)
		if err != nil || len(b) == 0 {
			t.Errorf("%s: body %d bytes, %v", tc.path, len(b), err)
		}
		if tc.path == "/api/big" && !strings.Contains(string(b), "app-0001") {
			t.Errorf("%s: body %.60s", tc.path, b)
		}
	}
}

// TestStaticFiles: the UI's files are precompressed, carry an ETag and
// answer 304 when it matches; client-side routes get index.html.
func TestStaticFiles(t *testing.T) {
	big := strings.Repeat("console.log('app-0001');", 200)
	ui := fstest.MapFS{
		"index.html":    {Data: []byte("<html><script src=/assets/app.js></script></html>")},
		"assets/app.js": {Data: []byte(big)},
	}
	h := gzipped(spa(ui))
	get := func(p string, hdr ...string) *http.Response {
		req := httptest.NewRequest("GET", p, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Result()
	}
	res := get("/assets/app.js", "Accept-Encoding", "gzip")
	etag := res.Header.Get("ETag")
	if res.StatusCode != 200 || res.Header.Get("Content-Encoding") != "gzip" || etag == "" ||
		!strings.Contains(res.Header.Get("Cache-Control"), "immutable") || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") {
		t.Fatalf("app.js: %d %v", res.StatusCode, res.Header)
	}
	zr, _ := gzip.NewReader(res.Body)
	if b, _ := io.ReadAll(zr); string(b) != big {
		t.Fatalf("app.js body %d bytes", len(b))
	}
	if res := get("/assets/app.js", "If-None-Match", etag); res.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d, want 304", res.StatusCode)
	}
	if res := get("/assets/app.js"); res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Length") != fmt.Sprint(len(big)) {
		t.Errorf("plain: %v", res.Header)
	}
	if res := get("/assets/app.js", "Accept-Encoding", "gzip", "Range", "bytes=0-6"); res.StatusCode != http.StatusPartialContent {
		t.Errorf("range: %d", res.StatusCode)
	}
	for _, p := range []string{"/", "/vms/vcsa-prod-01/app-0001", "/assets/"} {
		res := get(p)
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 || !strings.HasPrefix(string(b), "<html>") || res.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q %v", p, res.StatusCode, b, res.Header)
		}
	}
}
