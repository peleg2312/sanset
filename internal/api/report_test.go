package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestParseReportDay(t *testing.T) {
	now := time.Date(2026, 12, 7, 14, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		in        string
		today, ok bool
		from      time.Time
	}{
		{"", true, true, now.Add(-24 * time.Hour)},
		{"2026-12-07", true, true, now.Add(-24 * time.Hour)},
		{"2026-12-05", false, true, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)},
		{"2026-12-08", false, false, time.Time{}},
		{"2025-01-01", false, false, time.Time{}},
		{"7/12/2026", false, false, time.Time{}},
	} {
		d, err := parseReportDay(c.in, now)
		if (err == nil) != c.ok {
			t.Errorf("%q: err %v", c.in, err)
			continue
		}
		if c.ok && (d.Today != c.today || !d.From.Equal(c.from) || d.To.Sub(d.From) != 24*time.Hour) {
			t.Errorf("%q: %+v", c.in, d)
		}
	}
}

func TestPickSlow(t *testing.T) {
	peak := map[string]float64{"a": 12, "b": 4, "c": 9, "d": 30}
	norm := map[string]float64{"a": 3, "c": 6, "d": 2}
	got := pickSlow(peak, norm, 5, 2)
	// b under the floor; c only 1.5x its normal; d with no... d has a normal and is 15x.
	if len(got) != 2 || got[0].Key != "d" || got[1].Key != "a" || !got[0].HasNormal {
		t.Errorf("pickSlow: %+v", got)
	}
	if got := pickSlow(map[string]float64{"x": 6}, nil, 5, 2); len(got) != 1 || got[0].HasNormal {
		t.Errorf("no normal: the floor alone: %+v", got)
	}
}

func TestGrowth7d(t *testing.T) {
	day := 86400.0
	var h [][2]float64
	for i := 0; i < 30; i++ {
		h = append(h, [2]float64{float64(i) * day, float64(i) * 10})
	}
	if g, ok := growth7d(h); !ok || g != 70 {
		t.Errorf("30 days at 10/day: %v %v", g, ok)
	}
	if g, ok := growth7d(h[:3]); !ok || g != 20 {
		t.Errorf("3 days: %v %v", g, ok)
	}
	if _, ok := growth7d(h[:1]); ok {
		t.Error("one point has no growth")
	}
}

func f64(v float64) *float64 { return &v }

func reportFixture() *reportIn {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	day := reportDay{Date: "2026-12-07", From: now.Add(-24 * time.Hour), To: now, Today: true}
	return &reportIn{
		day: day,
		fresh: &freshnessResp{Sources: []SourceAge{
			{Type: "unisphere", Label: "Unisphere", Name: "unis04", Stale: true}, {Type: "aria", Label: "Aria", Name: "aria1", LastSuccess: new(int64)}}},
		est: &Estate{SlowTotal: 7,
			Groups: []GroupHealth{{Array: "000197900412", Name: "SG_ORA_PROD", Measure: Measure{f64(14), f64(2)}, IOPS: f64(9000)}},
			Slow:   []SlowVM{{VC: "vc1", Name: "ora01", Host: "esx01", Measure: Measure{f64(15), f64(2)}, Cause: "group:000197900412/SG_ORA_PROD"}},
			Causes: []Cause{{Key: "group:000197900412/SG_ORA_PROD", Kind: "group", Group: "SG_ORA_PROD"}}},
		peaks: &slowPeaks{Groups: []slowPeak{{Key: "000197900412/SG_ORA_PROD", Peak: 16, Normal: 2, HasNormal: true}},
			VMs: []slowPeak{{Key: "vc1/ora01", Peak: 18}}, VMInfo: map[string]topology.VMStorage{"vc1/ora01": {VC: "vc1", Name: "ora01", Host: "esx01"}}},
		cong: &congestionResp{Culprits: 1, Victims: 2, Ports: []CongestedPort{
			{Switch: "mds-a1", Port: "fc1/5", Role: "culprit", Cause: "slow-drain", Attached: "esx07", Host: "vc1/esx07", TxWaitPct: 4},
			{Switch: "mds-a1", Port: "fc1/9", Role: "victim", Cause: "victim"}}},
		optics: &opticsResp{Weak: 1, Dropping: 1, Total: 50, Ports: []OpticPort{
			{Switch: "mds-b1", Port: "fc2/1", State: "weak", RxDBm: -11.2, RxMargin: -1.1}, {Switch: "mds-b1", Port: "fc2/2", State: "dropping"}}},
		sh: &switchHealthResp{FailChecks: 1, WarnChecks: 2, Switches: []SwitchHealth{
			{Switch: "mds-a2", Checks: []mds.Check{{Name: "cores", Title: "Core files", State: "fail", Reason: "2 core files"}, {Name: "cpu", State: "pass"}}}}},
		fab: &FabricHealth{Problems: []ProblemPort{{Switch: "mds-a1", Fabric: "A", Port: "fc1/3", State: portDown, Attached: "esx09"},
			{Switch: "mds-a1", Port: "fc1/4", State: portErrors}}},
		checks: []topology.CheckResult{{Check: topology.Check{ID: "host_one_fabric", Title: "Host reaches one fabric only", Severity: "crit"}, Ran: true},
			{Check: topology.Check{ID: "zone_dup", Title: "Duplicate zone", Severity: "info"}, Ran: true}},
		findings: []topology.Finding{
			{Check: "zone_dup", Object: "z1", FirstSeen: "2026-11-01T00:00:00Z"},
			{Check: "host_one_fabric", Object: "vc1/esx01", FirstSeen: "2026-12-07T03:00:00Z", Refs: []string{"host:vc1/esx01"}},
			{Check: "host_one_fabric", Object: "vc1/esx02", FirstSeen: "2026-12-01T03:00:00Z"},
			{Check: "zone_dup", Object: "ignored", FirstSeen: "2026-12-07T03:00:00Z"}},
		ignores: []config.CheckIgnore{{Check: "zone_dup", Object: "ignored"}},
		repl: &replSet{SRDF: ReplCount{Total: 8, Crit: 1}, SnapMirror: ReplCount{Total: 8, Warn: 1}, Items: []ReplItem{
			{Kind: "srdf", Severity: "crit", System: "0412", Object: "SG_EXCH_02", Problem: "suspended"},
			{Kind: "snapmirror", Severity: "warn", System: "ntap1", Object: "svm:vol", Problem: "late"},
			{Kind: "srdf", Severity: "ok", Object: "SG_OK"}}},
		capa: &capacityResp{Pools: []Pool{
			{Platform: "powermax", Array: "0412", Name: "SRP_1", Used: 80 << 40, Total: 100 << 40, GrowthPerDay: 1 << 40, DaysLeft: f64(20),
				History: [][2]float64{{0, 70 << 40}, {7 * 86400, 80 << 40}}},
			{Platform: "ontap", Array: "ntap1", Name: "aggr1", Used: 10 << 40, Total: 100 << 40, DaysLeft: f64(400)},
			{Platform: "powerflex", Array: "pf1", Name: "pool1", Used: 50 << 40, Total: 100 << 40, DaysLeft: f64(60),
				History: [][2]float64{{0, 48 << 40}, {86400, 50 << 40}}}}},
		idle: &idleSet{Totals: map[string]IdleTotal{"powermax": {Count: 1, Bytes: 6 << 40}, "netapp": {Count: 1, Bytes: 1 << 40}},
			Rows: []IdleItem{{Platform: "netapp", Name: "lun1", SizeBytes: 1 << 40}, {Platform: "powermax", Name: "SG_MIGR_2023", SizeBytes: 6 << 40, Users: []string{"esx01"}}}},
		changes: &topology.ChangePage{Total: 3, Kinds: map[string]int{"zone": 2, "login": 1},
			Rows: []topology.Change{{At: "2026-12-07T10:00:00Z", Kind: "zone", Action: "added", Object: "z9"}}},
	}
}

func repSection(r *Report, id string) ReportSection {
	for _, s := range r.Sections {
		if s.ID == id {
			return s
		}
	}
	return ReportSection{}
}

func repCount(s ReportSection, label string) float64 {
	for _, c := range s.Counts {
		if c.Label == label {
			return c.N
		}
	}
	return -1
}

func TestBuildReport(t *testing.T) {
	in := reportFixture()
	r := buildReport(in, in.day.To)
	if r.Fresh != 1 || len(r.Stale) != 1 || r.Stale[0] != "Unisphere unis04" || len(r.Unreported) != 0 {
		t.Errorf("freshness: %d fresh, stale %v, unreported %v", r.Fresh, r.Stale, r.Unreported)
	}
	// A source with no pull recorded is never counted fresh.
	in2 := reportFixture()
	in2.fresh.Sources = append(in2.fresh.Sources[1:], SourceAge{Type: "mds", Label: "MDS", Name: "mds-a1"})
	r2 := buildReport(in2, in2.day.To)
	if r2.Fresh != 1 || len(r2.Unreported) != 1 || !strings.Contains(r2.Markdown(), "1 fresh, 1 not reported yet (MDS mds-a1)") {
		t.Errorf("unreported: %d fresh %v\n%s", r2.Fresh, r2.Unreported, r2.Markdown())
	}
	for _, c := range []struct {
		sec, label string
		n          float64
	}{
		{"slow", "Storage groups slow now", 1},
		{"slow", "VMs slow now", 7},
		{"slow", "VMs slow in the last 24 h", 1},
		{"fabric", "Congestion culprits", 1},
		{"fabric", "Weak or failing optics", 1},
		{"fabric", "Optics dropping", 1},
		{"fabric", "Switch health checks failing", 1},
		{"fabric", "Ports down", 1},
		{"checks", "New findings in the last 24 h", 1},
		{"checks", "Open findings", 3},
		{"checks", "Critical findings", 2},
		{"replication", "Replication critical", 1},
		{"replication", "Replication warnings", 1},
		{"capacity", "Pools full within 30 days", 1},
		{"capacity", "Pools full within 90 days", 2}, // cumulative: the 30-day pool too (WP8 F6)
		{"fabric", "Optics to look at", 2},
		{"reclaim", "Idle 30 days", 7 * 1024},
		{"changes", "Changes", 3},
	} {
		if got := repCount(repSection(r, c.sec), c.label); got != c.n {
			t.Errorf("%s %q: %v, want %v", c.sec, c.label, got, c.n)
		}
	}
	// Headline: now counts and the problem total (crit and warn headline counts).
	if r.Problems != 11 {
		t.Errorf("problems %d, headline %+v", r.Problems, r.Headline)
	}
	chk := repSection(r, "checks").Tables[0]
	if chk.Rows[0][2] != "vc1/esx01" || !strings.Contains(chk.Rows[0][0], "new") || chk.Total != 3 {
		t.Errorf("checks: new first, ignored left out: %+v", chk)
	}
	if chk.Links[0] != "/checks?open=host_one_fabric" || chk.ObjectLinks[0] != "/hosts/vc1/esx01" || chk.ObjectLinks[1] != "" {
		t.Errorf("checks links: %v objects %v", chk.Links, chk.ObjectLinks)
	}
	for _, c := range []struct {
		c    Cause
		want string
	}{
		{Cause{Kind: "group", Array: "000197900412", Group: "SG_ORA_PROD"}, "/o/pmax-sg?array=000197900412&sg=SG_ORA_PROD"},
		{Cause{Kind: "director", Array: "000197900412"}, "/arrays/000197900412?platform=powermax&tab=frontend"},
		{Cause{Kind: "director", Array: "000197900412", Items: []string{"FA-1D"}}, "/o/pmax-director?array=000197900412&director=FA-1D"},
		// A UCS FI cause opens the FI, not /arrays/ucs-dc19 (not found).
		{Cause{Kind: "fi", Array: "ucs-dc19", Group: "B"}, "/fabric/fi/ucs-dc19/B"},
		{Cause{Kind: "aggr", Array: "ntap-01", Group: "aggr1_03"}, "/o/netapp-aggr?aggr=aggr1_03&cluster=ntap-01"},
		{Cause{Kind: "pool", Array: "pflex-dc1", Group: "SP_ESX"}, "/o/pflex-pool?pool=SP_ESX&system=pflex-dc1"},
		{Cause{Kind: "fabric", Group: "slow-drain"}, "/congestion"},
	} {
		if tb, ok := causesTable(&Estate{Causes: []Cause{c.c}}); !ok || tb.Links[0] != c.want {
			t.Errorf("cause %+v: links %v, want %s", c.c, tb.Links, c.want)
		}
	}
	if fab := repSection(r, "fabric"); len(fab.Tables) != 4 || fab.Tables[0].Links[0] != "/hosts/vc1/esx07" {
		t.Errorf("fabric tables: %+v", fab.Tables)
	}
	capa := repSection(r, "capacity")
	if capa.Tables[0].Rows[0][0] != "PowerMax 0412 SRP_1" || capa.Tables[1].Rows[0][1] != "+10.0 TB" || capa.Tables[1].Total != 2 {
		t.Errorf("capacity: %+v", capa.Tables)
	}
	if rc := repSection(r, "reclaim"); rc.Tables[0].Rows[0][2] != "SG_MIGR_2023" || !strings.Contains(rc.Summary, "7.0 TB in 2 objects") {
		t.Errorf("reclaim: %+v", rc)
	}
	if rp := repSection(r, "replication"); rp.Tables[0].Total != 2 {
		t.Errorf("replication: %+v", rp.Tables)
	}
	md := r.Markdown()
	for _, want := range []string{"# SANset daily report, 2026-12-07", "Sources: 1 fresh, 1 stale (Unisphere unis04)", "## Fabric",
		"| mds-a2 | Core files | 2 core files |", "SG_EXCH_02", "Congestion culprits: 1 **crit**",
		"| ora01 | vc1 · esx01 | 15.0 ms"} { // VM names repeat across vCenters: the printed report names it
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	// Slow now and slow in the last 24 h: one row for ora01, not the same rows twice (WP8 F18).
	if n := strings.Count(md, "| ora01 |"); n != 1 {
		t.Errorf("ora01 in %d VM tables, want 1:\n%s", n, md)
	}
}

func TestBuildReportPastDayAndErrors(t *testing.T) {
	in := reportFixture()
	in.day = reportDay{Date: "2026-12-01", From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	in.peaks = nil
	in.peakEr = errors.New("vm down")
	r := buildReport(in, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC))
	for _, id := range []string{"fabric", "replication", "capacity", "reclaim"} {
		if s := repSection(r, id); !s.OnlyToday || !strings.HasPrefix(s.Summary, "Only today") {
			t.Errorf("%s on a past day: %+v", id, s)
		}
	}
	if r.FreshNote == "" || len(r.Stale) != 0 {
		t.Errorf("freshness on a past day: %q %v", r.FreshNote, r.Stale)
	}
	if s := repSection(r, "slow"); !strings.Contains(s.Note, "vm down") || repCount(s, "VMs slow now") != -1 {
		t.Errorf("slow on a past day: %+v", s)
	}
	// Only the finding first seen on Dec 1 that day.
	if s := repSection(r, "checks"); repCount(s, "New findings that day, still open") != 1 || s.Tables[0].Rows[0][2] != "vc1/esx02" {
		t.Errorf("checks on a past day: %+v", s)
	}
	if strings.Contains(r.Markdown(), "| mds-a2") {
		t.Error("past-day markdown lists fabric rows")
	}
}

// A browser in Israel picks a day: the report covers that local day, 23 or
// 25 hours on a DST change, and the local "today" is never in the future for
// a server in UTC.
func TestParseReportDayZone(t *testing.T) {
	jer := reportZone("Asia/Jerusalem")
	if jer.String() != "Asia/Jerusalem" {
		t.Fatalf("zone not loaded: %v", jer)
	}
	if reportZone("Mars/Base") != time.Local || reportZone("") != time.Local {
		t.Fatal("bad zone must fall back to the server's")
	}
	// 00:30 on Dec 9 in Israel is still Dec 8 in UTC.
	now := time.Date(2026, 12, 8, 22, 30, 0, 0, time.UTC).In(jer)
	for _, c := range []struct {
		in        string
		today, ok bool
		from      time.Time
		hours     float64
	}{
		{"2026-12-09", true, true, now.Add(-24 * time.Hour), 24},
		{"2026-12-08", false, true, time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC), 24},
		{"2026-10-25", false, true, time.Date(2026, 10, 24, 21, 0, 0, 0, time.UTC), 25}, // clocks back
		{"2026-12-10", false, false, time.Time{}, 0},
	} {
		d, err := parseReportDay(c.in, now)
		if (err == nil) != c.ok {
			t.Errorf("%q: err %v", c.in, err)
			continue
		}
		if !c.ok {
			continue
		}
		if d.Today != c.today || !d.From.Equal(c.from) || d.To.Sub(d.From).Hours() != c.hours {
			t.Errorf("%q: today %v from %v hours %v", c.in, d.Today, d.From.UTC(), d.To.Sub(d.From).Hours())
		}
		if !c.today && d.Zone != "Asia/Jerusalem" {
			t.Errorf("%q: zone %q, want it in the cache key", c.in, d.Zone)
		}
	}
}

func TestSizeTextPB(t *testing.T) {
	for _, c := range []struct {
		b    float64
		want string
	}{
		{512 << 20, "0.5 GB"},
		{300 << 30, "300 GB"},
		{181 << 40, "181.0 TB"},
		{3.5 * (1 << 50), "3.5 PB"}, // the estate's total, not "3584.0 TB"
	} {
		if got := sizeText(c.b); got != c.want {
			t.Errorf("sizeText(%v) = %q, want %q", c.b, got, c.want)
		}
	}
}

// A source that never answered is not "fresh" (the headline said "All 45 sources fresh" with no
// pull recorded at all), and a capped slow-VM count reads "500+", not a plain 500.
func TestReportUnreportedSourcesAndCappedSlow(t *testing.T) {
	in := reportFixture()
	last := int64(1)
	in.fresh = &freshnessResp{Sources: []SourceAge{
		{Type: "aria", Name: "aria-1", Label: "Aria", LastSuccess: &last},
		{Type: "mds", Name: "mds-a01", Label: "MDS"},
		{Type: "kuparashit", Name: "/var/lib/sanset/inventory/kuparashit", Label: "vCenter exports", LastSuccess: &last, Stale: true},
	}}
	in.est.SlowTotal, in.est.SlowCapped = 500, true
	r := buildReport(in, in.day.To)
	if r.Fresh != 1 || len(r.Unreported) != 1 || len(r.Stale) != 1 || r.Stale[0] != "vCenter exports topology build" {
		t.Errorf("fresh %d unreported %v stale %v", r.Fresh, r.Unreported, r.Stale)
	}
	if md := r.Markdown(); strings.Contains(md, "all 1 fresh") {
		t.Errorf("markdown says all fresh:\n%s", md)
	}
	if c := vmsSlowNow(in.est); c.Text != "500+" {
		t.Errorf("capped slow count text %q", c.Text)
	}
}

// History that starts inside the day: "no changes" says since when, not a bare "No changes recorded."
func TestReportChangesHistoryStart(t *testing.T) {
	in := reportFixture()
	start := in.day.To.Add(-2 * time.Hour).UTC()
	in.changes = &topology.ChangePage{From: start.Format(time.RFC3339), Kinds: map[string]int{}}
	s := repSection(buildReport(in, in.day.To), "changes")
	if want := "No changes since " + start.Local().Format("Jan 2 15:04 MST") + ", when change history starts"; !strings.HasPrefix(s.Summary, want) {
		t.Errorf("summary %q, want prefix %q", s.Summary, want)
	}
	in.changes.From = in.day.From.Add(-time.Hour).UTC().Format(time.RFC3339)
	if s := repSection(buildReport(in, in.day.To), "changes"); s.Summary != "No changes recorded." {
		t.Errorf("older history: %q", s.Summary)
	}
}

func TestEstateState(t *testing.T) {
	for _, c := range []struct {
		e    *Estate
		want string
	}{
		{nil, ""},
		{&Estate{ArraysNotIn: []string{"PowerMax", "PowerFlex"}}, "calm/PowerMax,PowerFlex"},
		{&Estate{StorageCauses: 7}, "busy/"},
		{&Estate{Causes: []Cause{{Kind: "host"}}, ArraysNotIn: []string{"NetApp"}}, "busy/NetApp"},
	} {
		if got := estateState(c.e); got != c.want {
			t.Errorf("estateState(%+v) = %q, want %q", c.e, got, c.want)
		}
	}
}

func TestLowerFirstKeepsNames(t *testing.T) {
	for in, want := range map[string]string{"Storage groups slow": "storage groups slow", "VMs slow now": "VMs slow now", "PowerFlex volumes slow now": "PowerFlex volumes slow now", "NetApp volumes slow": "NetApp volumes slow", "Pools full": "pools full"} {
		if got := lowerFirst(in); got != want {
			t.Errorf("lowerFirst(%q) = %q, want %q", in, got, want)
		}
	}
}
