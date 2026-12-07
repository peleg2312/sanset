package main

import (
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
)

// startPprof serves Go's profiler on SANSET_PPROF (e.g. 127.0.0.1:6060) when
// it is set. Off by default; meant for a port-forward during a load test,
// never for a Service.
func startPprof() {
	addr := os.Getenv("SANSET_PPROF")
	if addr == "" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	go func() {
		slog.Info("pprof", "listen", addr)
		if err := http.ListenAndServe(addr, mux); err != nil {
			slog.Warn("pprof", "err", err)
		}
	}()
}
