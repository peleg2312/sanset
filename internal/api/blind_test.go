package api

// Detective game day (docs/gamedays.md, "Detective mode"): the pages outside
// the game's own files show numbers, not SANset's reading of them. Unit
// tests per blind pass; gameday_blind_test.go plays blind games on the demo.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestFabricPortStateCreditLoss(t *testing.T) {
	used := topology.FabricPort{Switch: "mds-a-02", Port: "fc4/41", WWPN: "20:00:00:25:b5:00:00:01", Zoned: true, State: "up", Logins: 1}
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name      string
		pp        ProblemPort
		state     string
		causeHave string
	}{
		{"credit loss before TxWait", ProblemPort{CreditLoss: f(12), TxWaitPct: f(9), Util: f(0.2)}, portErrors, "Credit loss"},
		{"credit loss alone", ProblemPort{CreditLoss: f(1)}, portErrors, "Credit loss"},
		{"no credit loss: slow drain", ProblemPort{CreditLoss: f(0), TxWaitPct: f(9), Util: f(0.2)}, portDrain, "Slow drain"},
		{"CRC first", ProblemPort{CRC: f(40), CreditLoss: f(3)}, portErrors, "CRC"},
	} {
		st, cause := fabricPortState(used, tc.pp, false, 1, 0.7, 0.9)
		if st != tc.state || !strings.Contains(cause, tc.causeHave) {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, st, cause, tc.state, tc.causeHave)
		}
	}
}

func TestBlindPortState(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{portErrors, portLook}, {portDrain, portLook}, {portBusy, portLook},
		{portDown, portDown}, {portFlap, portFlap}, {portNoZone, portNoZone},
	} {
		st, cause := blindPortState(tc.in, "Slow drain: the device takes its frames too slowly")
		if st != tc.want {
			t.Errorf("%s: %s, want %s", tc.in, st, tc.want)
		}
		if st == portLook && hasCauseWord(cause) {
			t.Errorf("%s: cause %q names it", tc.in, cause)
		}
	}
}

// blindCauseWords are words that give a case away when SANset says them.
var blindCauseWords = []string{"slow drain", "over-utilization", "rebuilding", "credit loss:", "rising crc", "bad cable",
	"busy link", "port saturated", "congested", "usual at this hour", "qos limit", "misaligned", "queue depth (dqlen)", "host i/o limit", "qos policy"}

func hasCauseWord(s string) bool {
	l := strings.ToLower(s)
	for _, w := range blindCauseWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

func TestBlindHealth(t *testing.T) {
	ds := []HealthDeduction{
		{Category: catComp, Severity: "crit", Rule: "stress_pool", Title: "Pool SP_ESX rebuilding", Detail: "Rebuild 200 MB/s; 8 slowed", Link: "/neighbours", subject: "Pool SP_ESX"},
		{Category: catPerf, Severity: "crit", Rule: "slow_storage", Title: "8 volumes slow", Detail: "vol1: 20 ms write latency"},
		{Category: catConfig, Severity: "warn", Rule: "check:qos_policy_low", Title: "QoS policy limits a busy LUN", Detail: "ds_na_01", Link: "/checks?open=qos_policy_low"},
		{Category: catComp, Severity: "warn", Rule: "congestion", Title: "HBA link congested", Detail: "mds-a-01 fc4/1: slow drain"},
	}
	o := &HealthScore{Kind: hkPowerFlex, Name: "pf1", Deductions: ds, Worst: catComp}
	o.Top = topIssue(o.Deductions, o.Worst)
	blindHealth(&healthSet{all: []*HealthScore{o}})
	b, _ := json.Marshal(o)
	if hasCauseWord(string(b)) || strings.Contains(string(b), "qos_policy_low") {
		t.Errorf("blind health names the cause: %s", b)
	}
	if o.Deductions[0].Title != "Pool SP_ESX: see the numbers" || o.Top != "Pool SP_ESX: see the numbers" {
		t.Errorf("blind title %q, top %q", o.Deductions[0].Title, o.Top)
	}
	if o.Deductions[1].Title != "8 volumes slow" {
		t.Errorf("a symptom should stay: %q", o.Deductions[1].Title)
	}
	if o.Deductions[2].Link != "/checks" || o.Deductions[2].Rule != "check" {
		t.Errorf("check deduction %+v", o.Deductions[2])
	}
}

func TestBlindNeighbours(t *testing.T) {
	type cand struct{ c LoadChange }
	l := []cand{
		{LoadChange{Kind: "neighbour", VM: "app-1485", VC: "vc1", What: "IOPS", Now: 35000, Normal: 250}},
		{LoadChange{Kind: "load", VM: "app-1000", VC: "vc1", What: "IOPS", Now: 900, Normal: 300}},
		{LoadChange{Kind: "neighbour", VM: "app-1486", VC: "vc1", What: "IOPS", Now: 3000, Normal: 250}},
	}
	out := blindNeighbours(l, map[string]bool{"app-1485": true}, func(c *cand) *LoadChange { return &c.c })
	if len(out) != 2 {
		t.Fatalf("%d rows, want the VM's own and one neighbour: %+v", len(out), out)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "app-1485") || strings.Contains(string(b), "app-1486") {
		t.Errorf("a neighbour is named: %s", b)
	}
	if out[0].c.Object != "a VM on the same host" || out[0].c.Now != 35000 {
		t.Errorf("neighbour row %+v", out[0].c)
	}
	if out[1].c.VM != "app-1000" {
		t.Errorf("the VM's own row changed: %+v", out[1].c)
	}
}

func TestFallOf(t *testing.T) {
	pts := func(vs ...float64) [][2]float64 {
		var out [][2]float64
		for i, v := range vs {
			out = append(out, [2]float64{float64(i * 300), v})
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		pts    [][2]float64
		ok     bool
		normal float64
	}{
		{"500 to 150", pts(500, 510, 490, 505, 495, 500, 150, 148, 152), true, 500},
		{"steady", pts(500, 510, 490, 505, 495, 500, 480, 505, 500), false, 0},
		{"one dip", pts(500, 510, 490, 505, 495, 500, 500, 500, 150), false, 0},
		{"too small to tell", pts(60, 60, 60, 60, 60, 60, 10, 10, 10), false, 0},
	} {
		_, normal, _, ok := fallOf(tc.pts, 100)
		if ok != tc.ok || ok && normal != tc.normal {
			t.Errorf("%s: ok %v normal %v, want %v %v", tc.name, ok, normal, tc.ok, tc.normal)
		}
	}
}

func TestLogForVM(t *testing.T) {
	mine := []string{"naa.600a098038303053453f463045727346"}
	for _, tc := range []struct {
		msg string
		ok  bool
	}{
		{`NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a to dev "naa.600a098038303053453f463045727346" on path "vmhba2:C0:T1:L4" Failed: H:0x0 D:0x28 P:0x0`, true},
		{`NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a to dev "naa.600a098038303053453f463045720000" on path "vmhba2:C0:T1:L5" Failed: H:0x0 D:0x28 P:0x0`, false},
		{`[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T1:L4 changed state from on to dead`, true},
	} {
		if got := logForVM(tc.msg, mine); got != tc.ok {
			t.Errorf("%q: %v, want %v", tc.msg, got, tc.ok)
		}
	}
}

func TestClipAroundKeepsStatus(t *testing.T) {
	msg := `NMP: nmp_ThrottleLogForDevice:3893: Cmd 0x2a (0x45d8c, 20998) to dev "naa.600a098038303053453f463045727346" on path "vmhba2:C0:T1:L4" Failed: H:0x0 D:0x28 P:0x0 Invalid sense data: 0x0 0x0 0x0. Act:NONE`
	got := clipAround(msg, "Failed:", 120)
	if !strings.Contains(got, "D:0x28") || len(got) > 130 {
		t.Errorf("clipped %q", got)
	}
	if short := "a short line"; clipAround(short, "Failed:", 120) != short {
		t.Errorf("a short line changed")
	}
}

func TestBlindCongestion(t *testing.T) {
	v := &congestionResp{Ports: []CongestedPort{{Switch: "mds-a-01", Port: "fc4/1", Role: "culprit", Cause: "slow-drain", Text: "Slow drain: the host takes its frames too slowly", TxWaitPct: 12}}}
	out := blindCongestion(v)
	b, _ := json.Marshal(out)
	if hasCauseWord(string(b)) {
		t.Errorf("blind congestion names the cause: %s", b)
	}
	if out.Ports[0].TxWaitPct != 12 || v.Ports[0].Cause != "slow-drain" {
		t.Errorf("numbers lost or the cached answer changed: %+v / %+v", out.Ports[0], v.Ports[0])
	}
}

func TestBlindObjWhyColumn(t *testing.T) {
	p := &ObjPage{Verdict: ObjVerdict{Tone: "crit", Title: "Pool SP_ESX rebuilding"}, Tables: []ObjTable{{Key: "pools",
		Cols: []ObjCol{{Key: "pool"}, {Key: "rebuild"}, {Key: "why"}},
		Rows: []ObjRow{{Cells: []ObjCell{{Text: "SP_ESX"}, {Num: new(float64)}, {Text: "rebuilding: one copy only"}}}}}}}
	blindObj(p)
	b, _ := json.Marshal(p)
	if hasCauseWord(string(b)) {
		t.Errorf("blind object page names the cause: %s", b)
	}
	if p.Tables[0].Rows[0].Cells[0].Text != "SP_ESX" {
		t.Errorf("the pool name went")
	}
}
