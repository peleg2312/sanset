package sources

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/peleg2312/sanset/internal/atomicfile"
)

// SaveJSON writes v as JSON to dir/name so that a reader sees either the
// old file or the whole new one, also after a crash or power loss: a
// temporary file is written and fsynced, renamed over the old one, and the
// rename itself is fsynced. Without the fsyncs a node that loses power soon
// after a save can come back with an empty file under the new name (XFS on
// RHEL does not flush on rename), and one unreadable inventory stops every
// topology build until the source saves again.
func SaveJSON(dir, name string, v any) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	name = SafeName(name)
	p := filepath.Join(dir, name)
	tmp := atomicfile.TempPath(p) // unique per pod: two collectors may share the volume
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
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
	if err != nil {
		os.Remove(tmp) // a full disk keeps no half file
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// SafeName is a saved file's name with every path separator replaced, so a
// source named "dc1/pmax" saves "powermax-dc1_pmax.json" in the inventory
// dir (before, the save failed every hour and the source never reached the
// topology). Names without one are unchanged, so existing files keep theirs.
func SafeName(name string) string {
	return strings.NewReplacer("/", "_", "\\", "_", "\x00", "_").Replace(name)
}
