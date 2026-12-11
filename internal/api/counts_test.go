package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Needs you now: which rows, folding, criticals and muted causes (docs/counts.md).
func TestBuildOpenProblems(t *testing.T) {
	grp := func(k string) Cause {
		return Cause{Key: k, Kind: "group", Array: "a1", Group: k, Measure: Measure{Now: fp(12), Normal: fp(2)}, Count: 3}
	}
	est := &Estate{SlowMs: 5, SlowRatio: 2, StorageCauses: 7, HostSideHosts: 2, HostSideVMs: 9, Causes: []Cause{
		grp("g1"), grp("g2"), grp("g3"),
		{Key: "d1", Kind: "director", Array: "a2"},
		{Key: "p1", Kind: "pool", Array: "pf", Group: "SP1", Measure: Measure{Now: fp(3), Normal: fp(2)}},
		{Key: "m1", Kind: "group", Array: "a3", Group: "muted", Triage: &TriageState{Snoozed: true}},
		{Key: "h1", Kind: "host", Host: "esx1"},
	}}
	tests := []struct {
		name                       string
		in                         *countInputs
		total, groups, crit, muted int
		keys                       []string
		known                      bool
	}{
		{name: "nothing read", in: &countInputs{}, known: false},
		{name: "estate unread, topology fine", in: &countInputs{present: &Present{VMware: true}, issues: map[string]int{}}, known: false},
		{
			name: "every kind",
			in: &countInputs{present: &Present{VMware: true, PowerMax: true, MDS: true}, est: est,
				issues: map[string]int{"hba_not_logged_in": 1, "single_fabric": 14, "pv_unbound": 266},
				src:    &sourcesResp{Sources: []SourceStatus{{Name: "u4", Type: "unisphere", Status: "failing"}, {Name: "a", Status: "healthy"}, {Name: "m", Status: "partial"}, {Name: "p", Status: "paused"}}},
				exp:    &expiryResp{Items: []ExpiryItem{{Kind: "licence", Name: "L", Level: "crit"}, {Kind: "certificate", Name: "C", Level: "note"}}},
				probs:  &problemsResp{Problems: []Problem{{Rule: "srdf", Title: "SRDF problems"}}},
				inc: &incidentsResp{Configured: true, Incidents: []IncidentRow{
					{ID: "i1", Open: true, Severity: "crit", Sources: map[string]int{"events": 2}},
					{ID: "i2", Open: true, Sources: map[string]int{"rootcause": 1, "events": 1}}, // a root cause stands for it
					{ID: "i3", Open: true, Sources: map[string]int{"rootcause": 1}},
				}},
			},
			// g1-g3 fold into one line; d1, p1; host-side; unlisted (7-6=1); hba-login, single; 2 sources; 1 expiry; 1 health; 1 incident: 14 rows, 12 lines.
			total: 14, groups: 12, crit: 3 + 1 + 1 + 1 + 1 + 1 + 1, muted: 1, known: true,
			keys: []string{"g1", "g2", "g3", "d1", "p1", "host-side", "unlisted", "hba-login", "single", "src-u4", "src-m", "exp-licence-L", "crit-srdf-SRDF problems", "inc-i1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := buildOpenProblems(tc.in)
			if got.Known != tc.known {
				t.Fatalf("known %v, want %v (%s)", got.Known, tc.known, got.Unread)
			}
			if !tc.known {
				if got.Unread == "" || got.Total != 0 {
					t.Errorf("unread must say why and count nothing: %+v", got)
				}
				return
			}
			var keys []string
			for _, r := range got.Rows {
				keys = append(keys, r.Key)
			}
			if !slices.Equal(keys, tc.keys) {
				t.Errorf("keys %v\nwant %v", keys, tc.keys)
			}
			if got.Total != tc.total || got.Groups != tc.groups || got.Crit != tc.crit || got.Muted != tc.muted {
				t.Errorf("total %d groups %d crit %d muted %d, want %d %d %d %d", got.Total, got.Groups, got.Crit, got.Muted, tc.total, tc.groups, tc.crit, tc.muted)
			}
			c := buildCounts(tc.in).Counts[cOpen]
			if c.N != got.Total || !strings.Contains(c.Label, "12 issues need you (14 problems in them)") {
				t.Errorf("label %q for %d", c.Label, c.N)
			}
		})
	}
}

// fieldOf reads a count's Field from an API answer.
func fieldOf(t *testing.T, body []byte, field string) int {
	t.Helper()
	if inner, ok := strings.CutPrefix(field, "len("); ok {
		var m map[string]json.RawMessage
		json.Unmarshal(body, &m)
		var xs []json.RawMessage
		json.Unmarshal(m[strings.TrimSuffix(inner, ")")], &xs)
		return len(xs)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("%v: %.200s", err, body)
	}
	v, _ := m[field].(float64)
	return int(v)
}

// checkCountsMatch: every count with a link equals the rows its API lists with the same filters.
func checkCountsMatch(t *testing.T, a *absentEstate) map[string]*Count {
	t.Helper()
	code, b := a.do(t, "GET", "/api/counts", nil)
	if code != 200 {
		t.Fatalf("counts: %d %s", code, b)
	}
	var cr countsResp
	if err := json.Unmarshal(b, &cr); err != nil {
		t.Fatal(err)
	}
	for k, c := range cr.Counts {
		if c.Key != k || c.Label == "" || c.What == "" {
			t.Errorf("%s: key, label and definition must be set: %+v", k, c)
		}
		if !c.Known {
			if c.N != 0 || c.Unread == "" || !strings.Contains(c.Label, "not") {
				t.Errorf("%s: not read must say so, never a number: %+v", k, c)
			}
			continue
		}
		if c.API == "" {
			continue
		}
		code, body := a.do(t, "GET", c.API, nil)
		if code != 200 {
			t.Errorf("%s: %s answers %d", k, c.API, code)
			continue
		}
		if n := fieldOf(t, body, c.Field); n != c.N {
			t.Errorf("%s: count %d (%q) but %s lists %d (%s)", k, c.N, c.Label, c.API, n, c.Field)
		}
	}
	if o := cr.Open; o != nil && cr.Counts[cOpen].N != len(o.Rows) {
		t.Errorf("open problems: count %d, rows %d", cr.Counts[cOpen].N, len(o.Rows))
	}
	return cr.Counts
}

func TestCountsMatchTheirLists(t *testing.T) {
	a := newAbsent(t, absentCase{"all", absentKinds})
	cs := checkCountsMatch(t, a)
	for _, k := range []string{cOpen, cSlowVMs, cFabric, cSources, cChecks, cPoor, cOffNorm, cStorSlow} {
		if !cs[k].Known {
			t.Errorf("%s: not read on the whole demo: %+v", k, cs[k])
		}
		t.Logf("%s: %s", k, cs[k].Label)
	}
	if cs[cOpen].N == 0 {
		t.Error("the demo has open problems")
	}

	// I3: Top ports reads the switches' port traffic (the demo has it, like Flows and Congestion).
	var top TopPortsResp
	if code, b := a.do(t, "GET", "/api/fabric/top", nil); code != 200 || json.Unmarshal(b, &top) != nil || top.PortsRead == 0 || top.Total == 0 {
		t.Errorf("top ports: %d read, %d listed", top.PortsRead, top.Total)
	}
	// I3: every ISL port the inventory counts is on the map: a link, or listed with its far end not read.
	var inv InventoryResp
	var fm FabricMapResp
	_, ib := a.do(t, "GET", "/api/fabric/inventory", nil)
	_, mb := a.do(t, "GET", "/api/fabric/map", nil)
	json.Unmarshal(ib, &inv)
	json.Unmarshal(mb, &fm)
	if inv.Ports.ISL > 0 && len(fm.Links) == 0 && len(fm.Unmatched) == 0 {
		t.Errorf("inventory has %d ISL ports, the map none (it would say every ISL fine)", inv.Ports.ISL)
	}
	for _, u := range fm.Unmatched {
		if u.Why == "" {
			t.Errorf("unmatched ISL with no reason: %+v", u)
		}
	}
}

// countNeeds: the source kinds a count reads (any one); with none of them it must be "not read".
var countNeeds = map[string][]string{
	cSlowVMs:  {"aria"},
	cFabric:   {"mds"},
	cOffNorm:  {"unisphere", "powerflex", "netapp"},
	cStorSlow: {"unisphere", "powerflex", "netapp"},
}

// checkAbsentCounts (TestAbsentSources): with a kind absent, its counts say "not read", never "0" or fine,
// and every count that is read equals its list.
func checkAbsentCounts(t *testing.T, a *absentEstate) {
	cs := checkCountsMatch(t, a)
	for k, needs := range countNeeds {
		if slices.ContainsFunc(needs, func(n string) bool { return a.keep[n] }) {
			continue
		}
		if c := cs[k]; c == nil || c.Known {
			t.Errorf("%s with none of %v: %+v", k, needs, c)
		}
	}
	// Fabric pages with no switch read: nothing counted as fine.
	if !a.keep["mds"] {
		var top TopPortsResp
		if _, b := a.do(t, "GET", "/api/fabric/top", nil); json.Unmarshal(b, &top) == nil && top.PortsRead != 0 {
			t.Errorf("top ports read %d ports with no switch", top.PortsRead)
		}
		var inv InventoryResp
		if _, b := a.do(t, "GET", "/api/fabric/inventory", nil); json.Unmarshal(b, &inv) == nil && (inv.HWRead != 0 || len(inv.Rows) != 0) {
			t.Errorf("inventory with no switch: %d rows, %d read", len(inv.Rows), inv.HWRead)
		}
	}
}

// Open incidents that are open problems of their own (was web/src/openincidents.ts).
func TestOwnIncident(t *testing.T) {
	incs := []IncidentRow{
		{ID: "a", Open: true, Sources: map[string]int{"rootcause": 1, "check": 2}}, // slow groups on an array (+2 signals)
		{ID: "b", Open: true, Sources: map[string]int{"rootcause": 1}},
		{ID: "c", Open: true, Sources: map[string]int{"check": 68}}, // zone members logged in nowhere: no cause stands for it
		{ID: "d", Open: true, Sources: map[string]int{"alert": 1, "stale": 1}},
		{ID: "e", Open: false, Sources: map[string]int{"check": 1}},
		{ID: "f", Open: true, Sources: map[string]int{}},
	}
	for _, tc := range []struct {
		known bool
		want  []string
	}{{true, []string{"c", "d"}}, {false, []string{"a", "c", "d"}}} { // root causes not known: other signals stand for themselves
		var got []string
		for _, r := range incs {
			if ownIncident(r, tc.known) {
				got = append(got, r.ID)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("causes known %v: %v, want %v", tc.known, got, tc.want)
		}
	}
}
