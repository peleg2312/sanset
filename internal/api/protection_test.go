package api

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestClassifyProtection(t *testing.T) {
	cr := compileOwners(defaultOwners)
	in := &protIn{
		hs: []topology.Holding{
			{Platform: "powermax", Array: "A1", Groups: []string{"SG_ORA_PROD"}, Bytes: 100},       // SRDF
			{Platform: "powermax", Array: "A1", Groups: []string{"SG_ORA_TEST"}, Bytes: 50},        // nothing
			{Platform: "powermax", Array: "A1", Groups: []string{"SG_ORA_TEST"}, Bytes: 50},        // nothing
			{Platform: "powermax", Array: "A1", Groups: []string{"SG_VDI", "SG_VDI_P"}, Bytes: 70}, // snapshots on the parent
			{Platform: "powermax", Array: "A1", Groups: []string{"SG_K8S"}, Bytes: 30, OCP: "ocp1", Namespace: "shop"},
			{Platform: "powerflex", Array: "pf1", Groups: []string{"pool1"}, Bytes: 10},
		},
		vols: []topology.ONTAPVolumeUse{
			{Cluster: "na1", SVM: "svm1", Name: "vol_mirrored", Bytes: 10},
			{Cluster: "na1", SVM: "svm1", Name: "vol_snaps", Bytes: 10},
			{Cluster: "na1", SVM: "svm1", Name: "vol_policy", Bytes: 10},
			{Cluster: "na1", SVM: "svm1", Name: "vol_bare", Bytes: 20, Cluster2: "CL-SQL"},
			{Cluster: "na1", SVM: "svm1", Name: "trident_pvc_1", Bytes: 5, OCP: "ocp1", Namespace: "web"},
			{Cluster: "na1", SVM: "svm1", Name: "vol_dst", Type: "dp", Bytes: 10},
			{Cluster: "na1", SVM: "svm1", Name: "svm1_root", Bytes: 1},
		},
		pvs: []topology.PVBacking{
			{Cluster: "ocp1", PV: "pv-1", Claim: "shop/data", Namespace: "shop", Bytes: 30, Array: "A1", Groups: []string{"SG_K8S"}},
			{Cluster: "ocp1", PV: "pv-2", Claim: "web/data", Namespace: "web", Bytes: 5, ONTAPVolume: "trident_pvc_1"},
			{Cluster: "ocp1", PV: "pv-3", Claim: "db/data", Namespace: "db", Bytes: 5, Array: "A1", Groups: []string{"SG_ORA_PROD"}},
		},
		srdf:      map[string]bool{"A1/SG_ORA_PROD": true},
		pmSnaps:   map[string]float64{"A1/SG_VDI_P": 3},
		mirrored:  map[string]bool{"svm1:vol_mirrored": true},
		naSnaps:   map[string]float64{"na1/svm1/vol_snaps": 4},
		naPolicy:  map[string]string{"na1/svm1/vol_policy": "default", "na1/svm1/vol_bare": "none"},
		pmRead:    true,
		naRead:    true,
		pvsLoaded: true,
		hasPFlex:  true,
		ownerOf:   func(h *topology.Holding) (string, string) { return ownerOf(cr, h) },
	}
	out := classifyProtection(in)
	got := map[string]ProtGap{}
	for _, it := range out.Items {
		got[it.Platform+" "+it.Object] = it
	}
	for _, c := range []struct {
		obj   string
		gap   bool
		owner string
	}{
		{"powermax SG_ORA_PROD", false, ""},
		{"powermax SG_ORA_TEST", true, "ORA_TEST"},
		{"powermax SG_VDI", false, ""},
		{"powermax SG_K8S", true, "K8S"},
		{"netapp svm1:vol_mirrored", false, ""},
		{"netapp svm1:vol_snaps", false, ""},
		{"netapp svm1:vol_policy", false, ""},
		{"netapp svm1:vol_bare", true, "CL-SQL"},
		{"netapp svm1:trident_pvc_1", true, "ocp1 / web"},
		{"netapp svm1:vol_dst", false, ""},
		{"netapp svm1:svm1_root", false, ""},
		// PVs on a group or volume with no copy are counted on that row, once (WP8 F118).
		{"openshift shop/data", false, ""},
		{"openshift web/data", false, ""},
		{"openshift db/data", false, ""},
	} {
		it, ok := got[c.obj]
		if ok != c.gap {
			t.Errorf("%s: gap %v, want %v", c.obj, ok, c.gap)
			continue
		}
		if ok && it.Owner != c.owner {
			t.Errorf("%s: owner %q, want %q", c.obj, it.Owner, c.owner)
		}
	}
	if g := got["powermax SG_ORA_TEST"]; g.Bytes != 100 || g.Devices != 2 {
		t.Errorf("SG_ORA_TEST %+v", g)
	}
	if g, v := got["powermax SG_K8S"], got["netapp svm1:trident_pvc_1"]; g.PVs != 1 || g.Claims != "shop/data (ocp1)" || v.PVs != 1 || v.Claims != "web/data (ocp1)" {
		t.Errorf("PVs on their rows: %+v %+v", g, v)
	}
	if c := out.Counts["openshift"]; c.Gaps != 2 || len(out.Items) != 4 {
		t.Errorf("openshift %+v, %d rows (want 2 PVs on 4 rows)", c, len(out.Items))
	}
	if f := filterProtection(out, "openshift", "", "", "", topology.Page{Limit: 10}); f.Total != 2 {
		t.Errorf("openshift filter: %d rows, want the 2 rows the PVs are on", f.Total)
	}
	if c := out.Counts["netapp"]; c.Checked != 5 || c.Gaps != 2 {
		t.Errorf("netapp counts %+v", c)
	}
	if len(out.NotChecked) != 1 {
		t.Errorf("not checked %v", out.NotChecked)
	}
	if out.Owners[0].Owner != "ORA_TEST" { // the biggest owner; PVs are not counted twice
		t.Errorf("owners %+v", out.Owners)
	}
	f := filterProtection(out, "netapp", "", "", "", topology.Page{Limit: 1})
	if f.Total != 2 || len(f.Items) != 1 {
		t.Errorf("filter: %d %d", f.Total, len(f.Items))
	}
	// system: one array or cluster only, exact.
	sys := out.Items[0].System
	f = filterProtection(out, "", "", sys, "", topology.Page{Limit: 100})
	for _, it := range f.Items {
		if it.System != sys {
			t.Errorf("system filter %q let %q in", sys, it.System)
		}
	}
	if f.Total == 0 || filterProtection(out, "", "", "no-such-array", "", topology.Page{Limit: 100}).Total != 0 {
		t.Errorf("system filter: %d", f.Total)
	}
	// Replication not read: nothing is called a gap.
	in.pmRead, in.naRead = false, false
	if out := classifyProtection(in); len(out.Items) != 0 {
		t.Errorf("gaps without replication data: %+v", out.Items)
	}
}

func TestExpiryLevels(t *testing.T) {
	for _, c := range []struct {
		days int
		want string
	}{{-3, "crit"}, {0, "crit"}, {7, "crit"}, {8, "warn"}, {30, "warn"}, {31, "note"}, {60, "note"}, {61, "ok"}} {
		if got := expiryLevel(c.days); got != c.want {
			t.Errorf("%d days: %s, want %s", c.days, got, c.want)
		}
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	it := ExpiryItem{Kind: "certificate", Name: "ucs-central", Ends: now.Add(20*24*time.Hour + time.Hour), DaysLeft: 20}
	if got := expiryText(it); got != "The certificate of ucs-central ends in 20 days (28 Dec 2026)" {
		t.Errorf("text %q", got)
	}
}

func TestDriftText(t *testing.T) {
	d := DriftItem{Source: "unisphere", Instance: "unis03", Version: "10.2.0.1", Call: "univmax/rest/v1/systems/*/performance-categories/FEPort",
		Field: "metric_instances.metrics.PercentBusy", Change: "missing", Used: true}
	if got := driftText(d); got != "Unisphere 10.2.0.1 answer for FEPort dropped field metric_instances.metrics.PercentBusy used by SANset" {
		t.Errorf("text %q", got)
	}
	if driftSeverity("missing", true) != "crit" || driftSeverity("type", false) != "warn" || driftSeverity("new", false) != "info" {
		t.Error("severity")
	}
}
