// Package atomicfile writes files that a reader never sees half written, and
// that two collector pods sharing one data volume can write at the same time:
// each write goes to a temp name unique to the pod and process (hostname, pid,
// counter), is flushed, then renamed over the target. The last rename wins.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

var seq atomic.Uint64

// TempPath is a temp name next to path, unique per pod, process and call.
func TempPath(path string) string {
	h, _ := os.Hostname()
	if h == "" {
		h = "h"
	}
	h = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 {
			return '_'
		}
		return r
	}, h)
	return fmt.Sprintf("%s.tmp-%s-%d-%d", path, h, os.Getpid(), seq.Add(1))
}

// WriteFile writes b to a unique temp file, syncs it and renames it to path.
// A failed write leaves no temp file.
func WriteFile(path string, b []byte, perm os.FileMode) error {
	tmp := TempPath(path)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// RemoveStale deletes leftover temp files of path (a pod that crashed
// mid-write, or the old fixed ".tmp" name) older than age. Younger ones may
// belong to another pod writing right now.
func RemoveStale(path string, age time.Duration) {
	m, _ := filepath.Glob(path + ".tmp*")
	for _, f := range m {
		if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > age {
			os.Remove(f)
		}
	}
}
