package events

// ESXi host-side events behind the causes host-scsi-aborts,
// host-thinprov-space, host-vmfs-heartbeat and host-reservation-conflict
// (internal/api/diagnose_esxlog.go): commands aborted or reset, the array's
// thin pool at its soft threshold or out of space, VMFS heartbeat I/O timing
// out or miscomparing, SCSI reservation conflicts. Parse calls
// esxiExtraKind after the dead-path rules and before "other failed
// commands" (KSense).

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// VMFS heartbeat lines name the volume as 'DS': HB at offset, on vol 'DS',
// after the vob id ([esx.problem.vmfs.heartbeat.timedout] <uuid> DS), or
// "access to volume <uuid> (DS)".
var reHBVol = regexp.MustCompile(`'([^']+)': HB at offset|on vol(?:ume)? '([^']+)'|vmfs\.heartbeat\.\w+\]\s+[0-9a-f-]{20,}\s+(\S+)|access to volume \S+ \(([^)]+)\)`)

// esxiExtraKind is the host-side kind of an ESXi line (low: the line in
// lower case), from its SCSI status st (nil when none) and sense triple sn
// ("" when none), with its code words; "" when it is none of them.
func esxiExtraKind(low string, st []string, sn string) (kind, code string) {
	switch {
	case st != nil && st[2] == "0x18" || strings.Contains(low, "reservation conflict"):
		return KResvConflict, ""
	case sn == "0x6 0x38 0x7" || strings.Contains(low, "thinprov.atquota"):
		return KThinProv, ThinSoft
	case sn == "0x7 0x27 0x7" || strings.Contains(low, "space allocation failed") || strings.Contains(low, "thinprov") && strings.Contains(low, "out of space"):
		return KThinProv, ThinFull
	case strings.Contains(low, "thinprov"):
		return KThinProv, ThinSoft
	case sn == "0xe 0x1d 0x0" || strings.Contains(low, "ats miscompare"):
		return KVMFSHB, HBMiscompare
	case strings.Contains(low, "heartbeat.recovered") || strings.Contains(low, "restored access to volume"):
		return KVMFSHB, HBRecovered
	case strings.Contains(low, "heartbeat.timedout") || strings.Contains(low, "waiting for timed out hb"):
		return KVMFSHB, HBTimedOut
	case st != nil && (st[1] == "0x5" || st[1] == "0x8") || strings.Contains(low, "state in doubt") ||
		strings.Contains(low, "power-on reset") || strings.Contains(low, "cancelled from device layer"):
		return KAbort, ""
	}
	return "", ""
}

// Code words of the host-side kinds (Event.Code starts with them).
const (
	ThinSoft     = "thin soft threshold"
	ThinFull     = "thin out of space"
	HBMiscompare = "ATS miscompare"
	HBTimedOut   = "heartbeat timed out"
	HBRecovered  = "heartbeat recovered"
)

// SamplePlant is a host-side problem planted on one host's first device
// (demo cases, sansim faults): one of KAbort, KThinProv, KVMFSHB,
// KResvConflict. Datastore is the VMFS volume a heartbeat plant names.
type SamplePlant struct {
	Kind      string
	Host      SampleHost
	Datastore string
}

// samplePlants adds the planted lines (relative to now) through add.
func samplePlants(ps []SamplePlant, now time.Time, add func(t time.Time, host, app, msg string)) {
	for i, p := range ps {
		h := p.Host
		naa := fmt.Sprintf("naa.60000970000197900123533030%06x", 0xe00+i)
		if len(h.Devices) > 0 {
			naa = h.Devices[0]
		}
		hba := "vmhba2"
		if len(h.HBAs) > 0 {
			hba = h.HBAs[0]
		}
		switch p.Kind {
		case KAbort:
			// Aborts on one device through one HBA, every 5 minutes for 3 hours, a reset and "state in doubt" now and then.
			for k := 0; k < 36; k++ {
				t := now.Add(-time.Duration(5*k+2) * time.Minute)
				add(t, h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c2a3c%03x, %d) to dev \"%s\" on path \"%s:C0:T1:L9\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
					k%32, 2097800, k, 2099300, naa, hba))
				if k%6 == 0 {
					add(t.Add(2*time.Second), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)ScsiDeviceIO: 4325: Cmd(0x45d8c2a3d%03x) 0x2a, CmdSN 0x%x from world %d to dev \"%s\" failed H:0x8 D:0x0 P:0x0 Cancelled from device layer. Cmd count Active:4 Queued:12",
						k%32, 2097800, k, 0x9000+k, 2099300, naa))
					add(t.Add(3*time.Second), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)WARNING: NMP: nmp_DeviceRequestFastDeviceProbe:237: NMP device \"%s\" state in doubt; requested fast path state update...", k%32, 2097800, naa))
				}
			}
		case KThinProv:
			// The pool passed its soft threshold yesterday; out of space for the last 2 hours.
			for _, ago := range []time.Duration{20 * time.Hour, 9 * time.Hour} {
				add(now.Add(-ago), h.Name, "vobd", fmt.Sprintf("[esx.problem.scsi.device.thinprov.atquota] Space utilization on thin-provisioned device %s exceeded configured threshold. Affected datastores (if any): Unknown.", naa))
			}
			for k := 0; k < 12; k++ {
				add(now.Add(-time.Duration(10*k+3)*time.Minute), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)ScsiDeviceIO: 4325: Cmd(0x45d8c2a3e%03x) 0x2a, CmdSN 0x%x from world %d to dev \"%s\" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0x7 0x27 0x7.",
					k%32, 2097900, k, 0xa000+k, 2099400, naa))
			}
		case KVMFSHB:
			// The heartbeat times out (ATS miscompare) every 40 minutes for 6 hours; the paths stay up.
			ds := p.Datastore
			for k := 0; k < 9; k++ {
				t := now.Add(-time.Duration(40*k+6) * time.Minute)
				add(t, h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)HBX: 297: ATS Miscompare detected between test and set HB images at offset 3866624 on vol '%s'.", k%32, 2098000, ds))
				add(t.Add(time.Second), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)HBX: 3058: '%s': HB at offset 3866624 - Waiting for timed out HB:", k%32, 2098000, ds))
				add(t.Add(10*time.Second), h.Name, "vobd", fmt.Sprintf("[esx.problem.vmfs.heartbeat.timedout] Lost access to volume 5f1a%04x-7c3e0000-1a2b-001b21aabbcc (%s) due to connectivity issues. Recovery attempt is in progress and outcome will be reported shortly.", i, ds))
				add(t.Add(25*time.Second), h.Name, "vobd", fmt.Sprintf("[esx.problem.vmfs.heartbeat.recovered] Successfully restored access to volume 5f1a%04x-7c3e0000-1a2b-001b21aabbcc (%s) following connectivity issues.", i, ds))
			}
		case KResvConflict:
			// Another host holds a SCSI reservation: conflicts every 4 minutes for 2 hours.
			for k := 0; k < 30; k++ {
				add(now.Add(-time.Duration(4*k+1)*time.Minute), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c2a3f%03x, %d) to dev \"%s\" on path \"%s:C0:T0:L11\" Failed: H:0x0 D:0x18 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
					k%32, 2098100, k, 2099500, naa, hba))
			}
		}
	}
}
