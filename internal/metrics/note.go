package metrics

import (
	"fmt"
	"sync"
)

var (
	noteMu    sync.Mutex
	noteNames = map[string]string{} // source/instance -> current note series name
)

// SourceNote publishes sanset_source_note{source,instance,level,note} = 1:
// the plain "why it is not fully working" line Settings > Sources shows for
// a source that answers but is half-working (level "warn") or stopped
// reporting (level "down"). An empty note drops it. One note per source and
// instance: a new one replaces the old.
func SourceNote(source, instance, level, note string) {
	k := source + "/" + instance
	noteMu.Lock()
	defer noteMu.Unlock()
	old, had := noteNames[k]
	if note == "" {
		if had {
			Self.UnregisterMetric(old)
			delete(noteNames, k)
		}
		return
	}
	if len(note) > 600 {
		note = note[:600] + "..."
	}
	name := fmt.Sprintf(`sanset_source_note{source=%q,instance=%q,level=%q,note=%q}`, source, instance, level, note)
	if had && old != name {
		Self.UnregisterMetric(old)
	}
	noteNames[k] = name
	gauge(name, 1)
}
