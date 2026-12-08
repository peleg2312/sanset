//go:build js && wasm

package demo

import (
	"sync"
	"sync/atomic"
	"time"
)

// In the browser time.Now is a call into JavaScript, and the made-up metrics
// asked for it once per sample (millions per estate-wide answer). A
// second-resolution clock, ticked by one goroutine, is enough for them.
var (
	clockOnce sync.Once
	clockSec  atomic.Int64
)

func wallSec() float64 {
	clockOnce.Do(func() {
		clockSec.Store(time.Now().Unix())
		go func() {
			for t := range time.Tick(time.Second) {
				clockSec.Store(t.Unix())
			}
		}()
	})
	return float64(clockSec.Load())
}
