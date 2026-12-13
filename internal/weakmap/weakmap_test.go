package weakmap

import (
	"runtime"
	"testing"
	"time"
)

type big struct{ b [1 << 20]byte }

func TestEntryDroppedWithItsKey(t *testing.T) {
	var m Map[big, int]
	k := &big{}
	if got := m.LoadOrStore(k, 1); got != 1 {
		t.Fatalf("LoadOrStore = %d, want 1", got)
	}
	if got := m.LoadOrStore(k, 2); got != 1 {
		t.Fatalf("second LoadOrStore = %d, want the kept 1", got)
	}
	m.Store(k, 3)
	if v, ok := m.Load(k); !ok || v != 3 {
		t.Fatalf("Load = %d %v, want 3 true", v, ok)
	}
	if _, ok := m.Load(&big{}); ok {
		t.Fatal("Load of another key found an entry")
	}
	runtime.KeepAlive(k)
	k = nil
	for i := 0; i < 50 && m.Len() > 0; i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if n := m.Len(); n != 0 {
		t.Fatalf("%d entries left after their key was collected", n)
	}
}
