package api

import (
	"strings"
	"testing"
	"time"
)

func TestCulpritText(t *testing.T) {
	at := int64(1_700_000_000)
	for _, c := range []struct {
		name string
		in   Culprit
		want string
	}{
		{"vm on its LUN", Culprit{Kind: "vm", Name: "na-sql-23", Object: "LUN ds_na_02", Metric: "IOPS", Now: 2600, Normal: 220, Since: at},
			"VM na-sql-23 on LUN ds_na_02: 2.6k IOPS, ×12 its normal 220 since " + hhmm(at)},
		{"LUN and the VM behind it", Culprit{Kind: "na-lun", Name: "ds_na_06", VM: "na-sql-06", Metric: "MB/s", Now: 660, Normal: 11},
			"LUN ds_na_06 (VM na-sql-06): 660 MB/s, ×60 its normal 11"},
		{"from nothing", Culprit{Kind: "sg", Name: "SG_GEN_14", Metric: "MB/s", Now: 900},
			"storage group SG_GEN_14: 900 MB/s, from about nothing"},
		{"a state", Culprit{Kind: "sds", Name: "sds-01", Metric: "state", Detail: "Disconnected", Since: at},
			"SDS sds-01: Disconnected since " + hhmm(at)},
	} {
		if got := culpritText(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCulpritCrossUp(t *testing.T) {
	flat := func(v ...float64) [][2]float64 {
		out := make([][2]float64, len(v))
		for i, x := range v {
			out[i] = [2]float64{float64(1000 + 300*i), x}
		}
		return out
	}
	for _, c := range []struct {
		name  string
		pts   [][2]float64
		ok    bool
		since int64
	}{
		{"space 76 to 96", flat(76, 76, 76, 76, 77, 80, 90, 96, 96), true, 1000 + 300*6},
		{"flat", flat(76, 76, 76, 76, 76, 76, 76, 77), false, 0},
		{"too short", flat(76, 96), false, 0},
	} {
		since, _, _, ok := crossUp(c.pts, 3)
		if ok != c.ok || since != c.since {
			t.Errorf("%s: got %v %d, want %v %d", c.name, ok, since, c.ok, c.since)
		}
	}
}

func TestCulpritWhenAndCauseRow(t *testing.T) {
	began := int64(1_700_000_000)
	for _, c := range []struct {
		name string
		rz   *VMRises
		v    Verdict
		want []string // substrings of whenText
		not  []string
	}{
		{"an event row reads as its text, not ? -> text", &VMRises{Began: began, Changes: []LoadChange{
			{Kind: "latency", What: "latency ms", Now: 10, Normal: 0.8, Since: began},
			{Kind: "config", What: "powerflex added", Object: "SDS sds-02", After: "SDS sds-02 added to the protection domain", Since: began - 240},
		}}, Verdict{}, []string{"Began at " + hhmm(began), "from 0.8 to 10 ms", "what changed: SDS sds-02 added to the protection domain", "(4 min before)"}, []string{"?"}},
		{"a setting before -> after", &VMRises{Began: began, Changes: []LoadChange{
			{Kind: "config", What: "memory limit", Object: "VM x", Before: "unlimited", After: "4096 MB", Since: began - 600},
		}}, Verdict{}, []string{"memory limit on VM x unlimited -> 4096 MB", "(10 min before)"}, nil},
		{"the culprit's rise", &VMRises{Began: began}, Verdict{Culprit: &Culprit{Kind: "vm", Name: "a", Since: began}}, []string{"the culprit rose at", "(with it)"}, nil},
		{"a state culprit changed", &VMRises{Began: began}, Verdict{Culprit: &Culprit{Kind: "sds", Name: "sds-01", Detail: "Disconnected", Since: began, Text: "SDS sds-01: Disconnected"}},
			[]string{"the culprit (SDS sds-01: Disconnected) changed"}, []string{"rose at"}},
		{"a usual herring is not the cause", &VMRises{Began: began, Changes: []LoadChange{
			{Kind: "array", What: "LUN b (same volume) MB/s", Object: "LUN b", Now: 600, Normal: 10, Since: began - 300, IsUsual: true},
		}}, Verdict{}, []string{"Began at"}, []string{"LUN b"}},
		{"no start: nothing", &VMRises{}, Verdict{}, nil, []string{"Began"}},
	} {
		got := whenText(c.rz, &c.v)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q has %q", c.name, got, w)
			}
		}
	}
}

func TestCulpritUsualHere(t *testing.T) {
	rz := &VMRises{Changes: []LoadChange{
		{Kind: "neighbour", VM: "backup-01", What: "MB/s", IsUsual: true},
		{Kind: "neighbour", VM: "sql-9", What: "IOPS", IsUsual: true},
		{Kind: "neighbour", VM: "sql-9", What: "MB/s"},
		{Kind: "array", Object: "storage group SG_NIGHT", IsUsual: true},
	}}
	for _, c := range []struct {
		c    Culprit
		want bool
	}{
		{Culprit{Kind: "vm", Name: "backup-01"}, true},
		{Culprit{Kind: "vm", Name: "sql-9"}, false}, // one of its rises is new
		{Culprit{Kind: "sg", Name: "SG_NIGHT on 000197900486"}, true},
		{Culprit{Kind: "na-lun", Name: "ds_na_03"}, false},
	} {
		if got := usualHere(rz, c.c); got != c.want {
			t.Errorf("%s: got %v, want %v", c.c.Name, got, c.want)
		}
	}
}

func TestCulpritContentionLine(t *testing.T) {
	unclear := &contentionResp{Object: "ds_na_02", Verdict: "unclear", Title: "Latency rose, and neither its load nor a neighbour's explains it",
		Detail: "Latency rose from 0.3 ms to 24 ms at 19:50. Its own load is flat and no object sharing its front end or pool rose with it: look at the array itself (back end, replication) or the fabric."}
	cont := &contentionResp{Object: "ds_na_11", Verdict: "contention", Title: "Contention: ds_na_10 is the likely cause", Detail: "x.",
		Suspects: []ContSuspect{{Name: "ds_na_10 (volume vol_g2)", Shared: "volume vol_g2", Rise: 15, Before: 2800, After: 43900, Unit: "IOPS"}}}
	self := &contentionResp{Object: "ds_na_02", Verdict: "self", Title: "Self-inflicted: its own load rose", Detail: "y."}
	for _, c := range []struct {
		name    string
		r       *contentionResp
		cs      string
		culprit *Culprit
		drivers []Culprit
		want    string // substring of the line, "" for no line
	}{
		{"not load, no neighbour: no boilerplate", unclear, "na-lif-down", nil, nil, ""},
		{"load found its culprit elsewhere: no boilerplate", unclear, "na-back-to-back-cp", &Culprit{Name: "x"}, nil, ""},
		{"load, nothing found: says so without sending away", unclear, "na-back-to-back-cp", nil, nil, "no neighbour sharing its node, pool or front end rose"},
		{"contention on a load cause keeps its line", cont, "na-cpu-protocol", nil, nil, "Contention: ds_na_10 is the likely cause. x."},
		{"contention on a non-load cause is a second change", cont, "na-lif-down", nil, nil, "not the cause"},
		{"self on a shared LUN names the VM that rose", self, "na-misaligned", nil, []Culprit{{Kind: "vm", Name: "na-sql-23", Object: "LUN ds_na_02", Metric: "IOPS", Now: 2600, Normal: 220}},
			"VM na-sql-23 (LUN ds_na_02) drives the rise: 2.6k IOPS"},
	} {
		d := &Diagnosis{Name: "victim", Contention: c.r, Verdict: Verdict{Case: c.cs, Culprit: c.culprit}}
		new(Server).contentionLine(d, c.drivers)
		got := strings.Join(d.Verdict.Also, "\n")
		if strings.Contains(got, "look at the array itself") {
			t.Errorf("%s: still sends people away: %q", c.name, got)
		}
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCulpritStepAndSDS(t *testing.T) {
	c := Culprit{Kind: "vm", Name: "na-sql-23", Object: "LUN ds_na_02", Metric: "IOPS", Now: 2600, Normal: 220}
	if s := culpritStep("na-misaligned", c, "victim"); !strings.Contains(s, "Align the partitions of VM na-sql-23") || strings.Contains(s, "esxcli") {
		t.Errorf("misaligned step: %q", s)
	}
	if s := culpritStep("na-back-to-back-cp", Culprit{Kind: "na-lun", Name: "ds_na_06", VM: "na-sql-06", Metric: "MB/s", Now: 660, Normal: 11}, "victim"); !strings.Contains(s, "VM na-sql-06 (LUN ds_na_06)") || !strings.Contains(s, "HA partner") {
		t.Errorf("CP step: %q", s)
	}
	v := Verdict{Case: "pf-rebuild", Title: "PowerFlex is rebuilding data in pool SP_ESX"}
	sdsCulprit(&v, &VMRises{Changes: []LoadChange{{Kind: "config", What: "SDS state", Object: "SDS sds-04 (PowerFlex pflex-01)", Before: "connected", After: "Disconnected", Since: 1_700_000_000}}})
	if v.Culprit == nil || v.Culprit.Name != "sds-04" || !strings.Contains(v.Title, "SDS sds-04 is disconnected") || len(v.Next) == 0 || !strings.HasPrefix(v.Next[0], "Bring SDS sds-04 back") {
		t.Errorf("sds culprit: %+v", v)
	}
	v = Verdict{Case: "pf-sds-network"}
	sdsCulprit(&v, &VMRises{Changes: []LoadChange{{Kind: "config", What: "SDS state", Object: "SDS sds-04", After: "Disconnected"}}})
	if v.Culprit != nil {
		t.Errorf("sds culprit on another case: %+v", v.Culprit)
	}
}

func TestBlindScopeRow(t *testing.T) {
	for _, c := range []struct{ what, want string }{
		{"LUN ds_na_03 (same volume) MB/s", "a LUN in the same volume MB/s"},
		{"volume vol_x (same aggregate) IOPS", "a volume on the same aggregate IOPS"},
		{"storage group SG_GEN_14 (same array) MB/s", "a storage group on the same array MB/s"},
		{"device 04E06 (group SG_VDI_B_16) IOPS", "a device of the same group IOPS"},
		{"volume vol_ds_pf_07 (same pool) IOPS", "a volume in the same pool IOPS"},
		{"LUN ds_na_02 misaligned writes %", "LUN ds_na_02 misaligned writes %"}, // its own LUN keeps its name
		{"node ntap-01-01 CPU domain wafl_exempt %", "node ntap-01-01 a CPU domain %"},
		{"storage group SG_1 XCOPY MB/s (copies the array makes for ESXi)", "storage group SG_1 a background counter MB/s"},
		{"FC port ntap-01-02 0e link errors (worst poll)", "FC port ntap-01-02 0e a port counter"},
	} {
		got := blindScopeRow(LoadChange{What: c.what, Object: "x"}, nil)
		if got.What != c.want {
			t.Errorf("%q: got %q, want %q", c.what, got.What, c.want)
		}
	}
}

// A neighbour named as the cause must be on the cause's scope and rise at or
// before the victim's latency; the diagnosis's "Who is hurting" copy agrees
// with the verdict (seen: a LUN that rose 10 min after a QoS throttle began,
// on another aggregate of the node, titled "the likely cause").
func TestCulpritScopeAndAgreement(t *testing.T) {
	const began = 1_700_000_000
	if nearBegan(began+10*60, began) || !nearBegan(began+5*60, began) || !nearBegan(began-30*60, began) {
		t.Error("nearBegan: a rise 10 min after is not near; 5 min after and 30 min before are")
	}
	for _, c := range []struct {
		cs, shared string
		want       bool
	}{
		{"na-throttle", "node ntap-01-02", false}, {"na-throttle", "volume vol_g3", true},
		{"na-aggr", "node ntap-01-02", false}, {"na-aggr", "aggregate aggr1_02", true},
		{"na-back-to-back-cp", "node ntap-01-02", true}, {"pmax-fe-director", "director FA-1D", true},
	} {
		if got := onCauseScope(c.cs, c.shared); got != c.want {
			t.Errorf("onCauseScope(%s, %s) = %v", c.cs, c.shared, got)
		}
	}
	cont := &contentionResp{Object: "lun1", Verdict: "contention", Title: "Contention: esx_45_01 (volume vol_esx_45) is the likely cause",
		Detail:   "Latency rose from 0.3 ms to 21 ms at 22:40 while its own IOPS stayed flat. x.",
		Suspects: []ContSuspect{{Name: "esx_45_01 (volume vol_esx_45)", Shared: "node ntap-01-02", Rise: 2.7, Before: 48, After: 133, Unit: "MB/s"}}}
	unclear := &contentionResp{Object: "lun1", Verdict: "unclear", Title: "Latency rose, and neither its load nor a neighbour's explains it", Detail: "Latency rose from 0.3 ms to 21 ms at 22:40. Its own load is flat."}
	self := &contentionResp{Object: "lun1", Verdict: "self", Title: "Self-inflicted: its own load rose with its latency", Detail: "Latency rose from 0.3 ms to 9 ms at 22:30; its IOPS went x2.4. Look at what it runs."}
	for _, c := range []struct {
		name, cs, title string
		r               *contentionResp
		drivers         []Culprit
		want            string
	}{
		{"throttle: node neighbour is not the cause", "na-throttle", "NetApp holds LUN x back on purpose", cont, nil, "Not a neighbour: esx_45_01"},
		{"aggregate full: no boilerplate", "na-aggr-full", "NetApp aggregate aggr1_02 is 94% full", cont, nil, "not the cause"},
		{"takeover: unclear agrees", "na-takeover", "NetApp node ntap-01-01 runs alone", unclear, nil, "That fits the cause above: NetApp node ntap-01-01 runs alone"},
		{"shared LUN: names the other VM", "na-misaligned", "NetApp LUN ds_na_02 gets misaligned writes", self,
			[]Culprit{{Kind: "vm", Name: "na-sql-44", Object: "LUN ds_na_02", Metric: "IOPS", Now: 2500, Normal: 70}}, "Not its own VM: VM na-sql-44"},
	} {
		d := &Diagnosis{Name: "victim", Contention: c.r, Verdict: Verdict{State: "cause", Case: c.cs, Title: c.title}}
		agreeContention(d, c.drivers)
		got := d.Contention.Title + " | " + d.Contention.Detail
		if !strings.Contains(got, c.want) || strings.Contains(got, "likely cause") || strings.Contains(got, "look at the array itself") || strings.Contains(got, "Look at what it runs") {
			t.Errorf("%s: %q", c.name, got)
		}
		if c.r.Title == d.Contention.Title {
			t.Errorf("%s: the cached answer was edited, not a copy", c.name)
		}
	}
}

// A state already there when its history starts gets no invented time.
func TestCauseRowNoHistory(t *testing.T) {
	rz := &VMRises{Began: 1_700_000_000, Changes: []LoadChange{
		{Kind: "config", What: "Snapshot depth (delta disks)", Object: "VM vdi-1", After: "4 (already so when SANset's history of it starts)", NoHistory: true, Since: 1_699_990_000},
		{Kind: "latency", What: "latency ms", Now: 11, Normal: 1.5, Since: 1_700_000_000},
	}}
	v := &Verdict{Title: "vdi-1 runs on a snapshot: 4 delta disks deep"}
	got := whenText(rz, v)
	if !strings.Contains(got, "already so when") || strings.Contains(got, "0 -> 4") || strings.Contains(got, "(with it)") {
		t.Errorf("when: %q", got)
	}
	if lateRow(LoadChange{Kind: "array", What: "storage group SG_GEN_02 (same array) MB/s", Since: 1_700_000_000 + 15*60}, 1_700_000_000) != true ||
		lateRow(LoadChange{Kind: "array", What: "storage group SG_1 XCOPY MB/s", Since: 1_700_000_000 + 15*60}, 1_700_000_000) {
		t.Error("lateRow: another group's later rise goes, the VM's own group's stays")
	}
	if changeWords("ems", "changed") != "ONTAP event" {
		t.Error(changeWords("ems", "changed"))
	}
}

func TestOneOnset(t *testing.T) {
	began := time.Date(2026, 12, 12, 22, 30, 0, 0, time.Local).Unix()
	v := &Verdict{Began: began, Title: "rebuilding at 401 MB/s since 22:26", Detail: "from 22:27 on; zone changed since 22:24; from 22:30."}
	oneOnset(v)
	if v.Title != "rebuilding at 401 MB/s since 22:30" || v.Detail != "from 22:30 on; zone changed since 22:24; from 22:30." {
		t.Errorf("%q / %q", v.Title, v.Detail)
	}
}
