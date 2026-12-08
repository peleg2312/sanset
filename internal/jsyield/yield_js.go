//go:build js && wasm

// Package jsyield lets the browser demo's API share its one thread fairly.
//
// Go on WebAssembly runs every goroutine on the page's worker thread and only
// hands the thread back to JavaScript when no goroutine can run. One
// estate-wide answer (seconds of work there) then held the thread: the worker
// could not even pass the next request in, so a page that needed a 10 ms
// answer waited for every slow answer asked before it. Long loops call Maybe:
// at most every slice of work it parks the caller until JavaScript has had a
// turn, which lets queued requests in and their (usually quick) answers out.
package jsyield

import (
	"sync"
	"syscall/js"
	"time"
)

// slice is how long Go keeps the thread before giving JavaScript a turn.
const slice = 40 * time.Millisecond

var (
	mu   sync.Mutex
	last = time.Now() // when JavaScript last had a turn
	wait chan struct{}
)

// Maybe parks the caller until JavaScript has had a turn, if Go has held the
// thread for more than a slice. Cheap when it does not.
func Maybe() {
	mu.Lock()
	if time.Since(last) < slice {
		mu.Unlock()
		return
	}
	if wait == nil {
		ch := make(chan struct{})
		wait = ch
		var fn js.Func
		fn = js.FuncOf(func(js.Value, []js.Value) any {
			mu.Lock()
			close(ch)
			wait, last = nil, time.Now()
			mu.Unlock()
			fn.Release()
			return nil
		})
		js.Global().Call("setTimeout", fn, 0)
	}
	ch := wait
	mu.Unlock()
	<-ch
}
