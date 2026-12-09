package collector

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// SIGTERM while an api replica downloads topology.db: the collector waits
// for the request (within the grace) before it returns, instead of exiting
// as soon as ListenAndServe returns and cutting the download.
func TestServeUntilWaitsForInflight(t *testing.T) {
	started := make(chan struct{})
	srv := &http.Server{Addr: "127.0.0.1:21103", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(500 * time.Millisecond)
		io.WriteString(w, "whole file")
	})}
	ctx, cancel := context.WithCancel(context.Background())
	wait := serveUntil(ctx, srv, 5*time.Second)
	var body string
	got := make(chan error, 1)
	go func() {
		var resp *http.Response
		var err error
		for range 50 { // the listener comes up in the background
			if resp, err = http.Get("http://127.0.0.1:21103/topology.db"); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			got <- err
			return
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		body = string(b)
		got <- err
	}()
	<-started
	cancel()
	wait()
	// Returned: the in-flight answer must be complete by now.
	select {
	case err := <-got:
		if err != nil || body != "whole file" {
			t.Fatalf("download cut: %q %v", body, err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveUntil returned before the in-flight request finished")
	}

	// Returning early (error before ctx ends) does not hang.
	srv2 := &http.Server{Addr: "127.0.0.1:21104", Handler: http.NotFoundHandler()}
	w2 := serveUntil(context.Background(), srv2, time.Second)
	d := make(chan struct{})
	go func() { w2(); close(d) }()
	select {
	case <-d:
	case <-time.After(3 * time.Second):
		t.Fatal("wait hung when the caller returned before ctx ended")
	}
}
