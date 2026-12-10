package mds

import (
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
)

// One switch configured twice (two names, the same switch through its IP and
// its DNS name, or both supervisors' addresses) is polled twice: twice the
// NX-API sessions (NX-OS wants fewer than 3 pollers per switch) and its ports
// counted twice in fabric totals. Config only refuses duplicate names, so
// after each inventory the switch's identity is compared with the other
// sources' (process-wide: the collector and `sanset probe` run every switch
// in one process). Nothing is dropped from config: it is said in the log
// (once), as a source problem and in the Sources page reason, and in probe.

var (
	idMu  sync.Mutex
	idOf  = map[string]map[string]time.Time{} // identity -> source -> when it last read it
	idTTL = 3 * time.Hour                     // older: a removed or renamed source
)

// identities of an inventory: the switch WWN (unique per switch); the
// address polled, as host:port from the URL (two switches behind one jump
// host or port-forward share the host but not the port); the hostname when
// no switch WWN was read (factory "switch" left out: many switches keep it).
func identities(inv *Inventory, addr string) []string {
	var ids []string
	if w := strings.ToLower(strings.TrimSpace(inv.SwitchWWN)); w != "" {
		ids = append(ids, "switch wwn "+w)
	} else if h := strings.ToLower(strings.TrimSpace(inv.Hostname)); h != "" && h != "switch" {
		ids = append(ids, "hostname "+h)
	}
	if a := strings.ToLower(strings.TrimSpace(addr)); a != "" {
		ids = append(ids, "address "+a)
	} else if ip := strings.ToLower(strings.TrimSpace(inv.MgmtIP)); ip != "" {
		ids = append(ids, "address "+ip)
	}
	return ids
}

// duplicateOf registers this switch's identity and returns the reason text
// when another configured source read the same switch ("" if none).
func (col *Collector) duplicateOf(now time.Time) string {
	if col.inv == nil {
		return ""
	}
	name := col.c.src.Name
	others := map[string][]string{}
	idMu.Lock()
	for _, id := range identities(col.inv, pollAddr(col.c.src.URL)) {
		by := idOf[id]
		if by == nil {
			by = map[string]time.Time{}
			idOf[id] = by
		}
		by[name] = now
		for o, at := range by {
			if o == name {
				continue
			}
			if d := now.Sub(at); d >= idTTL || d <= -idTTL {
				delete(by, o)
				continue
			}
			others[o] = append(others[o], id)
		}
	}
	idMu.Unlock()
	if len(others) == 0 {
		col.dupSaid = ""
		return ""
	}
	names := make([]string, 0, len(others))
	for n := range others {
		names = append(names, n)
	}
	sort.Strings(names)
	text := fmt.Sprintf("same switch as source %s (%s): polled twice (double NX-API sessions, ports counted twice); remove one from config",
		strings.Join(names, ", "), strings.Join(others[names[0]], ", "))
	if col.dupSaid != text {
		col.dupSaid = text
		slog.Warn("MDS switch configured twice", "switch", name, "same_as", strings.Join(names, ","), "by", strings.Join(others[names[0]], ","))
		sources.Problem(config.TypeMDS, name, "duplicate_switch", text)
	}
	return text
}

// ResetIdentities forgets every switch identity (tests).
func ResetIdentities() {
	idMu.Lock()
	idOf = map[string]map[string]time.Time{}
	idMu.Unlock()
}

// pollAddr is the URL's host:port ("" when unparsable): the same switch by IP
// and by DNS name still differ here, which the switch WWN catches.
func pollAddr(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
