package collector

import (
	"testing"
	"time"
)

// A live read that panics (an answer the parser cannot take) fails that
// read; the next read of the same key runs again instead of waiting forever
// on a flight that never lands.
func TestOndemandPanicDoesNotWedgeKey(t *testing.T) {
	var o ondemand
	_, err := o.get("dev|u1|000|0001", func() (any, error) { panic("index out of range") })
	if err == nil {
		t.Fatal("want an error from a panicking read")
	}
	done := make(chan any, 1)
	go func() {
		v, _ := o.get("dev|u1|000|0001", func() (any, error) { return "ok", nil })
		done <- v
	}()
	select {
	case v := <-done:
		if v != "ok" {
			t.Fatalf("got %v", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second read of the key hangs after the first one panicked")
	}
}
