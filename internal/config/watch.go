package config

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"time"
)

// Watch re-reads path (and the Settings overlay it names) every interval and
// calls apply with the new config when either changed and the result parses
// and validates. A bad edit is logged once and the running config stays.
// Kubernetes updates a mounted ConfigMap (not subPath) in place within about
// a minute.
func Watch(ctx context.Context, path string, every time.Duration, apply func(*Config)) {
	sum := func() ([32]byte, *State, error) {
		st, err := LoadState(path)
		if err != nil {
			return [32]byte{}, nil, err
		}
		return sha256.Sum256(st.Bytes), st, nil
	}
	last, _, _ := sum()
	t := time.NewTicker(every)
	defer t.Stop()
	var lastErr string
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		h, st, err := sum()
		if err == nil && h == last {
			continue
		}
		if err == nil {
			var cfg *Config
			if cfg, err = Effective(st.Raw); err == nil {
				last, lastErr = h, ""
				slog.Info("config changed", "path", path, "sources", len(cfg.Sources), "overlay", st.Overlay.Sections())
				apply(cfg)
				continue
			}
		}
		if err.Error() != lastErr {
			lastErr = err.Error()
			slog.Error("config change rejected, keeping the running config", "path", path, "err", err)
		}
	}
}
