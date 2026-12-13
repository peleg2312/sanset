package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// The drop or DIRL verdict names the vHBA the port's load page ranks, or
// says the page finds none, instead of sending the reader to look.
func TestRefineDrain(t *testing.T) {
	for _, tc := range []struct {
		name string
		dr   *FIDrain
		dirl bool
		want []string
	}{
		{"likely", &FIDrain{Read: true, Likely: &DrainRank{Host: "esx-1", WWPN: "20:00:00:25:b5:00:01:00", Why: "ECT 13.4 ms against 1.3 ms median"}},
			false, []string{"host esx-1", "20:00:00:25:b5:00:01:00", "ECT 13.4 ms", "Who drives the load"}},
		{"none, drops", &FIDrain{Read: true, Text: "no vHBA behind the port stands out"}, false, []string{"No vHBA behind sw1 port-channel1 stands out", "TxWait and MB/s"}},
		{"none, DIRL", &FIDrain{Read: true}, true, []string{"No vHBA behind sw1 port-channel1 stands out", "DIRL may have removed the symptom"}},
	} {
		v := &Verdict{Next: []string{"Find what that port waits on", "second"}}
		hf := &hostFabDiag{drain: map[string]*FIDrain{"sw1 port-channel1": tc.dr}}
		refineDrain(v, hf, "sw1 port-channel1", tc.dirl)
		for _, w := range tc.want {
			if !strings.Contains(v.Next[0], w) {
				t.Errorf("%s: Next %q lacks %q", tc.name, v.Next[0], w)
			}
		}
		if v.Next[1] != "second" {
			t.Errorf("%s: second step changed: %q", tc.name, v.Next[1])
		}
	}
	// Analytics not read: the verdict stays as it was.
	v := &Verdict{Next: []string{"keep"}}
	refineDrain(v, &hostFabDiag{drain: map[string]*FIDrain{"sw1 pc": {Note: "SAN Analytics not enabled"}}}, "sw1 pc", false)
	if v.Next[0] != "keep" {
		t.Errorf("unread analytics changed Next: %q", v.Next[0])
	}
}

// QUEUE FULL: the first row of the port's "who drives the load" table is
// named only when its peak stands out from its average.
func TestQFTalkerOf(t *testing.T) {
	row := func(vm string, peak, avg float64) ObjRow {
		return ObjRow{Cells: []ObjCell{cLink(vm, vmHref("vc 1", vm)), cText("esx-9"), cNum(peak), cNum(avg)}}
	}
	q := qfTalkerOf(ObjTable{Rows: []ObjRow{row("app-3881", 85000, 1700)}}, "FA-2D:4 or FA-2D:5", "000197900893")
	if q == nil || q.vm != "app-3881" || q.vc != "vc 1" || q.host != "esx-9" || q.peak != 85000 {
		t.Fatalf("talker %+v", q)
	}
	if q := qfTalkerOf(ObjTable{Rows: []ObjRow{row("calm", 3000, 2000)}}, "FA-1D:4", "a"); q != nil {
		t.Errorf("a calm VM named: %+v", q)
	}
	if q := qfTalkerOf(ObjTable{}, "FA-1D:4", "a"); q != nil {
		t.Errorf("empty table named %+v", q)
	}
}

// The disks page shows each disk's IOPS limit, and a disk the limit names
// that the inventory does not list yet.
func TestMergeDiskLimits(t *testing.T) {
	in := []vmDisk{{VDiskRow: topology.VDiskRow{Unit: "scsi0:0"}}, {VDiskRow: topology.VDiskRow{Unit: "scsi0:10"}}}
	out := mergeDiskLimits(in, map[string]float64{"scsi0:2": 150, "scsi0:0": 0})
	var units []string
	for _, d := range out {
		units = append(units, d.Unit)
	}
	if strings.Join(units, ",") != "scsi0:0,scsi0:2,scsi0:10" {
		t.Fatalf("units %v", units)
	}
	if out[0].IOPSLimit != nil || out[1].IOPSLimit == nil || *out[1].IOPSLimit != 150 {
		t.Errorf("limits %+v %+v", out[0].IOPSLimit, out[1].IOPSLimit)
	}
}

// A port that only drops frames past the timeout is listed on the
// congestion page, with its count.
func TestCongestionTimeoutDrops(t *testing.T) {
	ports := []topology.FabricPort{{Switch: "sw", Port: "port-channel4"}, {Switch: "sw", Port: "fc1/2"}}
	c := congCounters{txw: map[string]float64{"sw/port-channel4": 0, "sw/fc1/2": 0}, disc: map[string]float64{"sw/port-channel4": 240, "sw/fc1/2": 3}}
	out := classifyCongestion(ports, c, 1, 0.7, 0.9)
	if len(out.Ports) != 1 || out.Ports[0].Port != "port-channel4" || out.Ports[0].Cause != "timeout-drops" || !strings.Contains(out.Ports[0].Text, "240 frames") {
		t.Fatalf("ports %+v", out.Ports)
	}
}

// The VM list sorted by a number carries that number, MB/s in MB/s.
func TestVMListSorted(t *testing.T) {
	var r vmListRow
	r.setSorted("mbps", 198e6)
	if r.MBps == nil || *r.MBps != 198 || r.IOPS != nil {
		t.Errorf("mbps row %+v", r)
	}
	r = vmListRow{}
	r.setSorted("lat", 12.345)
	if r.LatencyMs == nil || *r.LatencyMs != 12.35 {
		t.Errorf("lat row %+v", r)
	}
}

// Paths that carry no I/O: not repeated under a verdict about them; under
// another verdict, said to be a standing gap; singular for one.
func TestPathsDownLine(t *testing.T) {
	if !pathsDownExplained("path-dead-events") || pathsDownExplained("host-kavg") {
		t.Error("pathsDownExplained")
	}
	if l := pathsDownLine(1, true); !strings.HasPrefix(l, "1 of its HBA-to-array paths carries") || !strings.Contains(l, "not what slows it now") {
		t.Errorf("line %q", l)
	}
	if l := pathsDownLine(2, false); strings.Contains(l, "not what slows") {
		t.Errorf("line %q", l)
	}
}

// B2B credits at zero 0 times is never flagged, whatever TxWait says.
func TestB2BZeroNone(t *testing.T) {
	if c := b2bZeroCheck(f64(0), "bad"); c.State != "ok" {
		t.Errorf("0 hits flagged %s", c.State)
	}
	if c := b2bZeroCheck(f64(40), "bad"); c.State != "bad" {
		t.Errorf("40 hits with TxWait bad: %s", c.State)
	}
}

// The link verdicts' fixes name the link.
func TestLinkWhere(t *testing.T) {
	if got := linkWhere("mds-a-01 port-channel104", "the link to FI-A x re-initialised 8 times (member fc1/9): lost"); got != "mds-a-01 port-channel104, member fc1/9" {
		t.Errorf("got %q", got)
	}
	if got := linkWhere("mds-a-01 fc1/3", "x"); got != "mds-a-01 fc1/3" {
		t.Errorf("got %q", got)
	}
}
