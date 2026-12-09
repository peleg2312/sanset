package sources

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// LoadJSONFiles reads every file dir/<prefix>*.json as a T, in name order.
// A file that cannot be read or decoded, or that check refuses (check may be
// nil), is left out and reported as a problem (kind inventory_unreadable) of
// source, with the instance taken from the file name: one broken file (an
// empty file after a power loss on an older release, a file from a release
// with another shape, a stray copy) must not stop the topology build for
// every source, nor a collector's restart from its other saved files. That
// file's objects are missing until its collector saves it again (hourly). A
// broken file is reported once per change of the file, not on every load.
// Only a dir that cannot be listed is an error; a missing dir gives nothing.
func LoadJSONFiles[T any](dir, prefix, source string, check func(*T) error) ([]*T, error) {
	files, err := filepath.Glob(filepath.Join(dir, prefix+"*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*T
	for _, f := range files {
		var v T
		b, err := os.ReadFile(f)
		if err == nil {
			if len(b) == 0 {
				err = errors.New("empty file")
			} else {
				err = json.Unmarshal(b, &v)
			}
		}
		if err == nil && check != nil {
			err = check(&v)
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // removed between the listing and the read
			}
			base := filepath.Base(f)
			if reportOnce(f) {
				Problem(source, strings.TrimSuffix(strings.TrimPrefix(base, prefix), ".json"), "inventory_unreadable",
					fmt.Sprintf("%s: %v: left out of the topology until its collector saves it again", base, err))
			}
			continue
		}
		out = append(out, &v)
	}
	return out, nil
}

// reported: broken files already reported, by path, with their size and
// modification time (a file saved again is checked and reported anew).
var reported struct {
	sync.Mutex
	m map[string]string
}

func reportOnce(path string) bool {
	id := ""
	if fi, err := os.Stat(path); err == nil {
		id = fmt.Sprint(fi.Size(), fi.ModTime().UnixNano())
	}
	reported.Lock()
	defer reported.Unlock()
	if reported.m == nil {
		reported.m = map[string]string{}
	}
	if old, ok := reported.m[path]; ok && old == id {
		return false
	}
	reported.m[path] = id
	return true
}

// reportedReset forgets the reported files (tests).
func reportedReset() {
	reported.Lock()
	reported.m = nil
	reported.Unlock()
}
