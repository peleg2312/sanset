// Package events reads the syslog event stream SANset keeps in VictoriaLogs
// (docs/events.md): ESXi vmkernel and vobd, MDS, UCS fabric interconnects and
// PowerFlex push syslog to it, so reading it puts no load on any source.
//
// This file turns one log line into a storage event: SCSI sense and QUEUE
// FULL per device, host and path, dead paths, APD and PDL, lost access to a
// datastore, and on the fabric port-monitor trips, link failures, credit
// loss, FPIN and zone changes. Lines that are none of these are left to the
// pattern miner (drain.go).
package events

import (
	"regexp"
	"strings"
	"time"
)

// Line is one log line as stored (or, from a stats query, one template with
// its count: Hits > 0, Msg has numbers collapsed, Sample holds a raw line).
type Line struct {
	Time   time.Time
	Host   string // syslog hostname
	App    string // syslog app_name (vmkernel, vobd, ...)
	Src    string // sanset_src field set by the listener, or "" (see Classify)
	Msg    string
	Hits   int    `json:",omitempty"`
	Sample string `json:",omitempty"`
}

// Source types.
const (
	SrcESXi      = "esxi"
	SrcMDS       = "mds"
	SrcUCS       = "ucs"
	SrcPowerFlex = "powerflex"
	SrcOther     = "other"
)

// Event kinds. ESXi first, then fabric.
const (
	KQueueFull   = "queue-full"   // D:0x28 TASK SET FULL or QUEUE FULL from the array
	KSense       = "scsi-sense"   // other failed commands with a sense code or host status
	KPathDead    = "path-dead"    // a path went dead
	KRedundancy  = "path-lost"    // path redundancy degraded or lost
	KAPD         = "apd"          // All Paths Down
	KPDL         = "pdl"          // Permanent Device Loss
	KLostAccess  = "lost-access"  // lost access to a VMFS volume
	KPMON        = "pmon"         // MDS port-monitor threshold or portguard action
	KLinkFail    = "link-failure" // port down on a link failure, loss of signal or sync
	KCreditLoss  = "credit-loss"  // B2B credit loss or its recovery
	KFPIN        = "fpin"         // Fabric Performance Impact Notification
	KZoneChange  = "zone-change"  // zoneset activated or zone database changed
	KPortDown    = "port-down"    // other interface down (admin down, error disabled)
	KSDCDisconn  = "sdc-disconnect"
	KFIPortError = "fi-port"
	// ESXi, added for the host-side causes (internal/api/diagnose_esxlog.go).
	KAbort        = "scsi-abort"           // H:0x5 abort, H:0x8 reset, "state in doubt", "Power-on Reset", cancelled from device layer
	KThinProv     = "thinprov"             // thin pool soft threshold (sense 0x6 0x38 0x7, thinprov.atquota) or out of space (0x7 0x27 0x7)
	KVMFSHB       = "vmfs-heartbeat"       // VMFS heartbeat timed out, ATS miscompare (sense 0xe 0x1d 0x0), access restored
	KResvConflict = "reservation-conflict" // D:0x18 RESERVATION CONFLICT
)

// Kinds lists every event kind in display order, with a short label.
var Kinds = []struct{ Kind, Label, Src string }{
	{KQueueFull, "QUEUE FULL", SrcESXi},
	{KSense, "SCSI errors", SrcESXi},
	{KPathDead, "Path dead", SrcESXi},
	{KRedundancy, "Redundancy lost", SrcESXi},
	{KAPD, "All paths down", SrcESXi},
	{KPDL, "Device lost (PDL)", SrcESXi},
	{KLostAccess, "Lost access to volume", SrcESXi},
	{KPMON, "Port-monitor trip", SrcMDS},
	{KLinkFail, "Link failure", SrcMDS},
	{KCreditLoss, "Credit loss", SrcMDS},
	{KFPIN, "FPIN", SrcMDS},
	{KZoneChange, "Zone change", SrcMDS},
	{KPortDown, "Port down", SrcMDS},
	{KFIPortError, "FI port event", SrcUCS},
	{KSDCDisconn, "SDC disconnect", SrcPowerFlex},
	{KAbort, "SCSI aborts and resets", SrcESXi},
	{KThinProv, "Thin pool space", SrcESXi},
	{KVMFSHB, "VMFS heartbeat", SrcESXi},
	{KResvConflict, "Reservation conflict", SrcESXi},
}

// KindLabel is the short label of a kind.
func KindLabel(k string) string {
	for _, x := range Kinds {
		if x.Kind == k {
			return x.Label
		}
	}
	return k
}

// Event is one storage event parsed from a line.
type Event struct {
	Time      time.Time
	Src       string
	Host      string // ESXi host or switch / FI hostname, as logged
	Kind      string
	NAA       string `json:",omitempty"` // device, lower case naa.…
	Path      string `json:",omitempty"` // vmhba2:C0:T1:L5
	HBA       string `json:",omitempty"` // vmhba2
	Port      string `json:",omitempty"` // switch or FI port, fc1/5
	Datastore string `json:",omitempty"`
	Code      string `json:",omitempty"` // H:0x0 D:0x28 P:0x0, sense 0x6 0x29 0x0, or the NX-OS mnemonic
	Line      string // the line as logged
}

var (
	reNAA      = regexp.MustCompile(`(?i)\b(naa\.[0-9a-f]{16,32}|eui\.[0-9a-f]{16,32}|t10\.[0-9A-Za-z_]+)`)
	rePath     = regexp.MustCompile(`\b(vmhba\d+):C\d+:T\d+:L\d+\b`)
	reStatus   = regexp.MustCompile(`H:(0x[0-9a-f]+) D:(0x[0-9a-f]+) P:(0x[0-9a-f]+)`)
	reSense    = regexp.MustCompile(`(?i)valid sense data: (0x[0-9a-f]+ 0x[0-9a-f]+ 0x[0-9a-f]+)`)
	reIface    = regexp.MustCompile(`(?i)\b(?:interface |port=|port )((?:fc|vfc|san-port-channel|port-channel|eth|ethernet)\s?\d+(?:/\d+)*)`)
	reMnemonic = regexp.MustCompile(`%([A-Z0-9_]+)-(?:[A-Z0-9_]+-)?(\d)-([A-Z0-9_]+)`)
	reVolume   = regexp.MustCompile(`(?i)lost access to volume \S+ \(([^)]+)\)`)
	reFIPort   = regexp.MustCompile(`(?i)\b(?:fc|eth)\s?\d+/\d+(?:/\d+)?\b`)
)

// Classify says which kind of system sent a line: the listener's sanset_src
// field when set, else the app name, else the message shape.
func Classify(l Line) string {
	if l.Src != "" {
		return l.Src
	}
	app := strings.ToLower(l.App)
	switch {
	case app == "vmkernel" || app == "vobd" || app == "hostd" || app == "vmkwarning" || app == "vpxa" || app == "fdm":
		return SrcESXi
	case strings.Contains(app, "mdm") || strings.Contains(app, "sds") || strings.Contains(app, "scini") || strings.Contains(app, "powerflex") || strings.Contains(app, "scaleio"):
		return SrcPowerFlex
	case strings.Contains(app, "ucsm") || strings.Contains(app, "svc_sam"):
		return SrcUCS
	}
	m := l.Msg
	if l.Sample != "" {
		m = l.Sample // Msg has its numbers collapsed
	}
	switch {
	case strings.Contains(m, "%UCSM") || strings.Contains(m, "[F0"):
		return SrcUCS
	case reMnemonic.MatchString(m):
		return SrcMDS
	case strings.Contains(m, "NMP:") || strings.Contains(m, "ScsiDevice") || strings.Contains(m, "[esx.problem") || strings.Contains(m, "[vob."):
		return SrcESXi
	case strings.Contains(m, "SDC") || strings.Contains(m, "MDM"):
		return SrcPowerFlex
	}
	return SrcOther
}

// Parse turns a line into a storage event, or false.
func Parse(l Line) (Event, bool) {
	src := Classify(l)
	e := Event{Time: l.Time, Src: src, Host: l.Host, Line: l.Msg}
	m := l.Msg
	low := strings.ToLower(m)
	if n := reNAA.FindString(m); n != "" {
		e.NAA = strings.ToLower(n)
		if strings.HasPrefix(e.NAA, "t10.") {
			e.NAA = n
		}
	}
	if p := rePath.FindStringSubmatch(m); p != nil {
		e.Path, e.HBA = p[0], p[1]
	}
	switch src {
	case SrcESXi:
		if Noise.MatchString(m) {
			return e, false
		}
		st := reStatus.FindStringSubmatch(m)
		sn := ""
		if s := reSense.FindStringSubmatch(m); s != nil {
			sn = s[1]
		}
		xk, xc := esxiExtraKind(low, st, strings.ToLower(sn))
		switch {
		case st != nil && (st[2] == "0x28" || st[2] == "0x8") || strings.Contains(m, "QUEUE FULL") || strings.Contains(m, "TASK SET FULL"):
			// 0x28 TASK SET FULL; 0x8 BUSY is the same back-pressure.
			e.Kind = KQueueFull
		case strings.Contains(low, "permanently inaccessible") || strings.Contains(low, "permanent device loss") || strings.Contains(m, "state.permanentloss"):
			e.Kind = KPDL
		case strings.Contains(low, "all paths down") || strings.Contains(m, ".apd.") || strings.Contains(m, " APD "):
			e.Kind = KAPD
		case strings.Contains(low, "lost access to volume"):
			e.Kind = KLostAccess
			if v := reVolume.FindStringSubmatch(m); v != nil {
				e.Datastore = v[1]
			}
		case strings.Contains(low, "redundancy") && (strings.Contains(low, "degraded") || strings.Contains(low, "lost")):
			e.Kind = KRedundancy
		case e.Path != "" && (strings.Contains(low, "to dead") || strings.Contains(low, "state dead") || strings.Contains(low, "pathstate.dead") || strings.Contains(low, "marked as dead") || strings.Contains(low, "is down")):
			e.Kind = KPathDead
		case xk != "":
			e.Kind, e.Code = xk, xc
			if xk == KVMFSHB {
				if v := reHBVol.FindStringSubmatch(m); v != nil {
					e.Datastore = v[1] + v[2] + v[3] + v[4]
				}
			}
		case st != nil && (st[1] != "0x0" || st[2] != "0x0") || reSense.MatchString(m):
			e.Kind = KSense
		default:
			return e, false
		}
		if st != nil {
			if e.Code != "" { // a kind's own words first (thin out of space, ATS miscompare)
				e.Code += " "
			}
			e.Code += "H:" + st[1] + " D:" + st[2] + " P:" + st[3]
		}
		if s := reSense.FindStringSubmatch(m); s != nil && !strings.HasPrefix(s[1], "0x0 0x0 0x0") {
			if e.Code != "" {
				e.Code += " "
			}
			e.Code += "sense " + s[1]
		}
		return e, true
	case SrcMDS, SrcUCS:
		mn := reMnemonic.FindStringSubmatch(m)
		if mn != nil {
			e.Code = mn[1] + "-" + mn[2] + "-" + mn[3]
		}
		if p := reIface.FindStringSubmatch(m); p != nil {
			e.Port = strings.ToLower(strings.ReplaceAll(p[1], " ", ""))
		}
		fac := ""
		if mn != nil {
			fac = mn[1]
		}
		switch {
		case strings.HasPrefix(fac, "PMON") || strings.Contains(low, "port monitor") || strings.Contains(low, "portguard"):
			e.Kind = KPMON
		case strings.Contains(m, "FPIN") || strings.Contains(low, "congestion notification") || strings.Contains(low, "peer congestion"):
			e.Kind = KFPIN
		case strings.Contains(low, "credit loss") || strings.Contains(m, "CREDIT_LOSS") || strings.Contains(low, "b2b credit"):
			e.Kind = KCreditLoss
		case strings.HasPrefix(fac, "ZONE") && (strings.Contains(low, "activat") || strings.Contains(low, "commit") || strings.Contains(low, "change")):
			e.Kind = KZoneChange
		case strings.Contains(m, "LINK_FAILURE") || strings.Contains(low, "link failure") || strings.Contains(low, "loss of sync") || strings.Contains(low, "loss of signal") || strings.Contains(m, "NOS_RCVD") || strings.Contains(low, "not operational"):
			e.Kind = KLinkFail
		case src == SrcMDS && (strings.Contains(m, "IF_DOWN") || strings.Contains(m, "IF_ERRDIS")):
			e.Kind = KPortDown
		case src == SrcUCS && (strings.Contains(low, " down") || strings.Contains(low, "fail")):
			e.Kind = KFIPortError
		default:
			return e, false
		}
		if src == SrcUCS {
			if e.Kind == KPortDown {
				e.Kind = KFIPortError
			}
			if e.Port == "" {
				e.Port = strings.ToLower(strings.ReplaceAll(reFIPort.FindString(m), " ", ""))
			}
		}
		return e, true
	case SrcPowerFlex:
		if strings.Contains(low, "disconnect") && (strings.Contains(m, "SDC") || strings.Contains(low, "sdc")) {
			e.Kind = KSDCDisconn
			return e, true
		}
	}
	return e, false
}

// ShortHost is a host name without its domain, lower case: syslog may carry
// "esx-r07-15" while the topology knows "esx-r07-15.corp.local".
func ShortHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if i := strings.IndexByte(h, '.'); i > 0 && !isIP(h) {
		h = h[:i]
	}
	return h
}

func isIP(h string) bool {
	for _, c := range h {
		if (c < '0' || c > '9') && c != '.' {
			return false
		}
	}
	return true
}
