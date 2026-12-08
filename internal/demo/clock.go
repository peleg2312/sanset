//go:build !(js && wasm)

package demo

import "time"

func wallSec() float64 { return float64(time.Now().Unix()) }
