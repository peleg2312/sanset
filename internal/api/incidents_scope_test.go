package api

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestFindingSubjects: a finding that names only its fabric (a dead zone
// entry) is not about the whole fabric; one that names a host is about the host.
func TestFindingSubjects(t *testing.T) {
	cases := []struct {
		refs     []string
		wantEl   string
		wantSubj []string
	}{
		{[]string{"fabric:A"}, "fabric:A", []string{"check:zone_member_offline"}},
		{[]string{"host:vc1/esx1", "fabric:A"}, "", []string{"host:vc1/esx1"}},
		{[]string{"host:vc1/esx1"}, "", []string{"host:vc1/esx1"}},
		{nil, "", []string{"check:zone_member_offline"}},
		{[]string{"nope:x"}, "", []string{"check:zone_member_offline"}},
	}
	for _, c := range cases {
		el, subj := findingSubjects("zone_member_offline", c.refs)
		if el != c.wantEl || !slices.Equal(subj, c.wantSubj) {
			t.Errorf("%v: got %q %v, want %q %v", c.refs, el, subj, c.wantEl, c.wantSubj)
		}
	}
}

// TestTwoOwnerFindingsStayApart: volumes with two owners on a PowerMax and a
// PowerFlex system share only their OpenShift cluster. They are two incidents,
// each about its own volume (not every VM and PV of the cluster or array).
func TestTwoOwnerFindingsStayApart(t *testing.T) {
	now := time.Date(2026, 12, 8, 17, 24, 0, 0, time.UTC)
	var obs []incidents.Signal
	for i, refs := range [][]string{
		{"lun:naa.60000970000120000001533030303031", "ocp:ocp-1", "array:000120000001"},
		{"ocp:ocp-1", "ocp:ocp-2", "pflex:pflex-02", "pfvol:pflex-02/pf02-vol0012"},
	} {
		el, subj := findingSubjects("volume_two_owners", refs)
		if want := []string{"lun:naa.60000970000120000001533030303031", "pfvol:pflex-02/pf02-vol0012"}[i]; el != "" || !slices.Equal(subj, []string{want}) {
			t.Errorf("%v: subjects %q %v, want the volume alone", refs, el, subj)
		}
		obs = append(obs, incidents.Signal{Key: "check:volume_two_owners:" + strconv.Itoa(i), Title: "two owners", Severity: "crit", Start: now,
			Element: cmp.Or(el, subj[0]), Subjects: subj, Elements: append(slices.Clone(subj), "ocp:ocp-1")})
	}
	st := &incidents.State{}
	incidents.Apply(st, now, incidents.Observation{Full: map[string][]incidents.Signal{incidents.SrcCheck: obs}}, incidents.Params{})
	if len(st.Incidents) != 2 {
		t.Fatalf("want 2 incidents (one per storage system), got %d", len(st.Incidents))
	}
}

// TestFabricFindingsStayApart: HBAs not logged in on several hosts and dead
// zone entries on the same fabric are separate incidents (shared ground
// was the whole fabric, which made one incident with every VM on it).
func TestFabricFindingsStayApart(t *testing.T) {
	now := time.Date(2026, 12, 8, 17, 24, 0, 0, time.UTC)
	sig := func(key, el string, subj, elems []string) incidents.Signal {
		return incidents.Signal{Key: key, Title: key, Severity: "warn", Start: now, Element: el, Subjects: subj, Elements: elems, Above: []string{el}}
	}
	var obs []incidents.Signal
	for _, h := range []string{"host:vc1/esx1", "host:vc2/esx9"} {
		obs = append(obs, sig("check:hba:"+h, h, []string{h}, []string{"fabric:A", "switch:mds-a01", h}))
	}
	for _, z := range []string{"A/z1", "A/z2"} {
		el, subj := findingSubjects("zone_member_offline", []string{"fabric:A"})
		obs = append(obs, sig("check:zone:"+z, el, subj, append(slices.Clone(subj), el)))
	}
	st := &incidents.State{}
	incidents.Apply(st, now, incidents.Observation{Full: map[string][]incidents.Signal{incidents.SrcCheck: obs}}, incidents.Params{})
	if len(st.Incidents) != 3 {
		for _, in := range st.Incidents {
			t.Logf("%s %s %d members", in.ID, in.Element, len(in.Members))
		}
		t.Fatalf("want 3 incidents (two hosts, the zones together), got %d", len(st.Incidents))
	}
	for _, in := range st.Incidents {
		if in.Element == "fabric:A" && len(in.Members) != 2 {
			t.Errorf("zone findings should group: %d members", len(in.Members))
		}
	}
}

// TestBlastOfBroadElement: an incident whose shared ground is a whole
// vCenter (or fabric) counts only its members' subjects, unless a member is
// about that vCenter itself.
func TestBlastOfBroadElement(t *testing.T) {
	s, err := topology.Open(fixtureDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	idx, err := s.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	v := idx.VMs[0]
	vc, host := "vcenter:"+v.VC, "host:"+v.VC+"/"+v.Host
	allVMs, _, _ := idx.Blast([]string{vc})
	hostVMs, _, _ := idx.Blast([]string{host})
	if len(hostVMs) >= len(allVMs) {
		t.Skip("fixture: one host holds every VM of the vCenter")
	}
	in := &incidents.Incident{Element: vc, Members: []incidents.Signal{{Element: host, Subjects: []string{host}}}}
	if got := blastOf(in, idx); !slices.Equal(got, []string{host}) {
		t.Errorf("host member on a vCenter element: blast over %v, want the host", got)
	}
	in.Members = append(in.Members, incidents.Signal{Element: vc, Subjects: []string{vc}})
	if got := blastOf(in, idx); !slices.Equal(got, []string{vc}) {
		t.Errorf("a member about the vCenter: blast over %v, want the vCenter", got)
	}
	in = &incidents.Incident{Element: host, Members: []incidents.Signal{{Element: "vm:" + v.VC + "/" + v.Name, Subjects: []string{"vm:" + v.VC + "/" + v.Name}}}}
	if got := blastOf(in, idx); !slices.Equal(got, []string{host}) {
		t.Errorf("narrow element: blast over %v, want the host", got)
	}
}

// TestOffNormalOutsideCauses: a busy aggregate with more slow volumes than a
// cause names (causeMembersMax) leaves none of them "outside the open
// problems": not on Home, not as an incident of its own each.
func TestOffNormalOutsideCauses(t *testing.T) {
	dm := &topology.DeviceMap{NAAggr: map[string]string{}}
	naNow := map[string]float64{}
	var off []OffNormal
	for i := range causeMembersMax + 20 {
		k := "c1/svm/vol" + strconv.Itoa(i)
		dm.NAAggr[k] = "aggr1"
		naNow[k] = 20 + float64(i)/100
		off = append(off, OffNormal{Kind: "ontap", Label: "NetApp volume", System: "c1", ID: "svm/vol" + strconv.Itoa(i), NowMs: naNow[k], NoNormal: true})
	}
	// One slow volume on a calm cluster stays outside; so does an object kind with no element.
	off = append(off, OffNormal{Kind: "ontap", Label: "NetApp volume", System: "c2", ID: "svm/lone", NowMs: 9}, OffNormal{Kind: "other", System: "x", ID: "y"})
	rc := rootCauses(rcIn{dm: dm, naNow: naNow})
	c := rc.causes["aggr:c1/aggr1"]
	if c == nil || len(c.Members) != causeMembersMax || c.Objects != causeMembersMax+20 {
		t.Fatalf("aggregate cause: %+v", c)
	}
	e := &Estate{Causes: []Cause{*c}, objCause: rc.objCause}
	got, n := outsideCauses(off, e)
	if n != 2 || got[0].System != "c2" {
		t.Fatalf("outside: %d %+v", n, got)
	}
	sigs := offNormalSignals(off, e, &pathCache{idx: &topology.Elements{}, m: map[string][]string{}})
	if len(sigs) != 1 || sigs[0].Element != "navol:c2/svm/lone" || !strings.Contains(sigs[0].Title, "svm/lone on c2") {
		t.Fatalf("signals: %+v", sigs)
	}
	// Without the full list (an estate from before), the named members still count.
	e.objCause = nil
	if _, n := outsideCauses(off, e); n != 22 {
		t.Fatalf("members only: %d outside, want 22", n)
	}
}

// TestWithSlowNow: the report's "slow in the last 24 h" holds what is slow
// now (the day's 15-minute peaks miss the minutes since the last step).
func TestWithSlowNow(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	peaks := []slowPeak{{Key: "A1/SG1", Peak: 9}}
	now := []GroupHealth{{Array: "A1", Name: "SG1", Measure: Measure{Now: f(7)}}, {Array: "A2", Name: "SG1", Measure: Measure{Now: f(12), Normal: f(1)}}, {Array: "A3", Name: "X"}}
	got := withSlowNow(slices.Clone(peaks), now)
	if len(got) != 2 || got[0].Key != "A2/SG1" || got[0].Peak != 12 || !got[0].HasNormal || got[1].Key != "A1/SG1" || got[1].Peak != 9 {
		t.Fatalf("got %+v", got)
	}
	if len(peaks) != 1 {
		t.Fatal("changed the cached peaks")
	}
}

// TestOffNormalUnderCause: objects off their normal under a root cause's
// pool, array or aggregate are that cause's doing, not incidents of their
// own; others stay. New off-normal objects wait one cycle.
func TestOffNormalUnderCause(t *testing.T) {
	p := &pathCache{idx: &topology.Elements{}, m: map[string][]string{}, ups: map[string][]string{
		"pfvol:pf15/v1":  {"pfpool:pf15/SP1", "pfsystem:pf15", "pfvol:pf15/v1"},
		"pfvol:pf15/v2":  {"pfpool:pf15/SP2", "pfsystem:pf15", "pfvol:pf15/v2"},
		"sg:A/SG_1":      {"array:A", "director:A/FA-1D", "sg:A/SG_1"},
		"navol:na/svm/v": {"aggr:na/ag1", "navol:na/svm/v", "ontap:na"},
		"navol:nb/svm/v": {"aggr:nb/ag1", "navol:nb/svm/v", "ontap:nb"},
	}}
	off := []OffNormal{
		{Kind: "pflex", Label: "PowerFlex volume", System: "pf15", ID: "v1", NowMs: 5},
		{Kind: "pflex", Label: "PowerFlex volume", System: "pf15", ID: "v2", NowMs: 5},
		{Kind: "sg", Label: "Storage group", System: "A", ID: "SG_1", NowMs: 5},
		{Kind: "ontap", Label: "NetApp volume", System: "na", ID: "svm/v", NowMs: 17},
		{Kind: "ontap", Label: "NetApp volume", System: "nb", ID: "svm/v", NowMs: 17},
	}
	e := &Estate{Causes: []Cause{{Kind: "pool", Array: "pf15", Group: "SP1"}, {Kind: "director", Array: "A", Items: []string{"FA-1D"}}, {Kind: "aggr", Array: "na"}}}
	sigs := offNormalSignals(off, e, p)
	var got []string
	for _, s := range sigs {
		got = append(got, s.Element)
	}
	if strings.Join(got, " ") != "pfvol:pf15/v2 navol:nb/svm/v" {
		t.Fatalf("outside the causes: %v", got)
	}
	if n := len(offNormalSignals(off, &Estate{}, p)); n != 5 {
		t.Fatalf("no cause: %d", n)
	}
	// settle: first seen, held back; seen again, passes; already an incident member, passes at once.
	out, next := settle(sigs, nil, nil)
	if len(out) != 0 {
		t.Fatal("new off-normal object passed at once")
	}
	if out, _ = settle(sigs, next, nil); len(out) != 2 {
		t.Fatal("second cycle held back")
	}
	if out, _ = settle(sigs, nil, map[string]bool{sigs[0].Key: true}); len(out) != 1 {
		t.Fatal("known signal held back")
	}
}

// A root cause on an array whose Unisphere is late is shown with its last
// numbers: the incident says "as of" with the time and zone, not that it is
// happening now.
func TestCauseSignalAsOfLateArray(t *testing.T) {
	at := time.Date(2026, 12, 8, 6, 5, 0, 0, time.UTC)
	e := &Estate{Causes: []Cause{{Key: "director:0001", Kind: "director", Array: "0001", Items: []string{"FA-1D"}}, {Key: "writepend:0002", Kind: "writepend", Array: "0002"}},
		ArraysAsOf: map[string]time.Time{"0001": at}}
	sigs := causeSignals(e, &pathCache{idx: &topology.Elements{}, m: map[string][]string{}, ups: map[string][]string{}})
	if len(sigs) != 2 {
		t.Fatalf("%d signals", len(sigs))
	}
	if want := "as of " + at.Local().Format("15:04 MST"); !strings.Contains(sigs[0].Detail, want) {
		t.Errorf("late array detail %q", sigs[0].Detail)
	}
	if strings.Contains(sigs[1].Detail, "as of") {
		t.Errorf("fresh array detail %q", sigs[1].Detail)
	}
}

// The worst 100 change every cycle on a bad day: an object already in an
// incident that is only pushed below the 100th stays (it has not recovered).
func TestOffNormalKnownStaysPastTheCap(t *testing.T) {
	p := &pathCache{idx: &topology.Elements{}, m: map[string][]string{}, ups: map[string][]string{}}
	var off []OffNormal
	for i := 0; i < incMaxOffNormal+50; i++ {
		off = append(off, OffNormal{Kind: "sg", Label: "Storage group", System: "A", ID: "SG_" + strconv.Itoa(i), NowMs: 9})
	}
	last := offElement(off[len(off)-1])
	known := map[string]bool{"off:" + last: true}
	if n := len(offNormalSignals(off, &Estate{}, p)); n != incMaxOffNormal {
		t.Fatalf("no known: %d, want the cap", n)
	}
	sigs := offNormalSignals(off, &Estate{}, p, known)
	if len(sigs) != incMaxOffNormal+1 || sigs[len(sigs)-1].Key != "off:"+last {
		t.Fatalf("with a known one below the cap: %d signals", len(sigs))
	}
}

// TestElementsOneStorageSystem: a signal about a NetApp aggregate does not carry the PowerMax array its
// VMs' other datastores sit on (it joined a PowerMax SRDF incident through it); host-side elements stay.
func TestElementsOneStorageSystem(t *testing.T) {
	p := &pathCache{idx: &topology.Elements{}, m: map[string][]string{
		"aggr:na/ag1": {"aggr:na/ag1", "array:000197900523", "cluster:vc/GEN", "director:000197900523/FA-1D", "ontap:na"},
	}, ups: map[string][]string{}}
	got := p.elements([]string{"aggr:na/ag1"})
	want := []string{"aggr:na/ag1", "cluster:vc/GEN", "ontap:na"}
	if !slices.Equal(got, want) {
		t.Fatalf("elements = %v, want %v", got, want)
	}
	if storageSystem("sg:000197900523/SG_A") != "pmax:000197900523" || storageSystem("pfpool:pf1/SP") != "pf:pf1" || storageSystem("host:vc/h") != "" {
		t.Fatal("storageSystem")
	}
}
