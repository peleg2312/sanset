package api

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func alFp(v float64) *float64 { return &v }
func alIp(v int) *int         { return &v }

// idleRun: days since the last I/O from daily peaks; a missing day stops the count.
func TestIdleRun(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	day := func(n int) float64 { return float64(now.Add(-time.Duration(n) * 24 * time.Hour).Unix()) }
	zeros := func(n int) [][2]float64 {
		var out [][2]float64
		for i := 1; i <= n; i++ {
			out = append(out, [2]float64{day(i), 0})
		}
		return out
	}
	cases := []struct {
		name   string
		recent *float64
		pts    [][2]float64
		state  string
		days   int
	}{
		{"no numbers", nil, nil, ioNoData, 0},
		{"busy now", alFp(40), zeros(40), ioBusy, 0},
		{"idle whole window", alFp(0), zeros(40), ioIdle, 30},
		{"quiet 4 days", alFp(0), append(zeros(3), [2]float64{day(4), 120}), ioQuiet, 4},
		{"I/O 31 days ago is idle", alFp(0), append(zeros(30), [2]float64{day(31), 120}), ioIdle, 31},
		{"below the floor counts as none", alFp(0.4), [][2]float64{{day(1), 0.5}, {day(2), 0.2}}, ioShort, 3},
		{"short history", alFp(0), zeros(5), ioShort, 6}, // a point covers the day before it
		{"metric stopped 10 days ago is not idle", nil, zeros(40)[9:], ioNoData, 0},
		{"NaN now and no points", alFp(math.NaN()), nil, ioNoData, 0},
		{"gap stops the count", alFp(0), append(zeros(3), zeros(40)[10:]...), ioShort, 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := idleRun(c.recent, c.pts, now, 30, 1)
			if got.State != c.state || (c.state != ioBusy && c.state != ioNoData && got.Days != c.days) {
				t.Fatalf("got %+v, want %s %d days", got, c.state, c.days)
			}
		})
	}
}

// decideDecom: empty only when nothing touches it and every source was read.
func TestDecideDecom(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dev := func(ref string) topology.DecomDevice {
		return topology.DecomDevice{Ref: ref, NAA: "60000970" + ref, Groups: []string{"SG_A"}, Bytes: 1 << 30}
	}
	idle := map[string]devIO{"01": {State: ioIdle, Days: 30}, "02": {State: ioIdle, Days: 30}}
	base := func() decomIn {
		return decomIn{inv: &topology.DecomInv{Platform: topology.PlatPowerMax, Name: "000197900001", Devices: []topology.DecomDevice{dev("01"), dev("02")},
			MaskingRead: true, ZonesRead: true, FC: true}, io: idle, days: 30, floor: 1, now: now,
			replChecked: []string{"SRDF"}}
	}
	cases := []struct {
		name    string
		mod     func(*decomIn)
		verdict string
		kinds   []string // item kinds expected in the not-yet list
		missing string   // a word of the first missing line
	}{
		{"empty", func(*decomIn) {}, "empty", nil, ""},
		{"empty, no devices", func(in *decomIn) { in.inv.Devices = nil; in.io = map[string]devIO{} }, "empty", nil, ""},
		{"a VM and its host", func(in *decomIn) {
			in.inv.VMs = []topology.DecomVM{{VC: "vc1", Name: "web-1", Cluster: "WEB", Host: "esx1", Datastores: []string{"DS1"}, Devices: 1}}
			in.inv.Hosts = []topology.DecomHost{{VC: "vc1", Host: "esx1", Cluster: "WEB", Devices: 2, VMs: 1}}
		}, "not_yet", []string{"vm", "hosts"}, ""},
		{"masked and zoned", func(in *decomIn) {
			in.inv.Masks = []topology.DecomMask{{Kind: "masking view", Name: "MV_A", Group: "SG_A", Devices: 2, Initiators: 4}}
			in.inv.Zones = []topology.DecomZone{{Fabric: "A", VSAN: 10, Name: "z1", ArrayPorts: []string{"1D:4"}, Initiators: []string{"x"}}}
		}, "not_yet", []string{"mask", "zone"}, ""},
		{"replicated", func(in *decomIn) {
			in.repl = []ReplItem{{Kind: "srdf", System: "000197900001", Remote: "000197900002", Object: "SG_A", Group: "4"}}
			in.snaps = []DecomSnap{{Object: "SG_A", Kind: "SnapVX", Count: 3}}
		}, "not_yet", []string{"replication", "snapshots"}, ""},
		{"a busy device", func(in *decomIn) { in.io = map[string]devIO{"01": {State: ioBusy, Peak: 50}, "02": idle["02"]} }, "not_yet", []string{"devices"}, ""},
		{"a quiet device must wait", func(in *decomIn) { in.io = map[string]devIO{"01": {State: ioQuiet, Days: 4}, "02": idle["02"]} }, "not_yet", []string{"devices"}, ""},
		{"I/O not read", func(in *decomIn) { in.io, in.ioErr = nil, "metrics store down" }, "cannot_tell", nil, "device I/O"},
		{"masking not read", func(in *decomIn) { in.inv.MaskingRead = false }, "cannot_tell", nil, "masking views"},
		{"no switch read", func(in *decomIn) { in.inv.NoSwitches = true }, "cannot_tell", nil, "zoning"},
		{"replication not read", func(in *decomIn) { in.replMissing = []string{"SRDF (Unisphere replication not read)"} }, "cannot_tell", nil, "SRDF"},
		{"short history", func(in *decomIn) { in.io = map[string]devIO{"01": {State: ioShort, Days: 3}, "02": idle["02"]} }, "cannot_tell", nil, "fewer than 30 days"},
		{"array unread", func(in *decomIn) {
			in.unread = &topology.ArrayUnread{Source: "unisphere", State: "down", Reason: "login failed"}
		}, "cannot_tell", nil, "the array itself"},
		{"blockers win over missing data", func(in *decomIn) {
			in.inv.MaskingRead = false
			in.inv.Zones = []topology.DecomZone{{Fabric: "B", VSAN: 20, Name: "z2"}}
		}, "not_yet", []string{"zone"}, "masking views"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := base()
			c.mod(&in)
			got := decideDecom(in)
			if got.Verdict != c.verdict {
				t.Fatalf("verdict %s (%s), want %s; missing %v", got.Verdict, got.Headline, c.verdict, got.Missing)
			}
			kinds := map[string]bool{}
			for _, o := range got.Owners {
				for _, it := range o.Items {
					kinds[it.Kind] = true
					if it.Next == "" {
						t.Errorf("%s %s has no next step", it.Kind, it.Object)
					}
				}
			}
			for _, k := range c.kinds {
				if !kinds[k] {
					t.Errorf("no %s item in %+v", k, got.Owners)
				}
			}
			if c.missing != "" && (len(got.Missing) == 0 || !strings.Contains(got.Missing[0], c.missing)) {
				t.Errorf("missing %v, want first to say %q", got.Missing, c.missing)
			}
			if c.verdict == "empty" && len(got.Missing) > 0 {
				t.Errorf("empty with missing data %v", got.Missing)
			}
		})
	}
}

func TestMigVMStateAndTrack(t *testing.T) {
	devArr := map[string]string{"o1": "powermax/OLD", "o2": "powermax/OLD", "n1": "powermax/NEW", "x1": "ontap/OTHER"}
	old, nw := map[string]bool{"powermax/OLD": true}, map[string]bool{"powermax/NEW": true}
	st := func(devs, rdms string) topology.ObjState { return topology.ObjState{"devices": devs, "rdms": rdms} }
	states := []struct {
		name      string
		s         topology.ObjState
		want      string
		nOld, nNw int
	}{
		{"old", st("o1, o2", ""), migStateOld, 2, 0},
		{"moved", st("n1, x1", ""), migStateMoved, 0, 1},
		{"split by RDM", st("n1", "o2"), migStateSplit, 1, 1},
		{"neither", st("x1", ""), migStateGone, 0, 0},
		{"deleted", topology.ObjState{"exists": "no"}, migStateGone, 0, 0},
	}
	for _, c := range states {
		got, a, b := migVMState(c.s, devArr, old, nw)
		if got != c.want || a != c.nOld || b != c.nNw {
			t.Errorf("%s: %s %d %d, want %s %d %d", c.name, got, a, b, c.want, c.nOld, c.nNw)
		}
	}
	// Moved on build T3 (old state in the delta), started at T1.
	const t1, t2, t3, t4 = "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z", "2026-12-03T00:00:00Z", "2026-12-04T00:00:00Z"
	tracks := []struct {
		name    string
		now     topology.ObjState
		deltas  []topology.Delta
		inScope bool
		movedAt string
		start   string
	}{
		{"moved after the start", st("n1", ""), []topology.Delta{{Until: t3, Since: t2, Old: topology.ObjState{"devices": "o1"}}}, true, t3, migStateOld},
		{"still on old", st("o1", ""), nil, true, "", migStateOld},
		{"never on old", st("n1", ""), []topology.Delta{{Until: t3, Since: t2, Old: topology.ObjState{"devices": "x1"}}}, false, "", migStateGone},
		{"moved before the start does not count", st("n1", ""), []topology.Delta{{Until: t1, Since: "2026-11-30T00:00:00Z", Old: topology.ObjState{"devices": "o1"}}}, false, "", migStateMoved},
		{"split then moved: the newest move", st("n1", ""), []topology.Delta{
			{Until: t4, Since: t3, Old: topology.ObjState{"rdms": "o2"}},
			{Until: t3, Since: t2, Old: topology.ObjState{"devices": "o1"}},
		}, true, t4, migStateOld},
		{"created on new", st("n1", ""), []topology.Delta{{Until: t3, Since: t2, Old: topology.ObjState{"exists": "no"}}}, false, "", migStateGone},
	}
	for _, c := range tracks {
		tr := trackVM(c.now, c.deltas, t1, devArr, old, nw)
		if tr.inScope != c.inScope || tr.movedAt != c.movedAt || tr.start != c.start {
			t.Errorf("%s: %+v, want inScope %v movedAt %q start %s", c.name, tr, c.inScope, c.movedAt, c.start)
		}
	}
}

func TestMigPathVerdict(t *testing.T) {
	cases := []struct {
		name string
		p    *topology.MigPath
		want string
		word string
	}{
		{"no FC path known", nil, migPathUnknown, "no FC path"},
		{"healthy", &topology.MigPath{Devices: 2, MinPaths: alIp(4), Fabrics: []string{"A", "B"}, FC: true, Zoning: true}, "ok", "fabrics A and B"},
		{"one fabric", &topology.MigPath{Devices: 2, MinPaths: alIp(2), Fabrics: []string{"A"}, FC: true, Zoning: true}, migPathWarn, "fabric A only"},
		{"one path", &topology.MigPath{Devices: 1, MinPaths: alIp(1), Fabrics: []string{"A", "B"}, FC: true, Zoning: true}, migPathWarn, "Only 1 path"},
		{"dead path", &topology.MigPath{Devices: 1, MinPaths: alIp(4), Dead: 2, Fabrics: []string{"A", "B"}, FC: true, Zoning: true}, migPathCrit, "2 dead paths"},
		{"unseen device", &topology.MigPath{Devices: 2, Unseen: 1, FC: true, Zoning: true, Fabrics: []string{"A", "B"}}, migPathCrit, "does not see"},
		{"not zoned", &topology.MigPath{Devices: 1, MinPaths: alIp(4), FC: true, Zoning: true}, migPathCrit, "zoned"},
		{"no counts, no zoning read", &topology.MigPath{Devices: 1, FC: true}, migPathUnknown, "not read"},
	}
	for _, c := range cases {
		got, note := migPathVerdict(c.p)
		if got != c.want || !strings.Contains(note, c.word) {
			t.Errorf("%s: %s %q, want %s with %q", c.name, got, note, c.want, c.word)
		}
	}
}

func TestLatStatsAndSlower(t *testing.T) {
	if latStats(nil) != nil {
		t.Fatal("no samples must give nil")
	}
	l := latStats([]float64{5, 1, 3, 2, 4})
	if l.Median != 3 || l.P95 != 4.8 || l.Samples != 5 {
		t.Fatalf("latStats %+v", l)
	}
	ls := func(m, p float64) *LatStats { return &LatStats{Median: m, P95: p} }
	cases := []struct {
		name          string
		before, after *LatStats
		want          bool
	}{
		{"no before", nil, ls(5, 9), false},
		{"same", ls(0.6, 1.2), ls(0.7, 1.3), false},
		{"3 ms slower", ls(0.6, 1.2), ls(3.6, 4.5), true},
		{"double but under 1 ms", ls(0.3, 0.6), ls(0.7, 1.4), false},
		{"p95 only", ls(1, 2), ls(1.1, 5), true},
		{"faster", ls(4, 8), ls(1, 2), false},
	}
	for _, c := range cases {
		if got := slowerAfter(c.before, c.after); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMigWindows(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		moved time.Duration // ago
		ok    bool
		from  time.Duration // after window start, ago
		weeks int
	}{
		{"moved an hour ago", time.Hour, false, 0, 0},
		{"moved 3 h ago", 3 * time.Hour, true, 3 * time.Hour, 1},
		{"moved 4 days ago", 96 * time.Hour, true, 24 * time.Hour, 1},
		{"moved 10 days ago", 240 * time.Hour, true, 24 * time.Hour, 2},
	}
	for _, c := range cases {
		after, before, weeks, ok := migWindows(now.Add(-c.moved), now)
		if ok != c.ok {
			t.Fatalf("%s: ok %v", c.name, ok)
		}
		if !ok {
			continue
		}
		if !after[0].Equal(now.Add(-c.from)) || !after[1].Equal(now) || weeks != c.weeks {
			t.Errorf("%s: after %v weeks %d", c.name, after, weeks)
		}
		shift := time.Duration(weeks) * 7 * 24 * time.Hour
		if !before[0].Equal(after[0].Add(-shift)) || !before[1].Equal(after[1].Add(-shift)) || !before[1].Before(now.Add(-c.moved).Add(time.Second)) {
			t.Errorf("%s: before %v not the same hours %d weeks back and before the move", c.name, before, weeks)
		}
	}
}

func TestMigCSV(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	f := &migFull{Rows: []MigVMRow{
		{VC: "vc1", Name: `web "1"`, Cluster: "WEB", Host: "esx1", Owner: "=cmd", State: "moved", NewDevices: 2, MovedAt: &at, PathState: "ok",
			Before: &LatStats{Median: 0.6, P95: 1.2}, After: &LatStats{Median: 3.6, P95: 4.5}, Slower: true, Layer: "array", LayerText: "array is slow"},
	}, PVs: []MigPVRow{{Cluster: "ocp1", Name: "pv1", Claim: "data", Namespace: "ns", State: "old", Array: "powermax/OLD"}}}
	out := migCSV(f)
	lines := strings.Split(strings.TrimSuffix(out, "\r\n"), "\r\n")
	if !strings.HasPrefix(out, "\uFEFF\"kind\"") || len(lines) != 3 {
		t.Fatalf("csv:\n%s", out)
	}
	for _, want := range []string{`"web ""1"""`, `"'=cmd"`, `"3.60"`, `"yes","array","array is slow"`} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row %s lacks %s", lines[1], want)
		}
	}
	if !strings.HasPrefix(lines[2], `"pv","ocp1","data"`) {
		t.Errorf("pv row %s", lines[2])
	}
}
