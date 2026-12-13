package api

// Host-side causes from the ESXi log (docs/diagnosis.md, research
// vmware.md 2, 3, 6, 14; crosslayer.md 1, 7): read from the syslog lines
// SANset already keeps in VictoriaLogs (internal/events esxlog.go), only for
// the VM's own host, devices and datastores.
//
//   - host-scsi-aborts: ESXi aborted or reset commands to the VM's device
//     (H:0x5, H:0x8, "state in doubt", "Power-on Reset"); where they land
//     (one device, one HBA, the whole host) says where to look.
//   - host-thinprov-space: the array's thin pool behind the device is out of
//     space (sense 0x7 0x27 0x7; bad) or past its soft threshold (0x6 0x38
//     0x7, thinprov.atquota; warn only, a risk).
//   - host-vmfs-heartbeat: VMFS heartbeat I/O timed out or miscompared (ATS)
//     on the VM's datastore while no path died at that time ("lost access to
//     volume" with no dead path is the heartbeat, not the paths).
//   - host-reservation-conflict: the array answers RESERVATION CONFLICT
//     (D:0x18), unless the device is a raw device shared by several VMs (a
//     guest cluster reserves it by design).

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/topology"
)

// Limits (research vmware.md): 5 aborts in an hour are never normal;
// heartbeat failures: one is a warning, 3 in a day (one of them in the last
// hour) a cause; 10 reservation conflicts in an hour a cause.
const (
	abortWarn, abortBad = 2, 5
	hbWarn, hbBad       = 1, 3
	resvWarn, resvBad   = 1, 10
	// A heartbeat failure within this of a dead path, APD or PDL on the
	// host belongs to the paths (path-dead-events), not the heartbeat.
	hbPathWindow = 3 * time.Minute
)

// esxLogHost is what the host as a whole logged: when paths died, and
// which devices and HBAs saw aborts in the last hour.
type esxLogHost struct {
	deadAt    []time.Time
	abortDevs map[string]bool
	abortHBAs map[string]bool
}

func newEsxLogHost(evs []events.Event, hour time.Time) *esxLogHost {
	x := &esxLogHost{abortDevs: map[string]bool{}, abortHBAs: map[string]bool{}}
	for _, e := range evs {
		switch e.Kind {
		case events.KPathDead, events.KRedundancy, events.KAPD, events.KPDL:
			x.deadAt = append(x.deadAt, e.Time)
		case events.KAbort:
			if e.Time.After(hour) {
				if e.NAA != "" {
					x.abortDevs[e.NAA] = true
				}
				if e.HBA != "" {
					x.abortHBAs[e.HBA] = true
				}
			}
		}
	}
	return x
}

func (x *esxLogHost) nearDeath(t time.Time) bool {
	return slices.ContainsFunc(x.deadAt, func(d time.Time) bool { return d.Sub(t).Abs() <= hbPathWindow })
}

// prep: "lost access to volume" is the VMFS heartbeat timing out; with no
// path dying at that time it is a heartbeat failure, not a path one.
func (x *esxLogHost) prep(e events.Event) events.Event {
	if e.Kind == events.KLostAccess && !x.nearDeath(e.Time) {
		e.Kind, e.Code = events.KVMFSHB, events.HBTimedOut+" (lost access, paths up)"
	}
	return e
}

// abortWhere says where the aborts land on the host.
func (x *esxLogHost) abortWhere() string {
	hbas := make([]string, 0, len(x.abortHBAs))
	for h := range x.abortHBAs {
		hbas = append(hbas, h)
	}
	sort.Strings(hbas)
	n := len(x.abortDevs)
	switch {
	case n <= 1 && len(hbas) == 1:
		return "only this device on the host, through " + hbas[0]
	case n <= 1 && len(hbas) > 1:
		return "only this device on the host, through " + strings.Join(hbas, " and ")
	case n <= 1:
		return "only this device on the host"
	case len(hbas) == 1:
		return fmt.Sprintf("%d devices of the host, all through %s", n, hbas[0])
	case len(hbas) > 1:
		return fmt.Sprintf("%d devices of the host, through %s", n, strings.Join(hbas, " and "))
	}
	return fmt.Sprintf("%d devices of the host", n)
}

// esxLogMine: a heartbeat line that names no device counts only for the
// VM's own datastores (a line naming only the volume's UUID cannot be placed).
func esxLogMine(e events.Event, ds map[string]bool) bool {
	if e.Kind != events.KVMFSHB || e.NAA != "" {
		return true
	}
	return e.Datastore != "" && ds[strings.ToLower(e.Datastore)]
}

// vmDatastoreNames: the VM's datastores, lower case.
func vmDatastoreNames(d *topology.VMDetail) map[string]bool {
	out := map[string]bool{}
	if d.Datastore != "" {
		out[strings.ToLower(d.Datastore)] = true
	}
	for _, ds := range d.Datastores {
		out[strings.ToLower(ds.Name)] = true
	}
	return out
}

// esxLogAcc: the host-side counts of one item of the log step.
type esxLogAcc struct {
	abortH, abortD     float64
	thinSoft, thinFull float64
	hbMin              map[time.Time]bool // minutes with a heartbeat failure (one episode logs several lines)
	hbHour, hbMis      int
	resvH, resvD       float64
}

func (x *esxLogAcc) add(e events.Event, recent bool) {
	switch e.Kind {
	case events.KAbort:
		x.abortD++
		if recent {
			x.abortH++
		}
	case events.KThinProv:
		if strings.HasPrefix(e.Code, events.ThinFull) {
			x.thinFull++
		} else {
			x.thinSoft++
		}
	case events.KVMFSHB:
		if strings.HasPrefix(e.Code, events.HBRecovered) {
			return
		}
		if x.hbMin == nil {
			x.hbMin = map[time.Time]bool{}
		}
		m := e.Time.Truncate(time.Minute)
		if !x.hbMin[m] && recent {
			x.hbHour++
		}
		x.hbMin[m] = true
		if strings.HasPrefix(e.Code, events.HBMiscompare) {
			x.hbMis++
		}
	case events.KResvConflict:
		x.resvD++
		if recent {
			x.resvH++
		}
	}
}

// checks are the item's host-side checks, only for what was logged.
// sharedRDM: the VMs that map the device as a raw device (0 when not one).
func (x *esxLogAcc) checks(where string, sharedRDM int) []Check {
	var out []Check
	if x.abortD > 0 {
		h, d := x.abortH, x.abortD
		c := limitCheck("Commands aborted or reset (last hour)", "count", &h, &d, abortWarn, abortBad)
		c.Note = where
		out = append(out, c)
	}
	if x.thinFull > 0 {
		n := x.thinFull
		c := Check{Label: "Array thin pool out of space (24 h)", Unit: "count", Now: &n, Peak: &n, Warn: 1, Bad: 1, State: "bad",
			Note: "writes needing new space fail (sense 0x7 0x27 0x7)"}
		out = append(out, c)
	} else if x.thinSoft > 0 {
		n := x.thinSoft
		out = append(out, Check{Label: "Array thin pool past its soft threshold (24 h)", Unit: "count", Now: &n, Peak: &n, Warn: 1, State: "warn",
			Note: "the pool behind this device is filling up (sense 0x6 0x38 0x7): writes stop when it is full"})
	}
	if n := float64(len(x.hbMin)); n > 0 {
		c := limitCheck("VMFS heartbeat failures, paths up (24 h)", "count", &n, &n, hbWarn, hbBad)
		c.Note = fmt.Sprintf("%d in the last hour", x.hbHour)
		if x.hbMis > 0 {
			c.Note += fmt.Sprintf(", %d ATS miscompare%s", x.hbMis, plural(x.hbMis))
		}
		if c.State == "bad" && x.hbHour == 0 {
			c.State = "warn" // a risk: not happening now
		}
		out = append(out, c)
	}
	if x.resvD > 0 {
		h, d := x.resvH, x.resvD
		c := limitCheck("Reservation conflicts (last hour)", "count", &h, &d, resvWarn, resvBad)
		if sharedRDM >= 2 {
			c.State = "ok"
			c.Note = fmt.Sprintf("a raw device shared by %d VMs (a guest cluster): their own reservations, expected", sharedRDM)
		}
		out = append(out, c)
	}
	return out
}

// rdmShared: how many VMs map naa as a raw device, when it is one of the
// VM's RDMs (a cheap lookup, only for a device with conflicts).
func (s *Server) rdmShared(d *topology.VMDetail, naa string) int {
	if naa == "" || !slices.ContainsFunc(d.RDMs, func(r string) bool { return strings.EqualFold(r, naa) }) || s.Snaps == nil {
		return 0
	}
	t, err := s.Snaps.Get()
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m, err := t.LUNRDMVMCounts(ctx, []string{naa})
	if err != nil {
		return 0
	}
	return m[strings.ToLower(naa)]
}

// esxLogVerdict is the host-side log causes, after QUEUE FULL and dead paths
// (logVerdict). The device is named in full, with its datastore and array,
// by refineLog (diagnose_hostfab_refine.go), which knows the VM's paths.
func esxLogVerdict(find func(k, label string, states ...string) (*DiagItem, *Check), slow bool, set func(key, code, title, detail string, next ...string)) {
	if !slow {
		return
	}
	on := func(it *DiagItem) string { return strings.TrimPrefix(it.Sub, "on ") }
	if it, c := find("log", "Array thin pool", "bad"); it != nil {
		set("log", "host-thinprov-space", fmt.Sprintf("The array's thin pool behind %s is out of space%s", it.Name, firstAt(c)),
			fmt.Sprintf("ESXi logged %s writes to it refused for lack of space (sense 0x7 0x27 0x7, space allocation failed) in 24 hours (%s). Writes that need new space fail and are retried, so the VM freezes on writes; every VM on that pool is at risk.", num(c.Now), on(it)),
			"Free or add space in the array's pool behind this LUN: expire old snapshots, reclaim with UNMAP, or grow the pool.",
			"Do not delete files on the datastore without a backup; retry snapshot consolidations once there is space.")
	}
	if it, c := find("log", "Reservation conflicts", "bad"); it != nil {
		set("log", "host-reservation-conflict", fmt.Sprintf("%s answers reservation conflicts: %s in the last hour%s", upperFirst(it.Name), num(c.Now), firstAt(c)),
			fmt.Sprintf("The array refused %s commands with RESERVATION CONFLICT (D:0x18) %s, %s in 24 hours: another host holds a SCSI reservation on the device, so this host retries until it is released and the VM hangs meanwhile.", num(c.Now), it.Sub, num(c.Peak)),
			"Find the host that holds the reservation: among the other hosts that see this device (LUN page), the holder is the one that logs no conflicts; a host added lately, or one without ATS, is the usual one.",
			"On that host, check in vCenter that hardware-accelerated locking is on (host > Configure > Advanced System Settings: VMFS3.HardwareAcceleratedLocking = 1) and its multipathing matches the cluster; a host without ATS falls back to SCSI reservations.")
	}
	if it, c := find("log", "VMFS heartbeat", "bad"); it != nil {
		set("log", "host-vmfs-heartbeat", fmt.Sprintf("The host keeps losing the VMFS heartbeat on %s: %s times in 24 hours%s", it.Name, num(c.Now), firstAt(c)),
			fmt.Sprintf("ESXi's heartbeat I/O to the datastore timed out or miscompared (ATS) %s times %s (%s), while no path died: the host drops the datastore and gets it back, and the VM freezes for seconds each time.", num(c.Now), it.Sub, c.Note),
			"Open a case with the array vendor for this LUN (array serial and device) about ATS heartbeat miscompares: array code level and its VAAI ATS support.",
			"VMFS5 only, and only where the vendor approves: VMFS3.UseATSForHBOnVMFS5 = 0 on every host that shares the datastore (vCenter, host advanced settings). On VMFS6 the ATS heartbeat cannot be turned off: if it goes on, Storage vMotion the VMs to another datastore.")
	}
	if it, c := find("log", "Commands aborted", "bad"); it != nil {
		var next []string
		switch {
		case strings.HasPrefix(c.Note, "only this device on the host, through ") && !strings.Contains(c.Note, " and "):
			// one LUN, one HBA: that lane of the path
			next = []string{
				"Only this LUN and only one HBA time out: check that HBA's path to it, its switch port and the array port on that path (errors, TxWait, light).",
				"If that path is clean, open a case with the array team for this LUN, with its naa and array serial.",
			}
		case strings.HasPrefix(c.Note, "only this device on the host, through "):
			next = []string{
				"Open a case with the array team for this LUN (its naa and array serial): only it times out, through every HBA, so it is the LUN or the array behind it, not the host.",
				"Read its latency on the array at those times (LUN page) and the array's events for the device.",
			}
		case strings.HasPrefix(c.Note, "only"):
			next = []string{
				"Open a case with the array team for this LUN (its naa and array serial): no other LUN of the host times out, so it is most likely the LUN or the array behind it (the log lines name no HBA, so check its paths too).",
				"Read its latency on the array at those times (LUN page) and the array's events for the device.",
			}
		case strings.Contains(c.Note, "all through"):
			next = []string{
				"Every device times out through one HBA: check that HBA's driver and firmware against the compatibility guide and its switch port for errors.",
				"Until fixed, set its paths to standby in vCenter if the other fabric has room.",
			}
		default:
			next = []string{
				"Every HBA of the host aborts on several devices: look at the host itself (driver, firmware) and at what its LUNs share on the array.",
				"Compare with another host of the cluster on the same LUNs.",
			}
		}
		set("log", "host-scsi-aborts", fmt.Sprintf("ESXi aborts commands to %s: %s in the last hour%s", it.Name, num(c.Now), firstAt(c)),
			fmt.Sprintf("The host gave up on %s commands to it in the last hour after their timeout and aborted or reset them (H:0x5 abort, H:0x8 reset), %s in 24 hours, on %s. Each one waited for its timeout, so the guest freezes for seconds while 5-minute averages look moderate.", num(c.Now), num(c.Peak), strings.SplitN(c.Note, "; first at", 2)[0]),
			next...)
	}
}
