package config

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"os"
	"time"
)

// Watch re-reads path every interval and calls apply with the new config
// when its content changed and it parses and validates. A bad edit is
// logged once and the running config stays. Kubernetes updates a mounted
// ConfigMap (not subPath) in place within about a minute.
func Watch(ctx context.Context, path string, every time.Duration, apply func(*Config)) {
	sum := func() ([32]byte, []byte, error) {
		b, err := os.ReadFile(path)
		return sha256.Sum256(b), b, err
	}
	last, _, _ := sum()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h, b, err := sum()
		if err != nil || h == last {
			continue
		}
		last = h
		cfg, err := Parse(b)
		if err != nil {
			slog.Error("config change rejected, keeping the running config", "path", path, "err", err)
			continue
		}
		slog.Info("config changed", "path", path, "sources", len(cfg.Sources))
		apply(cfg)
	}
}
