package events

// Sample lines for the browser demo and sansim: eight days of ordinary noise
// from ESXi, MDS, UCS and PowerFlex, and in the last day a few planted
// problems: one host getting QUEUE FULL from one device on two paths, a
// port-monitor trip that error-disables a switch port, a dead path, credit
// loss, a zone change and a burst of aborted commands.

import (
	"context"
	"fmt"
	"hash/fnv"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SampleHost is an ESXi host and some of its devices.
type SampleHost struct {
	Name    string
	Devices []string // naa ids
	HBAs    []string // vmhba2, vmhba3
}

// SampleEstate names the real objects the sample lines talk about.
type SampleEstate struct {
	Hosts     []SampleHost // the first is the QUEUE FULL host, the second gets a dead path
	Switches  []string     // MDS; the first gets the port-monitor trip
	Ports     []string     // ports used on the switches (fc1/1...)
	FIs       []string
	PowerFlex []string
	TripPort  string // port the port monitor error-disables (default Ports[0])

	Plants []SamplePlant // host-side problems on hosts of their own (esxlog.go)
}

// Sample is a Store over generated lines.
type Sample struct {
	E   SampleEstate
	Now func() time.Time // the planted problems are relative to it; nil: time.Now
}

func (s *Sample) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Events implements Store.
func (s *Sample) Events(ctx context.Context, start, end time.Time, limit int) ([]Line, error) {
	var out []Line
	for _, l := range SampleLines(s.E, s.now(), start, end) {
		if MayBeEvent(l.Msg) {
			out = append(out, l)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// Templates implements Store.
func (s *Sample) Templates(ctx context.Context, start, end time.Time, limit int) ([]Line, error) {
	return Aggregate(SampleLines(s.E, s.now(), start, end), limit), nil
}

// MayBeEvent is EventsFilter in Go (for the fake stores).
func MayBeEvent(msg string) bool {
	if Noise.MatchString(msg) {
		return false
	}
	low := strings.ToLower(msg)
	for _, w := range EventsFilter {
		if strings.Contains(low, strings.ToLower(w)) {
			return true
		}
	}
	return false
}

// reStatusWords is the SCSI status words protected from collapse_nums
// (TemplatesQuery does the same in VictoriaLogs).
var (
	reStatusWords = regexp.MustCompile(`\b([HDP]):0x`)
	reProtected   = regexp.MustCompile(`\b([HDP]):sc`)
)

// ProtectStatus turns H:0x5 into H:sc5, which collapse_nums leaves alone.
func ProtectStatus(s string) string { return reStatusWords.ReplaceAllString(s, "$1:sc") }

var reNums = regexp.MustCompile(`\b(0x[0-9a-fA-F]+|[0-9a-fA-F]*[0-9][0-9a-fA-F]*)\b`)

// CollapseNums is VictoriaLogs' collapse_nums: numbers become <N>.
func CollapseNums(s string) string { return reNums.ReplaceAllString(s, "<N>") }

// Aggregate is the Templates query done in Go: group by source, app and
// message with numbers collapsed, most frequent first.
func Aggregate(lines []Line, limit int) []Line {
	type key struct{ src, app, msg string }
	idx := map[key]int{}
	var out []Line
	for _, l := range lines {
		k := key{l.Src, l.App, CollapseNums(ProtectStatus(l.Msg))}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, Line{Src: l.Src, App: l.App, Msg: k.msg, Sample: l.Msg})
		}
		out[i].Hits++
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Hits > out[j].Hits })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func pick(n int, seed string) int {
	if n <= 0 {
		return 0
	}
	h := fnv.New32a()
	h.Write([]byte(seed))
	return int(h.Sum32() % uint32(n))
}

// SampleLines generates the lines between from and to, oldest first.
func SampleLines(e SampleEstate, now, from, to time.Time) []Line {
	now = now.Truncate(time.Minute)
	var out []Line
	add := func(t time.Time, host, app, msg string) {
		if t.Before(from) || t.After(to) || t.After(now) {
			return
		}
		out = append(out, Line{Time: t, Host: host, App: app, Msg: msg})
	}
	start := now.Add(-8 * 24 * time.Hour).Truncate(time.Hour)
	hosts := e.Hosts
	if len(hosts) > 12 {
		hosts = hosts[:12]
	}
	port := func(i int) string {
		if len(e.Ports) == 0 {
			return fmt.Sprintf("fc1/%d", i%48+1)
		}
		return e.Ports[i%len(e.Ports)]
	}
	dev := func(h SampleHost, i int) string {
		if len(h.Devices) == 0 {
			return fmt.Sprintf("naa.60000970000197900123533030%06x", i)
		}
		return h.Devices[i%len(h.Devices)]
	}
	hba := func(h SampleHost, i int) string {
		if len(h.HBAs) == 0 {
			return fmt.Sprintf("vmhba%d", 2+i%2)
		}
		return h.HBAs[i%len(h.HBAs)]
	}
	// Ordinary noise, every hour for eight days.
	for t := start; !t.After(now); t = t.Add(time.Hour) {
		hr := int(t.Unix() / 3600)
		for i, h := range hosts {
			m := t.Add(time.Duration(pick(55, fmt.Sprint(h.Name, hr))) * time.Minute)
			add(m, h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)ScsiDeviceIO: 4325: Cmd(0x45d8c%05x) 0x85, CmdSN 0x%x from world %d to dev \"%s\" failed H:0x0 D:0x2 P:0x0 Valid sense data: 0x5 0x20 0x0.",
				hr%32, 2097000+i, hr%100000, hr%4096, 2099000+i, dev(h, i)))
			add(m.Add(time.Minute), h.Name, "hostd", fmt.Sprintf("info hostd[%d] [Originator@6876 sub=Vimsvc.ha-eventmgr] Event %d : User vpxuser@127.0.0.1 logged in as VMware-client/6.5.0", 2100000+i, 40000+hr%9000))
			if hr%6 == i%6 {
				add(m.Add(2*time.Minute), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)VMFS: 4318: Lock [type 10c00001 offset %d v %d, hb offset 3866624] on volume %08x-%08x freed", hr%32, 2097200+i, 52000000+hr%1000, hr%90, 0x5f1a0000+i, 0x7c3e0000+i))
			}
		}
		for i, sw := range e.Switches {
			m := t.Add(time.Duration(pick(50, fmt.Sprint(sw, hr))) * time.Minute)
			add(m, sw, "", "%AUTHPRIV-6-SYSTEM_MSG: pam_unix(dcos_sshd:session): session opened for user svc-monitor by (uid=0) - dcos_sshd["+fmt.Sprint(20000+hr%9999)+"]")
			if hr%4 == i%4 {
				add(m.Add(3*time.Minute), sw, "", fmt.Sprintf("%%VSHD-5-VSHD_SYSLOG_CONFIG_I: Configured from vty by svc-backup on 10.20.%d.%d@pts/%d", 30+i, 15, hr%3))
			}
		}
		for i, fi := range e.FIs {
			if hr%3 == i%3 {
				add(t.Add(time.Duration(pick(50, fmt.Sprint(fi, hr)))*time.Minute), fi, "svc_sam_dme", fmt.Sprintf(": [INFO][0x%x][sam:dme:MgmtIfSwMgmtOobIfConfig] Mgmt interface keepalive ok (seq %d)", 0xd0000+hr%4096, hr))
			}
		}
		for i, pf := range e.PowerFlex {
			if hr%2 == i%2 {
				add(t.Add(time.Duration(pick(50, fmt.Sprint(pf, hr)))*time.Minute), pf, "mdm", fmt.Sprintf("MDM: SDS sds-%02d: device %d health check passed (latency %d us)", hr%12+1, hr%8, 300+hr%200))
			}
		}
		// Now and then before the last day: an aborted command, a credit loss recovery.
		if hr%11 == 0 && len(hosts) > 2 {
			h := hosts[2+hr%(len(hosts)-2)]
			add(t.Add(17*time.Minute), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c2a3b6c8, %d) to dev \"%s\" on path \"%s:C0:T1:L%d\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
				hr%32, 2097400, 2099140, dev(h, hr), hba(h, hr), hr%16))
		}
	}
	day := now.Add(-24 * time.Hour)
	if len(hosts) > 0 {
		// QUEUE FULL from one device on two paths, every 4 minutes for the last 5 hours.
		h := hosts[0]
		naa := dev(h, 0)
		for k := 0; k < 75; k++ {
			t := now.Add(-time.Duration(4*k+1) * time.Minute)
			add(t, h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c2a3b%03x, %d) to dev \"%s\" on path \"%s:C0:T%d:L5\" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE",
				k%32, 2097654, k, 2099140, naa, hba(h, k), 1+k%2))
			if k%15 == 0 {
				add(t.Add(time.Second), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)WARNING: NMP: nmp_DeviceRequestFastDeviceProbe:237: NMP device \"%s\" state in doubt; requested fast path state update...", k%32, 2097654, naa))
			}
		}
	}
	if len(hosts) > 1 {
		h := hosts[1]
		t := now.Add(-25 * time.Minute)
		p := hba(h, 1) + ":C0:T0:L12"
		add(t, h.Name, "vobd", fmt.Sprintf("[vob.scsi.scsipath.pathstate.dead] scsiPath %s changed state from on to dead", p))
		add(t.Add(time.Second), h.Name, "vobd", fmt.Sprintf("[esx.problem.storage.redundancy.degraded] Path redundancy to storage device %s degraded. Path %s is down. Affected datastores: Unknown.", dev(h, 1), p))
		add(t.Add(2*time.Second), h.Name, "vmkernel", fmt.Sprintf("cpu7:2097321)NMP: nmp_PathDetermineFailure: path \"%s\" to dev \"%s\" marked as dead after H:0x1 D:0x0 P:0x0", p, dev(h, 1)))
	}
	// Aborts on several hosts in the last day: a spike of a known template.
	for k := 0; k < 48 && len(hosts) > 2; k++ {
		h := hosts[2+k%(len(hosts)-2)]
		add(day.Add(time.Duration(30*k+7)*time.Minute), h.Name, "vmkernel", fmt.Sprintf("cpu%d:%d)NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c2a3b6c8, %d) to dev \"%s\" on path \"%s:C0:T1:L%d\" Failed: H:0x5 D:0x0 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:EVAL",
			k%32, 2097400, 2099140, dev(h, k), hba(h, k), k%16))
	}
	if len(e.Switches) > 0 {
		sw := e.Switches[0]
		tp := e.TripPort
		if tp == "" {
			tp = port(0)
		}
		t := now.Add(-2*time.Hour - 40*time.Minute)
		for k := 0; k < 4; k++ {
			add(t.Add(time.Duration(k)*5*time.Minute), sw, "", fmt.Sprintf("%%PMON-SLOT1-3-RISING_THRESHOLD_REACHED: TX Discards has reached the rising threshold (port=%s [0x100b000], value=%d) .", tp, 180+k*17))
			add(t.Add(time.Duration(k)*5*time.Minute+time.Second), sw, "", fmt.Sprintf("%%PMON-SLOT1-3-RISING_THRESHOLD_REACHED: TX Credit Not Available has reached the rising threshold (port=%s [0x100b000], value=%d%%) .", tp, 30+k*6))
		}
		add(t.Add(16*time.Minute), sw, "", fmt.Sprintf("%%PMON-SLOT1-2-PMON_PORTGUARD_ACTION: Port monitor portguard error-disabled port %s (counter TX Discards)", tp))
		add(t.Add(16*time.Minute+time.Second), sw, "", fmt.Sprintf("%%PORT-5-IF_DOWN_ERROR_DISABLED: %%$VSAN 20%%$ Interface %s is down (Error disabled - port monitor)", tp))
		// Zone change yesterday, credit loss in the night.
		add(day.Add(9*time.Hour+5*time.Minute), sw, "", "%ZONE-2-ZS_CHANGE_ACTIVATION: Zoneset activation for zoneset ZS_FAB_A by user admin on vsan 20 completed")
		add(now.Add(-7*time.Hour-21*time.Minute), sw, "", fmt.Sprintf("%%PORT-5-IF_DOWN_LINK_FAILURE: %%$VSAN 20%%$ Interface %s is down (Link failure credit loss B2B)", port(3)))
		add(now.Add(-7*time.Hour-20*time.Minute), sw, "", fmt.Sprintf("%%PORT-5-IF_UP: %%$VSAN 20%%$ Interface %s is up in mode F", port(3)))
	}
	if len(e.Switches) > 1 {
		sw := e.Switches[1]
		add(now.Add(-9*time.Hour), sw, "", fmt.Sprintf("%%PORT-5-IF_DOWN_LINK_FAILURE: %%$VSAN 30%%$ Interface %s is down (Link failure loss of signal)", port(5)))
		for k := 0; k < 8; k++ {
			add(now.Add(-time.Duration(8-k)*45*time.Minute), sw, "", fmt.Sprintf("%%FPM-4-FPIN_CONGESTION: FPIN congestion notification (credit stall) sent to FCID 0x%06x on port %s", 0x0a0100+k, port(7)))
		}
	}
	if len(e.FIs) > 0 {
		add(now.Add(-5*time.Hour), e.FIs[0], "svc_sam_dme", fmt.Sprintf(": [WARN][0x%x][F0727][sam:dme:SwFcSanPc] fc port %s on fabric interconnect is down: link failure", 0xd2000, "fc1/31"))
	}
	samplePlants(e.Plants, now, add)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out
}
