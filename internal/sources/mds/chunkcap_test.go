package mds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A chunked answer that never ends (or a fabric past the cap) stops at
// maxChunkedBytes with a clear error, and the switch's chunk session is
// cleared; a single reply past the cap is not held whole either but read in
// chunk mode instead.
func TestChunkedAnswerCapped(t *testing.T) {
	old := maxChunkedBytes
	maxChunkedBytes = 8 << 10
	defer func() { maxChunkedBytes = old }()
	var asks, clears atomic.Int32
	piece := strings.Repeat("x", 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req insRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.API.SID == "clear" {
			clears.Add(1)
			return
		}
		n := asks.Add(1)
		fmt.Fprintf(w, `<?xml version="1.0"?><ins_api><sid>s%d</sid><outputs><output><body>%s</body><code>200</code><msg>Success</msg></output></outputs></ins_api>`, n, piece)
	}))
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	_, err := c.ShowChunked(context.Background(), "show zoneset active")
	if !errors.Is(err, errChunkCap) || !strings.Contains(Why(err), "memory cap") {
		t.Fatalf("err %v (why %q)", err, Why(err))
	}
	if a := asks.Load(); a < 8 || a > 10 || clears.Load() != 1 {
		t.Fatalf("%d pieces asked, %d clears", a, clears.Load())
	}
}

func TestSingleReplyCapped(t *testing.T) {
	old := maxChunkedBytes
	maxChunkedBytes = 8 << 10
	defer func() { maxChunkedBytes = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ins_api":{"outputs":{"output":{"code":"200","body":{"x":"%s"}}}}}`, strings.Repeat("y", 20<<10))
	}))
	defer srv.Close()
	src := testSource(t, srv.URL)
	src.Budget.MaxCallsPerSecond = 1000
	c, _ := New(src, nil)
	_, err := c.Show(context.Background(), "show version")
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("err %v", err)
	}
}
