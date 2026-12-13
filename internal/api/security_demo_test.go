package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestDemoAdvisoriesAndRansomware runs both pages on a small demo estate:
// the sample pack's matches and the planted ransomware signal.
func TestDemoAdvisoriesAndRansomware(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	for _, sw := range e.MDS {
		dm.Sources = append(dm.Sources, demo.Source{Type: "mds", Name: sw})
	}
	for _, n := range demo.PFSystems {
		dm.Sources = append(dm.Sources, demo.Source{Type: "powerflex", Name: n})
	}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Settings: &SettingsConf{Demo: true, Store: &MemStore{}}}
	h := srv.Handler()

	var adv advisoriesResp
	if code := get(t, h, "/api/advisories", &adv); code != 200 {
		t.Fatalf("advisories: %d", code)
	}
	if adv.Pack == nil || !adv.CanEdit {
		t.Fatalf("no sample pack or not editable: %+v", adv)
	}
	lines := map[string]string{}
	for _, m := range adv.Matches {
		lines[m.Rule.ID] = m.Line()
	}
	for id, want := range map[string]string{
		// 25: the migration source array (demo.MigOldArray, 5978) has its version in the topology (WP8 one resolver).
		"DSA-2026-123":            "6 of 25 PowerMax match DSA-2026-123 (fixed in 6079.225.0)",
		"cisco-sa-mds-fcdos-2026": "4 of 12 MDS match",
		"DSA-2026-160":            "1 of 2 PowerFlex match",
		"NTAP-20261104-0001":      "of ",
	} {
		if !strings.HasPrefix(lines[id], want) && !strings.Contains(lines[id], want) {
			t.Errorf("%s: %q, want %q", id, lines[id], want)
		}
	}
	if adv.Counts["critical"] < 2 {
		t.Errorf("criticals: %v", adv.Counts)
	}
	eos := ""
	for _, x := range adv.EOS {
		eos += x.Line() + "\n"
	}
	if !strings.Contains(eos, "4 MDS on 8.4(2c): out of support since 2026-03") {
		t.Errorf("end of support:\n%s", eos)
	}
	// The demo's draft waits for review and is not matched yet.
	var draft *advDocView
	for i := range adv.Docs {
		if adv.Docs[i].ID == "NTAP-20261201-0003" {
			draft = &adv.Docs[i]
		}
	}
	if draft == nil || draft.Status != "draft" || !draft.Draft.EvidenceFound {
		t.Fatalf("draft: %+v", draft)
	}
	if _, ok := lines["NTAP-20261201-0003"]; ok {
		t.Error("an unconfirmed draft was matched")
	}
	// Confirm it: now it matches the 9.15.1P2 nodes.
	rec, _ := put(t, h, "PUT", "/api/advisories/docs/NTAP-20261201-0003", `{"Action":"confirm"}`)
	if rec.Code != 200 {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body.String())
	}
	adv = advisoriesResp{}
	json.Unmarshal(rec.Body.Bytes(), &adv)
	found := false
	for _, m := range adv.Matches {
		if m.Rule.ID == "NTAP-20261201-0003" && m.Affected > 0 && m.Rule.Source == "draft:NTAP-20261201-0003" {
			found = true
		}
	}
	if !found {
		t.Errorf("confirmed draft not matched: %+v", adv.Matches)
	}

	var rs ransomSet
	if code := get(t, h, "/api/ransomware", &rs); code != 200 {
		t.Fatalf("ransomware: %d", code)
	}
	if rs.Signals != 1 || rs.Watch != 1 || rs.Learning == 0 || len(rs.Groups) == 0 || rs.Groups[0].Status != "signal" {
		t.Fatalf("signals %d watch %d learning %d, first %+v (errors %v)", rs.Signals, rs.Watch, rs.Learning, rs.Groups, rs.Errors)
	}
	if rs.ONTAPCounts["protected"] == 0 || rs.ONTAPCounts["learning"] == 0 || rs.ONTAPCounts["off"] == 0 {
		t.Errorf("ONTAP ARP: %v", rs.ONTAPCounts)
	}
	gap := false
	for _, g := range rs.Gaps {
		gap = gap || strings.Contains(g.What, "no data reduction") && g.Count == 1
	}
	if !gap {
		t.Errorf("gaps: %+v", rs.Gaps)
	}
	if len(rs.Events) == 0 {
		t.Errorf("no ARP events")
	}
	var pr problemsResp
	if code := get(t, h, "/api/problems", &pr); code != 200 {
		t.Fatalf("problems: %d", code)
	}
	var rules []string
	for _, p := range pr.Problems {
		rules = append(rules, p.Rule)
	}
	if !strings.Contains(strings.Join(rules, ","), "ransomware") || !strings.Contains(strings.Join(rules, ","), "advisory") {
		t.Errorf("Home problems: %v", rules)
	}
}
