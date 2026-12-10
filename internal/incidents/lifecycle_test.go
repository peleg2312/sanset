package incidents

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func activeCount(st *State, key string) int {
	n := 0
	for _, in := range st.Incidents {
		for _, m := range in.Members {
			if m.Key == key && m.End == nil {
				n++
			}
		}
	}
	return n
}

// A signal that ended long ago inside an incident that stays open (another
// member is active) comes back past the merge cutoff: it is placed once,
// not again every cycle, and its incident closes when it ends.
func TestReturnedSignalPlacedOnce(t *testing.T) {
	st := &State{}
	other := Signal{Key: "rc:host", Element: "host:vc-a/esx01", Elements: vmDB01[1:], Start: at(0)}
	off := vmAlert("off:x", vmDB01, 0)
	off.Start = time.Time{} // as offNormalSignals sends it: starts when first seen
	Apply(st, at(0), Observation{Full: map[string][]Signal{SrcOffNormal: {off}, SrcRootCause: {other}}}, Params{})
	Apply(st, at(2), Observation{Full: map[string][]Signal{SrcOffNormal: {}, SrcRootCause: {other}}}, Params{})
	for m := 100; m <= 120; m += 2 {
		Apply(st, at(m), Observation{Full: map[string][]Signal{SrcOffNormal: {off}, SrcRootCause: {other}}}, Params{})
	}
	if n := activeCount(st, "off:x"); n != 1 {
		t.Fatalf("off:x active %d times", n)
	}
	for m := 122; m <= 140; m += 2 {
		Apply(st, at(m), Observation{Full: map[string][]Signal{SrcOffNormal: {}, SrcRootCause: {other}}}, Params{})
	}
	for _, in := range st.Incidents {
		if in.Element == "vm:vc-a/db01" && in.Open() {
			t.Fatalf("its incident stays open: %+v", in.Members)
		}
	}
}

// A state written before that fix holds the same active signal several
// times; the next step keeps one.
func TestDuplicateActiveRepaired(t *testing.T) {
	st := &State{}
	Apply(st, at(0), Observation{Full: map[string][]Signal{SrcRootCause: {director(0)}}}, Params{})
	in := st.Incidents[0]
	dup := in.Members[0]
	dup.Start = at(1)
	in.Members = append(in.Members, dup, dup)
	Apply(st, at(2), Observation{Full: map[string][]Signal{SrcRootCause: {director(0)}}}, Params{})
	if n := activeCount(st, director(0).Key); n != 1 || strings.Contains(st.Incidents[0].Title, "+") {
		t.Fatalf("active %d, title %q", n, st.Incidents[0].Title)
	}
	Apply(st, at(4), Observation{Full: map[string][]Signal{SrcRootCause: {}}}, Params{})
	Apply(st, at(15), Observation{Full: map[string][]Signal{SrcRootCause: {}}}, Params{})
	if st.Incidents[0].Open() {
		t.Fatal("does not close")
	}
}

// Grafana alerts that came before the topology are filed under their
// alert name; once their labels map (webhook resend or the cycle's remap)
// each joins its own array's incident and the name-only incident goes.
func TestUnmappedAlertsPlacedAgain(t *testing.T) {
	arrB := []string{"array:000197900999", "director:000197900999/FA-1D"}
	feBusy := func(fp string) Signal {
		return Signal{Key: "grafana:" + fp, Source: SrcGrafana, Title: "PowerMaxFEDirectorBusy", Element: "alert:PowerMaxFEDirectorBusy", Start: at(0)}
	}
	st := &State{}
	Apply(st, at(0), Observation{Alerts: []Signal{feBusy("a"), feBusy("b")}}, Params{})
	if len(st.Incidents) != 1 || len(st.Incidents[0].Members) != 2 {
		t.Fatalf("before topology: %d incidents", len(st.Incidents))
	}
	// Topology arrives: each array has its director cause.
	dirB := Signal{Key: "rc:director:000197900999", Title: "busy FE B", Severity: "crit", Element: "director:000197900999/FA-1D",
		Subjects: arrB, Elements: arrB, Start: at(4)}
	Apply(st, at(4), Observation{Full: map[string][]Signal{SrcRootCause: {director(4), dirB}}}, Params{})
	// The cycle remaps "a"; Grafana resends "b" with its elements.
	a := feBusy("a")
	a.Element, a.Subjects, a.Elements = "director:000197900123/FA-1D", nil, []string{"array:000197900123", "director:000197900123/FA-1D"}
	b := feBusy("b")
	b.Element, b.Elements = "director:000197900999/FA-1D", arrB
	Apply(st, at(6), Observation{Full: map[string][]Signal{SrcRootCause: {director(4), dirB}}, Remap: []Signal{a}, Alerts: []Signal{b}}, Params{})
	var got []string
	for _, in := range st.Incidents {
		var keys []string
		for _, m := range in.Members {
			keys = append(keys, m.Key)
		}
		got = append(got, in.Element+"="+strings.Join(keys, ","))
	}
	want := "director:000197900123/FA-1D=rc:director:000197900123,grafana:a|director:000197900999/FA-1D=rc:director:000197900999,grafana:b"
	if strings.Join(got, "|") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, "|"), want)
	}
	// The remapped alert kept when it started and when Grafana last sent it.
	for _, in := range st.Incidents {
		for _, m := range in.Members {
			if m.Key == "grafana:a" && (!m.Start.Equal(at(0)) || !m.Seen.Equal(at(0))) {
				t.Fatalf("start %v seen %v", m.Start, m.Seen)
			}
		}
	}
}

// Open incidents are never pruned, however many; closed ones past Flap
// lose their members' paths.
func TestPruneKeepsOpenAndCompacts(t *testing.T) {
	st := &State{}
	var sigs []Signal
	for i := 0; i < 8; i++ {
		sigs = append(sigs, Signal{Key: fmt.Sprintf("off:%d", i), Element: fmt.Sprintf("sg:a/%d", i), Start: at(0)})
	}
	p := Params{MaxIncidents: 5}
	Apply(st, at(0), Observation{Full: map[string][]Signal{SrcOffNormal: sigs}}, p)
	if len(st.Incidents) != 8 {
		t.Fatalf("open incidents pruned: %d", len(st.Incidents))
	}
	Apply(st, at(2), Observation{Full: map[string][]Signal{SrcOffNormal: sigs[:2]}}, p)
	Apply(st, at(14), Observation{Full: map[string][]Signal{SrcOffNormal: sigs[:2]}}, p)
	if len(st.Incidents) != 5 {
		t.Fatalf("closed past max kept: %d", len(st.Incidents))
	}
	Apply(st, at(40), Observation{Full: map[string][]Signal{SrcOffNormal: sigs[:2]}}, p)
	for _, in := range st.Incidents {
		if !in.Open() && (in.Shared != nil || in.Members[0].Elements != nil) {
			t.Fatalf("closed %s keeps paths", in.ID)
		}
		if in.Open() && in.Members[0].Elements == nil {
			t.Fatalf("open %s lost paths", in.ID)
		}
	}
}

// A document past MaxBytes sheds the oldest closed incidents instead of
// failing every write (a ConfigMap holds 1 MiB).
func TestUpdateStaysUnderMaxBytes(t *testing.T) {
	ms := &memStore{}
	e := &Engine{Store: ms, Self: "api-0", MaxBytes: 6 << 10}
	ctx := context.Background()
	for h := 0; h < 60; h++ {
		_, err := e.Update(ctx, func(st *State) (bool, error) {
			now := t0.Add(time.Duration(h) * time.Hour)
			Apply(st, now, Observation{Full: map[string][]Signal{SrcOffNormal: {{Key: fmt.Sprintf("off:%d", h),
				Title: strings.Repeat(fmt.Sprintf("slow group %d ", h), 20), Element: fmt.Sprintf("sg:a/%d", h), Start: now}}}}, Params{})
			return true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(ms.data) > 6<<10 {
		t.Fatalf("stored %d bytes", len(ms.data))
	}
	st, _ := Decode(ms.data)
	if len(st.Incidents) < 5 || !st.Incidents[0].Open() || st.Incidents[0].Members[0].Key != "off:59" {
		t.Fatalf("kept %d, first %+v", len(st.Incidents), st.Incidents[0])
	}
}

// A firing message that arrives after its resolve (a late retry) does not
// reopen the alert; a new firing (new start) does.
func TestLateFiringAfterResolve(t *testing.T) {
	st := &State{}
	a := vmAlert("grafana:f", vmDB01, 0)
	Apply(st, at(1), Observation{Alerts: []Signal{a}}, Params{})
	r := a
	e := at(5)
	r.End = &e
	Apply(st, at(5), Observation{Alerts: []Signal{r}}, Params{})
	Apply(st, at(7), Observation{Alerts: []Signal{a}}, Params{}) // the old firing again
	if activeCount(st, "grafana:f") != 0 {
		t.Fatal("late firing reopened the alert")
	}
	b := vmAlert("grafana:f", vmDB01, 8)
	Apply(st, at(8), Observation{Alerts: []Signal{b}}, Params{})
	if activeCount(st, "grafana:f") != 1 || len(st.Incidents) != 1 || !st.Incidents[0].Open() {
		t.Fatalf("new firing: %d incidents", len(st.Incidents))
	}
}

// A stale Aria (about its vCenters) stands alone: it does not take over a
// host-side incident in one of them. A stale Unisphere still joins the
// busy director on its array.
func TestBroadSubjectsRelateNothing(t *testing.T) {
	st := &State{}
	host := Signal{Key: "rc:host:vc-b/esx90", Element: "host:vc-b/esx90", Elements: vmWeb[1:], Start: at(0)}
	aria := Signal{Key: "stale:aria/aria-1", Element: "source:aria/aria-1", Subjects: []string{"vcenter:vc-a", "vcenter:vc-b"},
		Elements: []string{"vcenter:vc-a", "vcenter:vc-b"}, Start: at(3)}
	Apply(st, at(4), Observation{Full: map[string][]Signal{SrcRootCause: {host, director(4)}, SrcStale: {aria, staleUnis(4)}}}, Params{})
	var got []string
	for _, in := range st.Incidents {
		got = append(got, fmt.Sprintf("%s=%d", in.Element, len(in.Members)))
	}
	if strings.Join(got, " ") != "array:000197900123=2 source:aria/aria-1=1 host:vc-b/esx90=1" {
		t.Fatalf("got %v", got)
	}
}

// Two root causes of one weight on one array: the incident is named after
// the culprit (the busy director) even when its victim (a slow storage group
// whose complaint is older) started first.
func TestCulpritNamesIncidentNotVictim(t *testing.T) {
	victim := Signal{Key: "rc:group:000197900123/SG_ORA", Title: "storage group SG_ORA slow", Severity: "crit",
		Element: "sg:000197900123/SG_ORA", Elements: []string{"sg:000197900123/SG_ORA", "array:000197900123"}, Start: at(0)}
	culprit := director(3)
	for _, order := range [][]Signal{{victim, culprit}, {culprit, victim}} {
		st := &State{}
		Apply(st, at(5), Observation{Full: map[string][]Signal{SrcRootCause: order}}, Params{})
		if len(st.Incidents) != 1 {
			t.Fatalf("%d incidents, want 1", len(st.Incidents))
		}
		if got := st.Incidents[0].Title; !strings.HasPrefix(got, "busy FE directors") {
			t.Errorf("incident named %q, want the director cause", got)
		}
	}
}
