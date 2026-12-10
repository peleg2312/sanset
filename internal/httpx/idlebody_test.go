package httpx

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIdleReads(t *testing.T) {
	got := make(chan error, 2)
	h := IdleReads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		got <- err
		_ = n
	}), 300*time.Millisecond)
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ReadHeaderTimeout = time.Second
	srv.Start()
	defer srv.Close()

	// A slow but moving upload outlasts the idle time in total.
	c, _ := net.Dial("tcp", srv.Listener.Addr().String())
	defer c.Close()
	c.Write([]byte("POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n"))
	for i := 0; i < 10; i++ {
		time.Sleep(100 * time.Millisecond)
		c.Write([]byte("a"))
	}
	if err := <-got; err != nil {
		t.Fatalf("moving upload failed: %v", err)
	}

	// A stalled one is cut after the idle time.
	c2, _ := net.Dial("tcp", srv.Listener.Addr().String())
	defer c2.Close()
	c2.Write([]byte("POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nab"))
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("stalled upload was not cut")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stalled upload held the handler")
	}
}
