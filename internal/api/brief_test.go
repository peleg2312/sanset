package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestSpans(t *testing.T) {
	bad := func(v float64) bool { return v >= 5 }
	pts := func(vs ...float64) [][2]float64 {
		var out [][2]float64
		for i, v := range vs {
			out = append(out, [2]float64{float64(i * 600), v})
		}
		return out
	}
	end := float64(5 * 600)
	for _, tc := range []struct {
		name string
		in   [][2]float64
		want []span
	}{
		{"none", pts(1, 2, 3, 1, 1, 1), nil},
		{"one fixed", pts(1, 6, 8, 1, 1, 1), []span{{Start: 600, End: 1200, Worst: 8}}},
		{"open at the end", pts(1, 1, 1, 1, 7, 6), []span{{Start: 2400, End: 3000, Worst: 7, Open: true}}},
		{"two", pts(6, 1, 9, 1, 1, 1), []span{{Start: 0, End: 0, Worst: 6}, {Start: 1200, End: 1200, Worst: 9}}},
		{"gap ends a span", [][2]float64{{0, 6}, {600, 6}, {2400, 6}}, []span{{Start: 0, End: 600, Worst: 6}, {Start: 2400, End: 2400, Worst: 6, Open: true}}},
	} {
		got := spans(tc.in, 600, end, bad)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %+v", tc.name, got)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: %d = %+v, want %+v", tc.name, i, got[i], tc.want[i])
			}
		}
	}
}

func TestBuildBrief(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	from := now.Add(-12 * time.Hour)
	days := 12.0
	last := now.Add(-3 * time.Hour).Unix()
	mdsLast := now.Add(-2 * time.Minute).Unix() // fresh now
	at := func(h float64) float64 { return float64(now.Add(time.Duration(h * float64(time.Hour))).Unix()) }
	in := &briefIn{from: from, to: now,
		est: &Estate{Causes: []Cause{
			{Kind: "director", Array: "0412", Members: []string{"SG_A"}, Count: 40, VMsOn: 300},
			{Kind: "host", Host: "esx1", Count: 1},
		}},
		groups: map[string][]span{
			"0412/SG_A": {{Start: at(-1), End: at(0), Worst: 30, Open: true}},
			"0500/SG_B": {{Start: at(-6), End: at(-5), Worst: 12}},
			"0600/SG_1": {{Start: at(-4), End: at(-3), Worst: 9}},
			"0600/SG_2": {{Start: at(-4.5), End: at(-3), Worst: 11}},
			"0600/SG_3": {{Start: at(-4), End: at(-2), Worst: 8}},
		},
		fresh: &freshnessResp{Sources: []SourceAge{{Type: "unisphere", Name: "unis04", Label: "Unisphere", Stale: true, LastSuccess: &last}, {Type: "mds", Name: "mds-a1", Label: "MDS", LastSuccess: &mdsLast}}},
		srcGaps: map[string][]span{
			"mds/mds-a1":       {{Start: at(-7), End: at(-6.5)}},
			"unisphere/unis04": {{Start: at(-3), End: at(0), Open: true}},
		},
		srcLabel: map[string]string{"mds/mds-a1": "MDS mds-a1"},
		capa:     &capacityResp{Pools: []Pool{{Platform: "powermax", Array: "0412", Name: "SRP_1", Used: 90, Total: 100, DaysLeft: &days}}},
		checks:   []topology.CheckResult{{Check: topology.Check{ID: "one_fabric", Title: "Host reaches one fabric only", Severity: "crit"}}},
		findings: []topology.Finding{
			{Check: "one_fabric", Object: "esx7", FirstSeen: now.Add(-2 * time.Hour).Format(time.RFC3339)},
			{Check: "one_fabric", Object: "esx8", FirstSeen: now.Add(-48 * time.Hour).Format(time.RFC3339)}, // old: not new
		},
		chgErr: errors.New("boom"),
	}
	b := buildBrief(in, 12, now)
	if len(b.Broke) != 3 || !b.Broke[0].Open || b.Broke[0].Start == nil || b.Broke[0].Start.Unix() != int64(at(-1)) ||
		!strings.Contains(b.Broke[0].Text, "40 VMs slow") {
		t.Fatalf("broke: %+v", b.Broke)
	}
	// fixed ones by start: SG_B (-6 h) first, then the three 0600 groups as one line.
	if b.Broke[1].Open || !strings.Contains(b.Broke[1].Text, "SG_B") || !strings.HasPrefix(b.Broke[2].Text, "3 storage groups slow on PowerMax 0600") ||
		b.Broke[2].Start.Unix() != int64(at(-4.5)) || b.Broke[2].End.Unix() != int64(at(-2))+600 {
		t.Errorf("fixed: %+v", b.Broke[1:])
	}
	if len(b.Stale) != 2 || !b.Stale[0].Open || b.Stale[1].Open || b.Stale[1].Text != "MDS mds-a1 was stale" {
		t.Errorf("stale: %+v", b.Stale)
	}
	if len(b.Runway) != 1 || len(b.Checks) != 1 || b.ChecksN != 1 || b.Checks[0].Text != "Host reaches one fabric only: esx7" {
		t.Errorf("runway %+v checks %+v", b.Runway, b.Checks)
	}
	if len(b.Todo) != 3 || !strings.HasPrefix(b.Todo[0].Text, "Fix busy FE directors") || !strings.HasPrefix(b.Todo[1].Text, "Get Unisphere unis04") ||
		!strings.HasPrefix(b.Todo[2].Text, "Add space") {
		t.Errorf("todo: %+v", b.Todo)
	}
	if b.Headline != "1 root cause open now, 2 fixed overnight. 1 pool full within 30 days. 1 new finding. 1 source stale now." {
		t.Errorf("headline: %q", b.Headline)
	}
	if len(b.Notes) != 1 || !strings.Contains(b.Notes[0], "boom") {
		t.Errorf("notes: %v", b.Notes)
	}
	md := b.Markdown()
	for _, w := range []string{"## To do today", "still open", ", fixed", "Not read: Changes: boom"} {
		if !strings.Contains(md, w) {
			t.Errorf("markdown lacks %q:\n%s", w, md)
		}
	}
	quiet := buildBrief(&briefIn{from: from, to: now, est: &Estate{}, capa: &capacityResp{}, changes: &topology.ChangePage{}}, 12, now)
	if quiet.Headline != "Quiet night: nothing broke." || len(quiet.Todo) != 1 || quiet.Todo[0].Level != "ok" {
		t.Errorf("quiet: %+v", quiet)
	}
}

func TestAskOvernight(t *testing.T) {
	s := &Server{Snaps: &Snapshots{}}
	s.Handler()
	var asked string
	run := func(_ context.Context, name string, _ map[string]any) (string, bool) {
		asked = name
		return "# Since yesterday", false
	}
	for _, q := range []string{"What happened overnight?", "did anything go wrong last night", "since yesterday"} {
		asked = ""
		out := s.askPlain(context.Background(), q, run)
		if asked != "morning_brief" || out.Answer != "# Since yesterday" {
			t.Errorf("%q: tool %q, answer %q", q, asked, out.Answer)
		}
	}
}

// A bad day: the brief lists a few causes but counts them all, each line opens the
// cause's own page (not Home), check findings open /checks?open=, long change details are cut.
func TestBriefBadDayCountsAndLinks(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	var causes []Cause
	for i := range 30 {
		causes = append(causes, Cause{Kind: "array", Key: "array:" + string(rune('a'+i%26)) + "x", Array: "000120000001", Count: 30 - i})
	}
	causes = append(causes, Cause{Kind: "aggr", Key: "aggr:ntap-1/a1", Array: "ntap-1", Group: "a1"}, Cause{Kind: "host", Host: "esx1", Count: 4})
	long := "496 appeared: " + strings.Repeat("db00001, ", 60)
	in := &briefIn{from: now.Add(-12 * time.Hour), to: now,
		est:      &Estate{Causes: causes, StorageCauses: 43},
		checks:   []topology.CheckResult{{Check: topology.Check{ID: "vm_one_fabric", Title: "VM with storage on one fabric only", Severity: "crit"}}},
		changes:  &topology.ChangePage{Rows: []topology.Change{{Kind: "problem", Action: "appeared", Object: "VM on one fabric only", Detail: "VM on one fabric only: " + long, At: now.Add(-time.Hour).Format(time.RFC3339)}}, Total: 1},
		capa:     &capacityResp{},
		fresh:    &freshnessResp{},
		groups:   map[string][]span{},
		ignored:  func(topology.Finding) bool { return false },
		findings: []topology.Finding{{Check: "vm_one_fabric", Object: "vc01/db1", FirstSeen: now.Add(-time.Hour).Format(time.RFC3339)}},
	}
	for i := range 1200 {
		in.findings = append(in.findings, topology.Finding{Check: "vm_one_fabric", Object: "vc01/x" + strings.Repeat("y", i%7) + string(rune('a'+i%26)), FirstSeen: now.Add(-time.Hour).Format(time.RFC3339)})
	}
	b := buildBrief(in, 12, now)
	if b.BrokeN != 43 || !strings.HasPrefix(b.Headline, "43 root causes open now.") {
		t.Errorf("open count: BrokeN %d, headline %q", b.BrokeN, b.Headline)
	}
	if !strings.Contains(b.Headline, "1,201 new findings") {
		t.Errorf("thousands not separated: %q", b.Headline)
	}
	if len(b.Broke) > briefMaxRows*2 {
		t.Errorf("broke not cut: %d", len(b.Broke))
	}
	if got := b.Broke[0].Link; got != "/vms?slow=1&cause=array%3Aax" {
		t.Errorf("open cause link %q", got)
	}
	for _, it := range b.Broke {
		if it.Link == "/" || it.Link == "" {
			t.Errorf("%q links to Home", it.Text)
		}
	}
	if got := b.Checks[0].Link; got != "/checks?open=vm_one_fabric" {
		t.Errorf("check link %q (the UI has no /checks/<id> route)", got)
	}
	c := b.Changes[0]
	if c.Link != "/history?since=12h" || len([]rune(c.Text)) > 160 || !strings.HasSuffix(c.Text, "…)") || strings.Count(c.Text, "VM on one fabric only") != 1 {
		t.Errorf("change line %q -> %s", c.Text, c.Link)
	}
	for _, tc := range []struct {
		c    Cause
		want string
	}{
		{Cause{Kind: "aggr", Array: "ntap-1", Group: "a1"}, "/o/netapp-aggr?aggr=a1&cluster=ntap-1"},
		{Cause{Kind: "aggr", Array: "ntap-1", Group: "a1", Objects: 1, Members: []string{"svm1/vol_q"}}, "/o/netapp-volume?cluster=ntap-1&svm=svm1&volume=vol_q"},
		{Cause{Kind: "aggr", Array: "ntap-1"}, "/heatmap?platform=ontap&array=ntap-1"},
		{Cause{Kind: "pool", Array: "pf 1"}, "/heatmap?platform=powerflex&array=pf+1"},
		{Cause{Kind: "director", Array: "0412"}, "/neighbours"},
		{Cause{Kind: "array", Array: "0412"}, "/luns?slow=1&array=0412"},
		{Cause{Kind: "group", Array: "0412", Group: "SG_A"}, "/o/pmax-sg?array=0412&sg=SG_A"},
		{Cause{Kind: "fabric"}, "/congestion"},
		{Cause{Kind: "writepend", Array: "0702"}, "/luns?slow=1&array=0702"},
		{Cause{Kind: "srdf", Array: "0412", Group: "11"}, "/replication"},
	} {
		if got := causeLink(tc.c); got != tc.want {
			t.Errorf("causeLink(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

func TestSrcLabel(t *testing.T) {
	for _, tc := range []struct{ label, name, want string }{
		{"Unisphere", "unis02", "Unisphere unis02"},
		{"vCenter exports", "/var/lib/sanset/inventory/kuparashit", "vCenter exports topology build"},
		{"", "aria-1", "aria-1"},
	} {
		if got := srcLabel(tc.label, tc.name); got != tc.want {
			t.Errorf("srcLabel(%q, %q) = %q, want %q", tc.label, tc.name, got, tc.want)
		}
	}
}

// A source that never answered is named so, not "stale" or "answered".
func TestBriefNeverAnswered(t *testing.T) {
	in := &briefIn{fresh: &freshnessResp{Sources: []SourceAge{{Type: "powerflex", Label: "PowerFlex gateway", Name: "pflex-02", Stale: true}}}}
	got := briefStale(in)
	if len(got) != 1 || got[0].Text != "PowerFlex gateway pflex-02 has never answered" || got[0].Start != nil {
		t.Errorf("%+v", got)
	}
}

// A source with no pull yet is listed (not "Every source answered"), but is no stale alarm.
func TestBriefNotReportedYet(t *testing.T) {
	in := &briefIn{fresh: &freshnessResp{Sources: []SourceAge{{Type: "aria", Name: "aria-1"}}}}
	b := &Brief{Stale: briefStale(in)}
	if len(b.Stale) != 1 || b.Stale[0].Text != "aria-1 has not reported yet" || b.Stale[0].Level != "warn" {
		t.Fatalf("%+v", b.Stale)
	}
	for _, it := range briefTodoList(b) {
		if strings.Contains(it.Text, "aria-1") {
			t.Errorf("to do for a source still starting: %q", it.Text)
		}
	}
}

// Write pending and SRDF/S rows open now cover their groups: no lone group lines.
func TestBriefWriteOnlyCauses(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	at := func(h float64) float64 { return float64(now.Add(time.Duration(h * float64(time.Hour))).Unix()) }
	wp, rt := 82.0, 4.2
	in := &briefIn{from: now.Add(-12 * time.Hour), to: now,
		est: &Estate{Causes: []Cause{
			{Kind: "writepend", Array: "0702", Pending: &wp, Members: []string{"SG_W1", "SG_W2"}, Count: 30},
			{Kind: "srdf", Array: "0412", Group: "11", Remote: "0999", RDFTime: &rt, Members: []string{"SG_S"}, Count: 4},
		}},
		groups: map[string][]span{
			"0702/SG_W1": {{Start: at(-2), End: at(-1.5), Worst: 9}, {Start: at(-1), End: at(0), Worst: 9, Open: true}},
			"0702/SG_W2": {{Start: at(-3), End: at(-2.5), Worst: 9}},
			"0412/SG_S":  {{Start: at(-5), End: at(-4), Worst: 7}},
		},
	}
	b := buildBrief(in, 12, now)
	if len(b.Broke) != 2 || b.Broke[0].Text != "PowerMax 0702 cache write pending 82%, writes slow, 30 VMs slow" ||
		b.Broke[1].Text != "SRDF/S RDF group 11 on PowerMax 0412 to 0999, remote write time 4.2 ms, 4 VMs slow" {
		t.Fatalf("broke: %+v", b.Broke)
	}
}

// Many sources with no pull recorded (a fresh install, or no vmagent scraping
// the collector) are one line, after the stale ones; the count is kept.
func TestBriefNotReportedFolds(t *testing.T) {
	last := int64(1_700_000_000)
	srcs := []SourceAge{{Type: "unisphere", Name: "unis04", Label: "Unisphere", Stale: true, LastSuccess: &last}}
	for i := range 45 {
		srcs = append(srcs, SourceAge{Type: "mds", Label: "MDS", Name: fmt.Sprintf("mds-%02d", i)})
	}
	got, n := briefStaleN(&briefIn{fresh: &freshnessResp{Sources: srcs}})
	if n != 2 || len(got) != 2 || got[0].Text != "Unisphere unis04 stale" || got[1].Text != "45 sources have not reported yet" ||
		got[1].Level != "warn" || got[1].Link != "/sources?status=unknown" {
		t.Fatalf("%d %+v", n, got)
	}
	// Two still name themselves.
	got, n = briefStaleN(&briefIn{fresh: &freshnessResp{Sources: srcs[:3]}})
	if n != 3 || got[1].Text != "MDS mds-00 has not reported yet" || got[2].Text != "MDS mds-01 has not reported yet" {
		t.Fatalf("%d %+v", n, got)
	}
}

func TestRunwayHeadline(t *testing.T) {
	full := BriefItem{Text: "powerflex pflex-04 pool SP-SSD-1 is full (97% used)"}
	soon := BriefItem{Text: "powermax 000120000001 pool SRP_1 full in 12 days (88% used)"}
	for _, c := range []struct {
		in   []BriefItem
		want string
	}{
		{nil, ""},
		{[]BriefItem{full, full}, "2 pools full now."},
		{[]BriefItem{soon}, "1 pool full within 30 days."},
		{[]BriefItem{full, soon, soon}, "1 pool full now.|2 pools full within 30 days."},
	} {
		if got := strings.Join(runwayHeadline(c.in), "|"); got != c.want {
			t.Errorf("runwayHeadline = %q, want %q", got, c.want)
		}
	}
}

// A bad month for contracts (40 switches and arrays ending) is a short list
// with a count; a flaky source with many gaps is one line.
func TestBriefStaysShort(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	in := &briefIn{from: now.Add(-12 * time.Hour), to: now,
		srcGaps:  map[string][]span{"aria/aria-1": {}},
		srcLabel: map[string]string{"aria/aria-1": "Aria aria-1"}}
	for i := 0; i < 12; i++ {
		s := float64(now.Add(-time.Duration(11-i) * time.Hour).Unix())
		in.srcGaps["aria/aria-1"] = append(in.srcGaps["aria/aria-1"], span{Start: s, End: s + 300})
	}
	for i := 0; i < 40; i++ {
		in.expiring = append(in.expiring, ExpiryItem{Kind: "support", Name: fmt.Sprintf("array-%d", i), DaysLeft: 20, Level: "warn", Ends: now.AddDate(0, 0, 20)})
	}
	b := buildBrief(in, 12, now)
	if len(b.Stale) != 1 || !strings.Contains(b.Stale[0].Text, "12 times") {
		t.Errorf("stale: %+v", b.Stale)
	}
	if len(b.Expiring) > briefMaxRows || b.ExpiringN != 40 || !strings.Contains(b.Expiring[len(b.Expiring)-1].Text, "more") {
		t.Errorf("expiring: %d lines, N %d", len(b.Expiring), b.ExpiringN)
	}
	if !strings.Contains(b.Headline, "40 certificates or contracts") {
		t.Errorf("headline %q", b.Headline)
	}
	if md := b.Markdown(); strings.Count(md, "\n") > 40 {
		t.Errorf("markdown %d lines", strings.Count(md, "\n"))
	}
}

// Every clock in the brief's text says which zone it is in (the tests run in
// a pinned zone named "pinned", internal/testclock).
func TestBriefMarkdownNamesZone(t *testing.T) {
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	b := buildBrief(&briefIn{from: now.Add(-12 * time.Hour), to: now}, 12, now)
	if head := strings.SplitN(b.Markdown(), "\n", 2)[0]; !strings.HasSuffix(head, " pinned)") {
		t.Errorf("no zone in header: %q", head)
	}
	it := BriefItem{Start: &now, End: &now}
	if w := it.when(); !strings.HasSuffix(w, " pinned") {
		t.Errorf("when() %q", w)
	}
}
