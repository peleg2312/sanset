//go:build !(js && wasm)

package jsyield

// Maybe does nothing outside the browser: goroutines are preempted there.
func Maybe() {}
