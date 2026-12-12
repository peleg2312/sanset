package upgrade

import (
	"fmt"
	"io"
)

// diskSpace is diskSpaceOS; tests replace it.
var diskSpace = diskSpaceOS

// MinFreeBytes is the margin an upload or unpack keeps above the kubelet's
// eviction line (nodefs.available<10%, deploy/bundle/cluster.sh): the
// upgrade files live on the same disk as k3s and etcd, and an 8 GB file
// sent by mistake would otherwise fill it before its signature is read.
var MinFreeBytes int64 = 2 << 30

// guardEvery is how many bytes are written between two disk checks.
const guardEvery = 64 << 20

// diskGuard is a writer that stops before the disk at dir gets too full.
type diskGuard struct {
	w     io.Writer
	dir   string
	since int64
}

func newDiskGuard(w io.Writer, dir string) (*diskGuard, error) {
	g := &diskGuard{w: w, dir: dir}
	return g, g.check()
}

func (g *diskGuard) check() error { return diskRoom(g.dir, 0) }

// diskRoom: need more bytes still fit on the disk at dir above the margin.
func diskRoom(dir string, need int64) error {
	free, total, err := diskSpace(dir)
	if err != nil {
		return nil // cannot tell (not unix): the size limits still hold
	}
	keep := total/10 + MinFreeBytes
	if free-need < keep {
		what := ""
		if need > 0 {
			what = fmt.Sprintf(", needs %.1f GB for this file and its unpacked copy,", float64(need)/1e9)
		}
		return &DiskFullError{fmt.Sprintf("refused: the disk at %s has %.1f GB free%s and must keep %.1f GB for k3s and etcd; free some space (old backups, images) and try again",
			dir, float64(free)/1e9, what, float64(keep)/1e9)}
	}
	return nil
}

func (g *diskGuard) Write(p []byte) (int, error) {
	if g.since+int64(len(p)) >= guardEvery {
		if err := g.check(); err != nil {
			return 0, err
		}
		g.since = 0
	}
	n, err := g.w.Write(p)
	g.since += int64(n)
	return n, err
}

// DiskFullError says an upload or unpack stopped to keep the disk usable.
type DiskFullError struct{ msg string }

func (e *DiskFullError) Error() string { return e.msg }

// VolumeSpace returns the bytes free (unprivileged) and the size of the file
// system at dir: the same statfs the upload guard uses, for the volume line
// of the Settings health strip. An error: not known (not unix, no such dir).
func VolumeSpace(dir string) (free, total int64, err error) { return diskSpace(dir) }
