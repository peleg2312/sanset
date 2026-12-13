package api

// The ESXi log step of the VM diagnosis (docs/events.md): from syslog, per
// device of the VM and path of its host, how often the array answered QUEUE
// FULL, paths died, the device went APD/PDL, or commands failed. Only when
// events are on and the host logged something about the VM's devices.

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/topology"
)

// Limits on the log step. QUEUE FULL is the array refusing commands: a few
// in an hour already throttle the host's queue for that device (ESXi halves
// it with adaptive queuing); ten or more is a cause.
const (
	qfWarn, qfBad       = 1, 10
	senseWarn, senseBad = 5, 50
)

// logHop builds the step, or false when there is nothing to show.
func (s *Server) logHop(d *topology.VMDetail, now time.Time) (DiagHop, bool) {
	if s.Events == nil || d.Host == "" {
		return DiagHop{}, false
	}
	set, err := s.eventSet(24 * time.Hour)
	if err != nil {
		return DiagHop{}, false
	}
	devs := map[string]bool{}
	if d.DatastoreNAA != "" {
		devs[strings.ToLower(d.DatastoreNAA)] = true
	}
	for _, n := range d.RDMs {
		devs[strings.ToLower(n)] = true
	}
	var mine []events.Event
	hostEv := set.Pick(events.Filter{Host: d.Host, Src: events.SrcESXi})
	hx := newEsxLogHost(hostEv, now.Add(-time.Hour)) // aborts, heartbeat and reservations (diagnose_esxlog.go)
	dsNames := vmDatastoreNames(d)
	for _, e := range hostEv {
		if e = hx.prep(e); !esxLogMine(e, dsNames) {
			continue
		}
		// Path events often name no device: they count for every device on the host.
		if e.NAA == "" || devs[e.NAA] {
			mine = append(mine, e)
		}
	}
	if len(mine) == 0 {
		return DiagHop{}, false
	}
	hour := now.Add(-time.Hour)
	// One item per device (its paths together: QUEUE FULL counts for the
	// device, whichever path it came back on); path events that name no
	// device, per path; lost volumes, per datastore.
	type acc struct {
		name, sub                                    string
		paths                                        []string
		naa                                          string
		qfH, qfD, deadH, deadD, lost, senseH, senseD float64
		code                                         string
		x                                            esxLogAcc
		first                                        map[string]time.Time // per check: when the current run of lines began
		oldest                                       map[string]time.Time // per check: the oldest line of the last 24 hours
	}
	idx := map[string]*acc{}
	var order []*acc
	for _, e := range mine { // newest first
		key, name := "d|"+e.NAA, "device "+shortNAA(e.NAA)
		switch {
		case e.NAA == "" && e.Datastore != "":
			key, name = "s|"+e.Datastore, "datastore "+e.Datastore
		case e.NAA == "":
			key, name = "p|"+e.Path, "path "+e.Path
		}
		a := idx[key]
		if a == nil {
			a = &acc{name: name, naa: e.NAA}
			idx[key] = a
			order = append(order, a)
		}
		if e.Path != "" && e.NAA != "" && !slices.Contains(a.paths, e.Path) {
			a.paths = append(a.paths, e.Path)
		}
		recent := e.Time.After(hour)
		if a.first == nil {
			a.first = map[string]time.Time{}
		}
		if a.oldest == nil {
			a.oldest = map[string]time.Time{}
		}
		// The run of lines going on now: back from the newest while lines
		// come at most logRunGap apart. A line hours before (a warning in
		// the morning) is not when the trouble began.
		if k := firstKey(e.Kind); k != "" {
			if a.first[k].IsZero() || e.Time.Before(a.first[k]) && a.first[k].Sub(e.Time) <= logRunGap && a.oldest[k].Equal(a.first[k]) {
				a.first[k] = e.Time
			}
			if a.oldest[k].IsZero() || e.Time.Before(a.oldest[k]) {
				a.oldest[k] = e.Time
			}
		}
		switch e.Kind {
		case events.KQueueFull:
			a.qfD++
			if recent {
				a.qfH++
			}
		case events.KPathDead, events.KRedundancy:
			a.deadD++
			if recent {
				a.deadH++
			}
		case events.KAPD, events.KPDL, events.KLostAccess:
			a.lost++
		case events.KSense:
			a.senseD++
			if recent {
				a.senseH++
			}
			if a.code == "" {
				a.code = e.Code
			}
		case events.KAbort, events.KThinProv, events.KVMFSHB, events.KResvConflict:
			a.x.add(e, recent)
		}
	}
	var items []DiagItem
	for _, a := range order {
		qf := limitCheck("QUEUE FULL from the array (last hour)", "count", &a.qfH, &a.qfD, qfWarn, qfBad)
		dead := limitCheck("Paths dead or lost (last hour)", "count", &a.deadH, &a.deadD, 1, 1)
		if dead.State == "ok" && a.deadD > 0 {
			dead.State, dead.Note = "warn", fmt.Sprintf("%.0f in the last 24 hours", a.deadD)
		}
		apd := limitCheck("All paths down, device lost or volume lost (24 h)", "count", &a.lost, &a.lost, 1, 1)
		sense := limitCheck("Other failed commands (last hour)", "count", &a.senseH, &a.senseD, senseWarn, senseBad)
		if a.code != "" {
			sense.Note = "last: " + a.code
		}
		sub := "on " + d.Host
		if len(a.paths) > 0 {
			sort.Strings(a.paths)
			sub = "on " + d.Host + ", " + plural2(len(a.paths), "path", "paths") + " " + strings.Join(a.paths, ", ")
		}
		q := url.Values{"host": {d.Host}}
		if a.naa != "" {
			q.Set("naa", a.naa)
		}
		it := DiagItem{Name: a.name, Sub: sub, Link: "/events?" + q.Encode(), Checks: []Check{qf, dead, apd, sense}}
		shared := 0
		if a.x.resvD > 0 {
			shared = s.rdmShared(d, a.naa)
		}
		it.Checks = append(it.Checks, a.x.checks(hx.abortWhere(), shared)...)
		for i := range it.Checks { // when it began: "first at 19:05" (the verdict says it)
			c := &it.Checks[i]
			if t := a.first[firstLabel(c.Label)]; !t.IsZero() && (c.State == "bad" || c.State == "warn") {
				c.Note = strings.TrimPrefix(c.Note+"; first at "+t.Local().Format("15:04"), "; ")
				if o := a.oldest[firstLabel(c.Label)]; !o.IsZero() && t.Sub(o) > logRunGap {
					c.Note += "; a few earlier lines from " + o.Local().Format("15:04")
				}
			}
		}
		it.Status = worst(it.Checks)
		items = append(items, it)
		if len(items) == 8 {
			break
		}
	}
	return DiagHop{Key: "log", Layer: "ESXi log (syslog)", Items: items}, true
}

func shortNAA(n string) string {
	if len(n) > 12 {
		return n[:4] + "…" + n[len(n)-6:]
	}
	return n
}

// logVerdict is the log step's causes, tried after the array and fabric
// ones and before "the host or the guest" (diagVerdict).
func logVerdict(find func(k, label string, states ...string) (*DiagItem, *Check), slow bool, set func(key, code, title, detail string, next ...string)) {
	if !slow {
		return
	}
	if it, c := find("host-mp", "Masking", "bad"); it != nil {
		set("host-mp", "lun-masking", "The array stopped presenting "+it.Name+" to one of the host's HBAs (LUN masking)",
			"The HBA is zoned and logged in, but the LUN map or masking view no longer includes it: "+c.Note+". Every path through that HBA is dead and the device runs on the other HBA alone.",
			"Add the HBA's WWPN back to the initiator group (NetApp: lun igroup add; PowerMax: Unisphere, Hosts, the host, add initiator), then rescan the host's adapters in vCenter.",
			"Check every path of the device is active again (host page, Paths).")
	}
	if it, c := find("log", "All paths down", "bad"); it != nil {
		set("log", "path-dead-events", fmt.Sprintf("The host lost its %s: all paths down or device lost", it.Name),
			fmt.Sprintf("The host logged %s APD, PDL or lost-access events for it in 24 hours (%s): I/O to it stalls until a path comes back.", num(c.Now), strings.TrimPrefix(it.Sub, "on ")),
			"Check the device is still mapped and masked to the host (Unisphere, LUN page).",
			"Check every switch port on the host's paths (Fabric page) and the host's HBA link state.")
	}
	if it, c := find("log", "Paths dead", "bad"); it != nil {
		set("log", "path-dead-events", fmt.Sprintf("Paths are dying under this VM: %s in the last hour%s", num(c.Now), firstAt(c)),
			fmt.Sprintf("The host logged paths to %s going dead (%s). Each time, I/O waits for the timeout and fails over; the remaining paths carry all the load.", it.Name, it.Sub),
			"Open the host page: which HBA and which switch port the dead path uses.",
			"Check that port for link failures, CRC errors and a port-monitor trip (Events page, Fabric page).")
	}
	if it, c := find("log", "QUEUE FULL", "bad"); it != nil {
		set("log", "host-queue-full", fmt.Sprintf("The array answers QUEUE FULL for %s: %s in the last hour%s", it.Name, num(c.Now), firstAt(c)),
			fmt.Sprintf("The host logged %s TASK SET FULL or BUSY answers (D:0x28, D:0x8) %s, %s in 24 hours. The array port's queue is full, so ESXi throttles the device's queue and I/O waits in the host, while the array's own response time looks normal.", num(c.Now), it.Sub, num(c.Peak)),
			"Find who bursts on that array port: Hosts and VMs list, filter on the host, sort by IOPS max (the worst 20 s); limit or move that VM.",
			"If several hosts share the port, have them back off together: adaptive queue depth (Disk.QFullSampleSize, Disk.QFullThreshold) in vCenter host advanced settings, as the array vendor advises.")
	}
	esxLogVerdict(find, slow, set) // aborts, thin pool, VMFS heartbeat, reservations (diagnose_esxlog.go)
}

func plural2(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// logRunGap: lines further apart than this are not one run (when it began).
const logRunGap = 2 * time.Hour

// firstKey groups log kinds by the check they count in, for "first at".
func firstKey(k string) string {
	switch k {
	case events.KQueueFull:
		return "qf"
	case events.KPathDead, events.KRedundancy:
		return "dead"
	case events.KAPD, events.KPDL, events.KLostAccess:
		return "lost"
	case events.KAbort:
		return "abort"
	case events.KThinProv:
		return "thin"
	case events.KVMFSHB:
		return "hb"
	case events.KResvConflict:
		return "resv"
	}
	return ""
}

// firstLabel: the firstKey of a log check's label.
func firstLabel(l string) string {
	for _, x := range [][2]string{{"QUEUE FULL", "qf"}, {"Paths dead", "dead"}, {"All paths down", "lost"}, {"Commands aborted", "abort"},
		{"Array thin pool", "thin"}, {"VMFS heartbeat", "hb"}, {"Reservation conflicts", "resv"}} {
		if strings.HasPrefix(l, x[0]) {
			return x[1]
		}
	}
	return ""
}

// firstAt: " (since 19:05)" from a log check's note, "" without one.
func firstAt(c *Check) string {
	if c == nil {
		return ""
	}
	if _, t, ok := strings.Cut(c.Note, "first at "); ok && len(t) >= 5 {
		return " since " + t[:5]
	}
	return ""
}
