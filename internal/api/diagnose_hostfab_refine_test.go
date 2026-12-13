package api

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// The host and fabric verdicts name the culprit VM; a VM that does the same
// at this hour every day (a nightly backup) is never named.
func TestHostFabCulprit(t *testing.T) {
	loads := []vmLoad{
		{vm: "self", self: true, iops: 900, iopsN: 800, mb: 20, mbN: 18},
		{vm: "backup-01", iops: 9000, iopsN: 300, iopsU: 8800, mb: 900, mbN: 30, mbU: 880}, // usual at this hour
		{vm: "copy-07", iops: 400, iopsN: 380, mb: 2400, mbN: 40, mbU: 35},                 // new big reader
		{vm: "sql-98", iops: 35500, iopsN: 657, iopsU: 700, mb: 140, mbN: 6},               // new IOPS
		{vm: "burst-3", iops: 1500, iopsN: 1400, peak: 42000, peakN: 3000},                 // bursts
	}
	hf := &hostFabDiag{loads: loads}
	for _, c := range []struct{ by, want string }{{"iops", "sql-98"}, {"mb", "copy-07"}, {"peak", "burst-3"}} {
		l, ok := hf.culprit(c.by)
		if !ok || l.vm != c.want {
			t.Errorf("%s: %q %v, want %s", c.by, l.vm, ok, c.want)
		}
	}
	if _, ok := (&hostFabDiag{loads: loads[:2]}).culprit("mb"); ok {
		t.Error("the nightly backup at its usual hour must not be named")
	}
	if got := loads[2].text("mb", "esx17"); !strings.Contains(got, "copy-07 on esx17: 2.4k MB/s") && !strings.Contains(got, "copy-07 on esx17: 2,400 MB/s") {
		t.Errorf("text %q", got)
	}
}

// The member with the credit losses is named, with its light against the others'.
func TestWorstMember(t *testing.T) {
	pc := [2]string{"mds-a-02", "port-channel108"}
	ms := []memberStat{
		{port: "fc1/6", util: f64(40), rx: f64(-3.0)},
		{port: "fc1/21", util: f64(35), crc: f64(140), cl: f64(24), rx: f64(-10.8)},
		{port: "fc1/22", util: f64(30), crc: f64(3), rx: f64(-3.2)},
		{port: "fc1/23", down: true},
	}
	hf := &hostFabDiag{members: map[[2]string][]memberStat{pc: ms}}
	m, words, ok := hf.worstMember(pc[0], pc[1], "errors")
	if !ok || m.port != "fc1/21" {
		t.Fatalf("errors: %q %v", m.port, ok)
	}
	for _, w := range []string{"24 credit-loss recoveries", "140 CRC errors", "-10.8 dBm", "the others about -3.1 dBm", "2 of the other 3 have none"} {
		if !strings.Contains(words, w) {
			t.Errorf("words %q lacks %q", words, w)
		}
	}
	if m, _, _ := hf.worstMember(pc[0], pc[1], "util"); m.port != "fc1/6" {
		t.Errorf("util: %s", m.port)
	}
	if m, _, _ := hf.worstMember(pc[0], pc[1], "down"); m.port != "fc1/23" {
		t.Errorf("down: %s", m.port)
	}
	cs := pcErrMemberChecks(pc, ms)
	if len(cs) != 2 || !strings.HasPrefix(cs[0].Note, "fc1/21: ") || cs[0].State != "bad" {
		t.Errorf("member checks %+v", cs)
	}
}

// Credit loss is the cause and its CRC errors a side effect; the verdict
// names the member and its FI end.
func TestRefineMemberErrors(t *testing.T) {
	pc := [2]string{"mds-a-02", "port-channel108"}
	d := &Diagnosis{
		Hops: []DiagHop{{Key: "host-port", Items: []DiagItem{{Name: "mds-a-02 port-channel108",
			Checks: []Check{{Label: "Credit loss recoveries, 24 h", Now: f64(24), State: "bad"}}}}}},
		hf: &hostFabDiag{members: map[[2]string][]memberStat{pc: {
			{port: "fc1/20", rx: f64(-3.1)}, {port: "fc1/21", crc: f64(140), cl: f64(24), rx: f64(-10.8)}}},
			fiPort: map[string]string{"mds-a-02 fc1/21": "FI-A ucs-dc17 uplink 1/30"}},
	}
	v := &Verdict{State: "cause", Case: "fab-credit-loss", Title: "x", Next: []string{"a", "b"}}
	refineVerdict(d, v)
	if !strings.Contains(v.Title, "mds-a-02 fc1/21") || !strings.Contains(v.Detail, "FI-A ucs-dc17 uplink 1/30") || !strings.Contains(v.Next[0], "fc1/21") {
		t.Errorf("verdict %q / %q / %q", v.Title, v.Detail, v.Next)
	}
	if strings.Contains(v.Detail, "unknown") || strings.Count(v.Detail, "fc1/21") > 2 {
		t.Errorf("garbled detail %q", v.Detail)
	}
}

// A CPU limit on the VM is the cause, not the host or DRS.
func TestRefineCPULimit(t *testing.T) {
	d := &Diagnosis{Hops: []DiagHop{{Key: "vm", Items: []DiagItem{{Name: "vdi-a-0554", Checks: []Check{
		{Label: "CPU ready", Unit: "%", Now: f64(17), State: "bad"},
		{Label: "CPU limit (vCenter)", Unit: "MHz", Now: f64(600), State: "ok"},
		{Label: "Other VMs on this host that are slow", Now: f64(0), State: "ok", Note: "0 of 31"},
	}}}}}}
	v := &Verdict{State: "cause", Case: "host-cpu", Title: "The host is short of CPU", Next: []string{"Use DRS"}}
	refineVerdict(d, v)
	if !strings.Contains(v.Title, "CPU limit of 600 MHz on vdi-a-0554") || !strings.Contains(v.Next[0], "Limit: Unlimited") || strings.Contains(v.Next[0], "DRS") {
		t.Errorf("verdict %q / %q", v.Title, v.Next)
	}
	if c := d.Hops[0].Items[0].Checks[1]; c.State != "bad" {
		t.Errorf("the limit check is the cause: %s", c.State)
	}
}

// A dead path whose zone lost its member: put the WWPN back, count every path.
func TestRefinePathDead(t *testing.T) {
	at := time.Date(2026, 12, 12, 19, 5, 0, 0, time.Local)
	d := &Diagnosis{
		Hops: []DiagHop{{Key: "log", Items: []DiagItem{{Name: "device naa.600", Sub: "vmhba2:C0:T1:L4, vmhba2:C0:T0:L4 (zone z_esx17_hba2)",
			Checks: []Check{{Label: "Paths dead", Now: f64(2), State: "bad"}}}}}},
		hf: &hostFabDiag{zones: []zoneRow{{at: at, zone: "z_esx17_hba2", detail: "member 20:00:00:25:b5:0a:00:17 removed"}}},
	}
	v := &Verdict{State: "cause", Case: "path-dead-events", Title: "Paths are dying under this VM: 2 in the last hour", Next: []string{"a", "b"}}
	refineVerdict(d, v)
	if !strings.Contains(v.Title, "z_esx17_hba2") || !strings.Contains(v.Title, "19:05") || !strings.Contains(v.Next[0], "20:00:00:25:b5:0a:00:17") {
		t.Errorf("verdict %q / %q", v.Title, v.Next)
	}
	if !strings.Contains(v.Detail, "vmhba2:C0:T0:L4, vmhba2:C0:T1:L4") {
		t.Errorf("both dead paths: %q", v.Detail)
	}
}

// ESXi fixes go through vCenter or PowerCLI, never esxcli; a UCS VIC names nfnic.
func TestQDepthFix(t *testing.T) {
	c := &Check{Now: f64(16), Normal: f64(64)}
	got := qdepthFix(c, "nfnic")
	for _, w := range []string{"64, the value the cluster's other hosts run", "nfnic lun_queue_depth_per_path", "Set-VMHostModule", "-Options 'lun_queue_depth_per_path=64'"} {
		if !strings.Contains(got, w) {
			t.Errorf("%q lacks %q", got, w)
		}
	}
	if strings.Contains(got, "esxcli") {
		t.Errorf("esxcli in %q", got)
	}
}

// A side effect never reads bigger than its cause.
func TestEffectShares(t *testing.T) {
	cause := &rankedCand{cand: cand{code: "fab-credit-loss"}, share: 1}
	eff := &rankedCand{cand: cand{code: "host-scsi-aborts"}, share: 6, pct: 60, role: "side-effect", of: "fab-credit-loss"}
	effectShares([]*rankedCand{cause, eff})
	if cause.share != 6 || eff.share != 0 {
		t.Errorf("cause %v effect %v", cause.share, eff.share)
	}
}

// The FI's view of the CRC errors and the port-channel's are one finding.
func TestFoldFICRC(t *testing.T) {
	d := &Diagnosis{fi: &fiDiag{land: map[string][][2]string{"ucs-dc3/A": {{"mds-a-01", "port-channel104"}}}}}
	fi := &rankedCand{cand: cand{code: "fi-port-errors", title: "CRC errors on FI-A"}}
	crc := &rankedCand{cand: cand{code: "fab-crc"}, evidence: []string{"mds-a-01 port-channel104: CRC errors 140"}}
	foldFICRC(d, []*rankedCand{fi, crc})
	if crc.out == "" || len(fi.evidence) != 1 {
		t.Errorf("crc out %q, fi evidence %v", crc.out, fi.evidence)
	}
}

// Log causes: when they began, and text values never read "unknown".
func TestFirstAtAndTextValue(t *testing.T) {
	if got := firstAt(&Check{Note: "only this device; first at 19:05"}); got != " since 19:05" {
		t.Errorf("firstAt %q", got)
	}
	if firstAt(&Check{Note: "x"}) != "" || firstAt(nil) != "" {
		t.Error("no time, no text")
	}
	if got := textValue(Check{Unit: "text", Note: "MRU: one path carries all I/O"}); got != "MRU" {
		t.Errorf("textValue %q", got)
	}
	line := evidenceLine(DiagItem{Name: "naa.6000"}, Check{Label: "Path policy", Unit: "text", Note: "MRU: one path carries all I/O"})
	if strings.Contains(line, "unknown") || !strings.Contains(line, "MRU") {
		t.Errorf("evidence %q", line)
	}
	if naaOfLink("/events?host=esx1&naa=NAA.600&x=1") != "naa.600" {
		t.Error("naaOfLink")
	}
}

// The device is named in full: datastore and array object.
func TestNAAWhat(t *testing.T) {
	d := &topology.VMDetail{Datastores: []topology.VMDatastore{{Name: "DS_A", NAAs: []string{"naa.600a"}}},
		Paths: []topology.PathRow{{NAA: "naa.600a", Array: "000197900486", Device: "0ABCD", SRP: "SRP_1"}}}
	got := naaWhat(d, "naa.600a")
	if got != "naa.600a (datastore DS_A, PowerMax 000197900486 device 0ABCD in SRP_1)" {
		t.Errorf("naaWhat %q", got)
	}
}
