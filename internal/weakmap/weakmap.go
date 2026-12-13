// Package weakmap is a memo keyed by an object's pointer that does not keep
// the object alive: once the key is garbage, its entry is dropped.
//
// A package-level sync.Map keyed by *Server (or a demo *Estate) holds every
// key it ever saw, and with it everything the key reaches: in a test binary
// that builds hundreds of servers and estates, all of them, for good.
package weakmap

import (
	"runtime"
	"sync"
	"weak"
)

// Map maps *K to V without keeping *K alive. V must not point back to the
// key (the entry would then keep its key, and itself, alive). The zero Map
// is ready to use.
type Map[K, V any] struct {
	m sync.Map // weak.Pointer[K] -> V
}

// Load returns the value kept for k.
func (w *Map[K, V]) Load(k *K) (V, bool) {
	v, ok := w.m.Load(weak.Make(k))
	if !ok {
		var zero V
		return zero, false
	}
	return v.(V), true
}

// LoadOrStore returns the value kept for k, or keeps v and returns it.
func (w *Map[K, V]) LoadOrStore(k *K, v V) V {
	key := weak.Make(k)
	got, loaded := w.m.LoadOrStore(key, v)
	if !loaded {
		runtime.AddCleanup(k, w.drop, key)
	}
	return got.(V)
}

// Store keeps v for k.
func (w *Map[K, V]) Store(k *K, v V) {
	key := weak.Make(k)
	if _, loaded := w.m.Swap(key, v); !loaded {
		runtime.AddCleanup(k, w.drop, key)
	}
}

func (w *Map[K, V]) drop(key weak.Pointer[K]) { w.m.Delete(key) }

// Len counts the entries (tests).
func (w *Map[K, V]) Len() int {
	n := 0
	w.m.Range(func(any, any) bool { n++; return true })
	return n
}
