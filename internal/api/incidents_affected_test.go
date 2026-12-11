package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/incidents"
	"github.com/peleg2312/sanset/internal/topology"
)

// An incident's blast radius is the union of its signals' affected VMs
// (review F4): busy directors count the VMs behind those directors, not every
// VM on their array (that is "reachable"); a stale-source member counts apart.
func TestBlastIsUnionOfSignals(t *testing.T) {
	s, err := topology.Open(fixtureDB(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	idx, err := s.ElementIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A VM on a PowerMax director, and a host elsewhere.
	var dir, arr, host string
	for _, v := range idx.VMs {
		for _, e := range idx.OfVM(v.VC, v.Name) {
			if strings.HasPrefix(e, "director:") && dir == "" {
				dir = e
				a, _, _ := strings.Cut(strings.TrimPrefix(e, "director:"), "/")
				arr = "array:" + a
			}
		}
		if dir != "" {
			break
		}
	}
	if dir == "" {
		t.Skip("fixture: no PowerMax director")
	}
	dirVMs, _, _ := idx.Blast([]string{dir})
	arrVMs, _, _ := idx.Blast([]string{arr})
	for _, v := range idx.VMs {
		if el := idx.OfVM(v.VC, v.Name); v.Host != "" && !slices.Contains(el, arr) {
			host = "host:" + v.VC + "/" + v.Host
			break
		}
	}
	in := &incidents.Incident{Element: arr, Members: []incidents.Signal{
		{Key: "rc:director:x", Source: incidents.SrcRootCause, Element: arr, Subjects: []string{dir, arr}},
	}}
	b := blastFor(in, idx)
	if b.VMs != len(dirVMs) {
		t.Errorf("affected %d, want the %d VMs behind %s", b.VMs, len(dirVMs), dir)
	}
	if len(arrVMs) > len(dirVMs) && b.ReachVMs != len(arrVMs) {
		t.Errorf("reachable %d, want the array's %d", b.ReachVMs, len(arrVMs))
	}
	if host != "" {
		in.Members = append(in.Members, incidents.Signal{Key: "rc:host:x", Source: incidents.SrcRootCause, Element: host, Subjects: []string{host}})
		union, _, _ := idx.Blast([]string{dir, host})
		if b := blastFor(in, idx); b.VMs != len(union) {
			t.Errorf("two signals: affected %d, want the union %d", b.VMs, len(union))
		}
	}
	// A stale source on the array: its VMs' numbers are old, not hit.
	st := &incidents.Incident{Element: "source:unisphere/u", Members: []incidents.Signal{
		{Key: "stale:unisphere/u", Source: incidents.SrcStale, Element: "source:unisphere/u", Subjects: []string{arr}},
	}}
	if b := blastFor(st, idx); b.VMs != 0 || b.StaleVMs != len(arrVMs) {
		t.Errorf("stale member: affected %d stale %d, want 0 and %d", b.VMs, b.StaleVMs, len(arrVMs))
	}
	if got := narrowSubjects([]string{"srdf:A/1", "array:A", "sg:A/SG1", "array:B"}); strings.Join(got, ",") != "srdf:A/1,sg:A/SG1,array:B" {
		t.Errorf("narrow: %v", got)
	}
}

// Investigations and the incident list's impact order: critical first, then by VMs affected.
func TestSortIncidentsImpact(t *testing.T) {
	rows := []IncidentRow{{ID: "w-big", Severity: "warn", VMs: 7450}, {ID: "c-small", Severity: "crit", VMs: 15}, {ID: "c-big", Severity: "crit", VMs: 227}}
	sortIncidentRows(rows, "impact")
	if rows[0].ID != "c-big" || rows[1].ID != "c-small" || rows[2].ID != "w-big" {
		t.Errorf("order: %v", rows)
	}
}
