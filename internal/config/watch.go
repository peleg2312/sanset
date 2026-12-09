package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"
)

// ReloadStatus, when set, is told after every check that found a change: nil
// when the new config was applied (or the running one is back), the error when
// it was rejected and the old one keeps running. main sets it to a metric.
var ReloadStatus func(err error)

func reloadStatus(err error) {
	if f := ReloadStatus; f != nil {
		f(err)
	}
}

// Watch re-reads path (and the Settings overlay it names) every interval and
// calls apply with the new config when either changed and the result parses
// and validates. A bad edit is logged once and the running config stays.
// Kubernetes updates a mounted ConfigMap (not subPath) in place within about
// a minute.
//
// The files the config names (passwords, tokens, CAs, keys: every *_file
// key) count as part of it: a rotated Kubernetes Secret (its ..data symlink
// swapped) or a new CA calls apply too, with the same config, so parts that
// read a file once (a source's CA, the AI key) can rebuild. FileStamp tells
// which part's files changed.
func Watch(ctx context.Context, path string, every time.Duration, apply func(*Config)) {
	sum := func() ([32]byte, *State, error) {
		st, err := LoadState(path)
		if err != nil {
			return [32]byte{}, nil, err
		}
		h := sha256.New()
		h.Write(st.Bytes)
		if cfg, err := Effective(st.Raw); err == nil {
			h.Write([]byte(FileStamp(cfg)))
		}
		var sum [32]byte
		h.Sum(sum[:0])
		return sum, st, nil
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
			// Back on the running config (an invalid edit was reverted): the
			// next invalid edit, even with the same message, is news again.
			if lastErr != "" {
				lastErr = ""
				reloadStatus(nil)
			}
			continue
		}
		if err == nil {
			var cfg *Config
			if cfg, err = Effective(st.Raw); err == nil {
				last, lastErr = h, ""
				reloadStatus(nil)
				slog.Info("config changed", "path", path, "sources", len(cfg.Sources), "overlay", st.Overlay.Sections())
				apply(cfg)
				continue
			}
		}
		reloadStatus(err)
		if err.Error() != lastErr {
			lastErr = err.Error()
			slog.Error("config change rejected, keeping the running config", "path", path, "err", err)
		}
	}
}

// FileStamp is a hash of the content of every file v names in a *_file key
// (walked through structs, pointers and slices; a MetricsLive section adds
// the files its keys stand for). A missing file hashes as missing, so it
// appearing later changes the stamp. "" when v names no file.
func FileStamp(v any) string {
	var files []string
	collectFiles(reflect.ValueOf(v), &files)
	if len(files) == 0 {
		return ""
	}
	sort.Strings(files)
	h := sha256.New()
	prev := ""
	for _, f := range files {
		if f == prev {
			continue
		}
		prev = f
		h.Write([]byte(f))
		h.Write([]byte{0})
		if b, err := os.ReadFile(f); err == nil {
			s := sha256.Sum256(b)
			h.Write(s[:])
		} else {
			h.Write([]byte("missing"))
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

var (
	metricsLiveType = reflect.TypeOf(MetricsLive{})
	remoteAuthType  = reflect.TypeOf(RemoteAuth{})
)

func collectFiles(v reflect.Value, out *[]string) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			collectFiles(v.Elem(), out)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			collectFiles(v.Index(i), out)
		}
	case reflect.Struct:
		switch v.Type() {
		case metricsLiveType:
			// Keys of the secrets folder and CA names, not paths: stamp the
			// CA files they stand for (passwords and tokens are read per call).
			m := v.Interface().(MetricsLive)
			for _, r := range []MetricsRead{m.Read(""), m.Harvest.Read("")} {
				if r.CAFile != "" {
					*out = append(*out, r.CAFile)
				}
			}
			return
		case remoteAuthType:
			return
		}
		t := v.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			fv := v.Field(i)
			if fv.Kind() == reflect.String {
				name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
				if strings.HasSuffix(name, "_file") && fv.String() != "" {
					*out = append(*out, fv.String())
				}
				continue
			}
			collectFiles(fv, out)
		}
	}
}
