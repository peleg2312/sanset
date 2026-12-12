// Package vcevents keeps the vCenter events a direct vCenter source reads
// (docs/vcenter.md, "Events"): VM reconfigurations that changed a resource
// setting (a virtual disk's IOPS limit, the CPU limit or reservation,
// memory, vCPUs) and vMotion / relocate moves, each with who, when (the
// event's own time in vCenter) and what. The collector saves one file per
// source; the topology build turns new events into change history rows
// (kind "vcevent"), so the What changed and History pages show them.
//
// No govmomi here: the topology reads these files without the vSphere types.
package vcevents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/atomicfile"
)

// Dir is the sub-folder of the kuparashit folder with one file per vcenter
// source (<source>.json). Not DirectDir: the export loader never reads it.
const Dir = "vcevents"

// Keep is how long saved events stay in the file. The change history keeps
// its rows 90 days by itself; the file only has to hold an event until a
// topology build has recorded it, and the keys for de-duplication.
const Keep = 7 * 24 * time.Hour

// MaxEvents caps one source's file (newest kept). A busy DRS cluster moves
// a few hundred VMs a day.
const MaxEvents = 20000

// Kinds of event.
const (
	KindReconfigure = "reconfigure" // VmReconfiguredEvent with a resource setting changed
	KindVMotion     = "vmotion"     // VmMigratedEvent, DrsVmMigratedEvent
	KindRelocate    = "relocate"    // VmRelocatedEvent (cold migration, Storage vMotion with host change)
)

// Change is one setting a reconfiguration changed. From is "" when neither
// the event nor the inventory before it says the old value.
type Change struct {
	What string `json:"what"` // "disk scsi0:1 IOPS limit", "CPU limit", "memory"
	From string `json:"from,omitempty"`
	To   string `json:"to"`
	Disk string `json:"disk,omitempty"` // the disk's instance (scsi0:1) for a disk setting
}

// Event is one vCenter event SANset keeps.
type Event struct {
	Key  int64     `json:"key"` // vCenter's event key (unique per vCenter)
	At   time.Time `json:"at"`  // createdTime, vCenter's own clock
	Kind string    `json:"kind"`
	Type string    `json:"type"` // the vSphere event type
	VM   string    `json:"vm"`
	MOID string    `json:"moid,omitempty"`
	User string    `json:"user,omitempty"` // userName; "" for DRS and system tasks
	// Host is the VM's host after the event (the destination of a move);
	// FromHost the source host of a move.
	Host     string   `json:"host,omitempty"`
	FromHost string   `json:"from_host,omitempty"`
	FromDS   string   `json:"from_ds,omitempty"`
	ToDS     string   `json:"to_ds,omitempty"`
	Changes  []Change `json:"changes,omitempty"`
}

// File is one source's saved events.
type File struct {
	Source string `json:"source"`
	VC     string `json:"vc"` // the vCenter name the topology uses
	// ReadTo is the end of the last successful read (no-gap rule 3: the
	// next read starts here, minus a small overlap the keys de-duplicate).
	ReadTo time.Time `json:"read_to"`
	Events []Event   `json:"events"`
}

// Who is the event's user in words: "DRS" for a DRS move or a system task.
func (e Event) Who() string {
	switch {
	case e.User != "":
		return e.User
	case strings.HasPrefix(e.Type, "Drs"):
		return "DRS"
	}
	return "vCenter"
}

// Action is the change history's action word.
func (e Event) Action() string {
	switch e.Kind {
	case KindReconfigure:
		return "reconfigured"
	case KindVMotion:
		return "vmotion"
	case KindRelocate:
		return "relocated"
	}
	return e.Kind
}

// Text says the event in one line: "Reconfigure VM by CORP\jdoe: disk
// scsi0:1 IOPS limit unlimited → 150", "vMotion by DRS: esx01 → esx02".
func (e Event) Text() string {
	switch e.Kind {
	case KindReconfigure:
		var parts []string
		for _, c := range e.Changes {
			if c.From != "" && c.From != c.To {
				parts = append(parts, fmt.Sprintf("%s %s → %s", c.What, c.From, c.To))
			} else {
				parts = append(parts, fmt.Sprintf("%s set to %s", c.What, c.To))
			}
		}
		s := "Reconfigure VM by " + e.Who()
		if len(parts) > 0 {
			s += ": " + strings.Join(parts, "; ")
		}
		return s
	case KindVMotion, KindRelocate:
		s := "vMotion by " + e.Who()
		if e.Kind == KindRelocate {
			s = "Relocate VM by " + e.Who()
		}
		var parts []string
		if e.FromHost != "" || e.Host != "" {
			if e.FromHost != "" && e.FromHost != e.Host {
				parts = append(parts, fmt.Sprintf("host %s → %s", dash(e.FromHost), dash(e.Host)))
			} else {
				parts = append(parts, "host "+dash(e.Host))
			}
		}
		if e.FromDS != "" && e.ToDS != "" && e.FromDS != e.ToDS {
			parts = append(parts, fmt.Sprintf("datastore %s → %s", e.FromDS, e.ToDS))
		}
		if len(parts) > 0 {
			s += ": " + strings.Join(parts, ", ")
		}
		return s
	}
	return e.Type + " by " + e.Who()
}

func dash(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// Merge adds cur to prev: one event per key (cur wins), events older than
// Keep before now dropped, oldest first, at most MaxEvents (newest kept).
// It returns the merged list and how many of cur were new.
func Merge(prev, cur []Event, now time.Time) ([]Event, int) {
	cut := now.Add(-Keep)
	by := make(map[int64]int, len(prev)+len(cur))
	out := make([]Event, 0, len(prev)+len(cur))
	for _, e := range prev {
		if e.At.Before(cut) {
			continue
		}
		if i, ok := by[e.Key]; ok {
			out[i] = e
			continue
		}
		by[e.Key] = len(out)
		out = append(out, e)
	}
	added := 0
	for _, e := range cur {
		if e.At.Before(cut) {
			continue
		}
		if i, ok := by[e.Key]; ok {
			out[i] = e
			continue
		}
		by[e.Key] = len(out)
		out = append(out, e)
		added++
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > MaxEvents {
		out = out[len(out)-MaxEvents:]
	}
	return out, added
}

// path is the file of a source.
func path(dir, source string) string {
	return filepath.Join(dir, Dir, strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(source)+".json")
}

// Save writes a source's events (atomically).
func Save(dir string, f *File) error {
	p := path(dir, f.Source)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(p, b, 0o644)
}

// Load reads one source's file; nil, nil when there is none.
func Load(dir, source string) (*File, error) {
	return loadFile(path(dir, source))
}

func loadFile(p string) (*File, error) {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(p), err)
	}
	return &f, nil
}

// LoadAll reads every source's file in dir, sorted by source. A file that
// cannot be read is skipped (its events wait for the next good save).
func LoadAll(dir string) []*File {
	ms, _ := filepath.Glob(filepath.Join(dir, Dir, "*.json"))
	sort.Strings(ms)
	var out []*File
	for _, p := range ms {
		if f, err := loadFile(p); err == nil && f != nil {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out
}
