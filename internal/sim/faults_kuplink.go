package sim

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Kuparashit fault modes for what the topology links (docs/simulation.md):
// device ids in the forms vSphere tools print them, and items left out.
// Each made a LUN in use read as "unused, unmask it" before.
const (
	// FaultKupJoinedIDs: every VM's naas list is one string (", "-joined;
	// every other VM ";"), and every host's luns one space-joined string
	// (PowerShell's "$list").
	FaultKupJoinedIDs = "kup-joined-ids"
	// FaultKupDeviceForms: datastore naa as "naa.X:1" (VMFS partition),
	// "/vmfs/devices/disks/naa.X" and "EMC Fibre Channel Disk (naa.X)", in
	// turn.
	FaultKupDeviceForms = "kup-device-forms"
	// FaultKupLeftOut: the first datastore is a string (left out), and the
	// second has naa "ERROR: device lookup timed out" (device unknown).
	FaultKupLeftOut = "kup-left-out"
	// FaultKupBootLUN: every host also lists a boot LUN only it sees.
	FaultKupBootLUN = "kup-boot-lun"
	// FaultKupEUIGaps: the host device lists as some site export scripts
	// write them: even hosts list naa devices only (every eui. left out),
	// odd hosts give eui. devices as bare hex. Datastores and RDMs keep
	// eui.<system><volume>. PowerFlex VMs read "host does not see the volume".
	FaultKupEUIGaps = "kup-esx-eui-gaps"
)

func init() {
	FaultModes = append(FaultModes, FaultKupJoinedIDs, FaultKupDeviceForms, FaultKupLeftOut, FaultKupBootLUN, FaultKupEUIGaps)
}

// KupBootLUN is the boot LUN kup-boot-lun gives the i-th host (by url).
func KupBootLUN(i int) string { return fmt.Sprintf("naa.60000970000197809999%012x", i) }

// kupLinkFault applies the modes above to one answer.
func (e *Estate) kupLinkFault(kind string, body []byte) []byte {
	joined, forms, left, boot := e.Fault(FaultKupJoinedIDs), e.Fault(FaultKupDeviceForms), e.Fault(FaultKupLeftOut), e.Fault(FaultKupBootLUN)
	euiGaps := e.Fault(FaultKupEUIGaps)
	if !joined && !forms && !left && !boot && !euiGaps {
		return body
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return body
	}
	items := kupItems(v, kind)
	if len(items) == 0 {
		return body
	}
	strs := func(x any) []string {
		l, _ := x.([]any)
		var out []string
		for _, s := range l {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	switch kind {
	case "esx":
		for i, h := range items {
			l := strs(h["luns"])
			if euiGaps {
				odd := 0 // by the host's url, so a host keeps its form every read
				for _, c := range fmt.Sprint(h["url"]) {
					odd += int(c)
				}
				var k []string
				for _, n := range l {
					switch hex, ok := strings.CutPrefix(n, "eui."); {
					case !ok:
						k = append(k, n)
					case odd%2 == 1:
						k = append(k, hex)
					}
				}
				l = k
				h["luns"] = l
			}
			if boot {
				l = append(l, KupBootLUN(i))
			}
			if joined && len(l) > 1 {
				h["luns"] = strings.Join(l, " ")
			} else if boot {
				h["luns"] = l
			}
		}
	case "vm":
		if joined {
			n := 0
			for _, x := range items {
				if l := strs(x["naas"]); len(l) > 0 {
					sep := ", "
					if n%2 == 1 {
						sep = ";"
					}
					x["naas"] = strings.Join(l, sep)
					n++
				}
			}
		}
	case "ds":
		if forms {
			n := 0
			for _, d := range items {
				s, _ := d["naa"].(string)
				if !strings.HasPrefix(s, "naa.") {
					continue
				}
				d["naa"] = []string{s + ":1", "/vmfs/devices/disks/" + s, "EMC Fibre Channel Disk (" + s + ")"}[n%3]
				n++
			}
		}
		if left {
			if len(items) > 1 {
				items[1]["naa"] = "ERROR: device lookup timed out"
			}
			kupReplaceItem(v, items[0], "unreadable")
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return body
	}
	return b
}

// kupReplaceItem puts with in the place of item in v (any shape).
func kupReplaceItem(v any, item map[string]any, with any) bool {
	same := func(x any) bool {
		m, ok := x.(map[string]any)
		return ok && len(m) > 0 && fmt.Sprintf("%p", m) == fmt.Sprintf("%p", item)
	}
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if same(x[k]) {
				x[k] = with
				return true
			}
			if kupReplaceItem(x[k], item, with) {
				return true
			}
		}
	case []any:
		for i := range x {
			if same(x[i]) {
				x[i] = with
				return true
			}
			if kupReplaceItem(x[i], item, with) {
				return true
			}
		}
	}
	return false
}
