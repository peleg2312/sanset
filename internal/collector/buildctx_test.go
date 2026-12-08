package collector

import (
	"context"
	"testing"
	"time"
)

func TestBuildContext(t *testing.T) {
	// The cycle deadline passing does not stop the build.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	b, done := buildContext(ctx, time.Second)
	defer done()
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond)
	if b.Err() != nil {
		t.Fatalf("build stopped at the cycle deadline: %v", b.Err())
	}
	// A real cancel (shutdown, lost lease) stops it.
	parent, stop := context.WithCancel(context.Background())
	ctx2, c2 := context.WithTimeout(parent, time.Hour)
	defer c2()
	b2, done2 := buildContext(ctx2, time.Hour)
	defer done2()
	stop()
	select {
	case <-b2.Done():
	case <-time.After(time.Second):
		t.Fatal("build kept running after cancel")
	}
	// Its own timeout ends it.
	b3, done3 := buildContext(context.Background(), 10*time.Millisecond)
	defer done3()
	select {
	case <-b3.Done():
	case <-time.After(time.Second):
		t.Fatal("no timeout")
	}
}
