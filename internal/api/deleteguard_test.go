package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// The audit case: a device in SG_CL-073 (SRDF suspended, tracks owed) was
// called "Unmask, rescan, delete". Replication must stop it.
func testGuard() *delGuard {
	tracks := 847540.0
	return &delGuard{
		repl: &replSet{
			Items: []ReplItem{
				{Kind: "srdf", System: "000120000001", Object: "SG_CL-073", Remote: "000120000002", Group: "30 APP_DR", State: "Suspended", Tracks: &tracks},
				{Kind: "snapmirror", System: "ntap-01", Object: "svm_dr:vol_dst_05", Source: "svm_san1:vol_san_0005", State: "snapmirrored"},
				// Same SVM:volume name as a source on ntap-02: Harvest names the source cluster.
				{Kind: "snapmirror", System: "ntap-09", Object: "svm_dr:vol_dst_31", Source: "svm_san1:vol_san_0031", SourceCluster: "ntap-02", State: "snapmirrored"},
				// SVM DR: no volume named, every volume of svm_fin on ntap-03 is the source.
				{Kind: "snapmirror", System: "ntap-04", Object: "svm_fin_dr:", Source: "svm_fin:", SourceCluster: "ntap-03", State: "snapmirrored"},
			},
			pmSnaps:  map[string]float64{"000120000001/SG_SNAP": 12},
			naSnaps:  map[string]float64{"ntap-01/svm_san1/vol_san_0006": 0, "ntap-01/svm_san1/vol_san_0007": 24},
			srdfRead: true, smRead: true, snapRead: true,
		},
		ontap: map[string]naLUN{
			"38304b733030303530303030": {Cluster: "ntap-01", SVM: "svm_san1", Volume: "vol_san_0005", LUN: "lun_0005_0", Used: ptrInt(40 << 30)},
			"38304b773031303030303035": {Cluster: "ntap-01", SVM: "svm_dr", Volume: "vol_dst_05", LUN: "lun_dst"},
			"38304b733030303630303030": {Cluster: "ntap-01", SVM: "svm_san1", Volume: "vol_san_0006", LUN: "lun_0006_0", Used: ptrInt(1 << 30)},
			"38304b733030303730303030": {Cluster: "ntap-01", SVM: "svm_san1", Volume: "vol_san_0007", LUN: "lun_0007_0"},
			"38304b733030303830303030": {Cluster: "ntap-01", SVM: "svm_san1", Volume: "vol_san_0008", LUN: "lun_0008_0"},
			"38304b733030333130303030": {Cluster: "ntap-01", SVM: "svm_san1", Volume: "vol_san_0031", LUN: "lun_0031_0"},
			"38304b733030333130303031": {Cluster: "ntap-02", SVM: "svm_san1", Volume: "vol_san_0031", LUN: "lun_0031_0"},
			"38304b733030333130303032": {Cluster: "ntap-03", SVM: "svm_fin", Volume: "vol_ledger", LUN: "lun_ledger"},
			"38304b733030333130303033": {Cluster: "ntap-04", SVM: "svm_fin_dr", Volume: "vol_ledger_dst", LUN: "lun_ledger"},
		},
	}
}

func ptrInt(v int64) *int64 { return &v }

func TestDeleteGuardLUN(t *testing.T) {
	g := testGuard()
	cases := []struct {
		name, naa, kind string
		pm              *topology.PMVolume
		verdict         string
		hold            string
		missing         string
	}{
		{"SRDF suspended", "naa.60000970000120000001533030384431", "unused",
			&topology.PMVolume{Array: "000120000001", Device: "084A1", StorageGroups: []string{"SG_CL-073"}}, "replicated", "847,540 tracks owed", ""},
		{"SnapVX snapshots", "naa.60000970000120000001533030384432", "unused",
			&topology.PMVolume{Array: "000120000001", StorageGroups: []string{"SG_SNAP"}}, "check_first", "12 SnapVX snapshots", ""},
		{"same SG name, other array", "naa.60000970000120000003533030384431", "unused",
			&topology.PMVolume{Array: "000120000003", StorageGroups: []string{"SG_CL-073"}}, "safe_to_unmask", "", ""},
		{"SnapMirror source", "naa.600a098038304b733030303530303030", "unused", nil, "replicated", "is the source", ""},
		{"SnapMirror destination", "naa.600a098038304b773031303030303035", "unused", nil, "replicated", "is the destination", ""},
		{"SnapMirror source on another cluster with the same name", "naa.600a098038304b733030333130303030", "unused", nil, "safe_to_unmask", "", ""},
		{"SnapMirror source on the named source cluster", "naa.600a098038304b733030333130303031", "unused", nil, "replicated", "is the source", ""},
		{"SVM DR source", "naa.600a098038304b733030333130303032", "unused", nil, "replicated", "SVM DR: volume svm_fin:vol_ledger is in SVM svm_fin, the source", ""},
		{"SVM DR destination", "naa.600a098038304b733030333130303033", "unused", nil, "replicated", "in SVM svm_fin_dr, the destination", ""},
		{"NetApp, no mirror, no snapshots", "naa.600a098038304b733030303630303030", "unused", nil, "safe_to_unmask", "", ""},
		{"NetApp, volume snapshots", "naa.600a098038304b733030303730303030", "unused", nil, "check_first", "24 ONTAP snapshots", ""},
		{"NetApp, snapshot count not reported", "naa.600a098038304b733030303830303030", "unused", nil, "safe_to_unmask", "", "no volume_snapshot_count"},
		{"NetApp, not in Harvest", "naa.600a098038304b733939393930303030", "unused", nil, "safe_to_unmask", "", "Harvest has no LUN"},
		{"Metro R2 side in SRDF", "naa.60000970000120000003533030384432", "unused",
			&topology.PMVolume{Array: "000120000003", StorageGroups: []string{"SG_X"}, Twins: []string{"000120000001/084A1"}, TwinGroups: map[string][]string{"000120000001/084A1": {"SG_CL-073"}}},
			"replicated", "847,540 tracks owed", ""},
		{"Metro R2 side with snapshots", "naa.60000970000120000003533030384433", "unused",
			&topology.PMVolume{Array: "000120000003", StorageGroups: []string{"SG_X"}, Twins: []string{"000120000001/084A2"}, TwinGroups: map[string][]string{"000120000001/084A2": {"SG_SNAP"}}},
			"check_first", "12 SnapVX snapshots", ""},
		{"in use stays in use", "naa.60000970000120000001533030384433", "datastore",
			&topology.PMVolume{Array: "000120000001", StorageGroups: []string{"SG_CL-073"}}, "in_use", "In SRDF", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := &topology.LUNDetail{PowerMax: c.pm}
			d.NAA, d.Kind = c.naa, c.kind
			d.Delete = topology.DeleteCheck{Verdict: "safe_to_unmask", Missing: []string{topology.MissingReplication}}
			if c.kind == "datastore" {
				d.Delete.Verdict = "in_use"
			}
			g.checkDelete(d)
			if d.Delete.Verdict != c.verdict {
				t.Errorf("verdict %s, want %s (%+v)", d.Delete.Verdict, c.verdict, d.Delete)
			}
			if c.hold != "" && !strings.Contains(strings.Join(d.Delete.Hold, " "), c.hold) {
				t.Errorf("holds %q, want %q", d.Delete.Hold, c.hold)
			}
			if c.hold == "" && len(d.Delete.Hold) > 0 {
				t.Errorf("unexpected holds %q", d.Delete.Hold)
			}
			if slices.Contains(d.Delete.Missing, topology.MissingReplication) {
				t.Error("replication still listed as not checked")
			}
			if c.missing != "" && !strings.Contains(strings.Join(d.Delete.Missing, "; "), c.missing) {
				t.Errorf("missing %q, want %q", d.Delete.Missing, c.missing)
			}
		})
	}
}

func TestDeleteGuardNotRead(t *testing.T) {
	g := &delGuard{replErr: "metrics store not configured", naErr: "metrics store not configured"}
	d := &topology.LUNDetail{PowerMax: &topology.PMVolume{Array: "000120000001", StorageGroups: []string{"SG_CL-073"}}}
	d.NAA = "naa.60000970000120000001533030384431"
	d.Delete = topology.DeleteCheck{Verdict: "safe_to_unmask", Missing: []string{topology.MissingReplication}}
	g.checkDelete(d)
	if !strings.Contains(strings.Join(d.Delete.Missing, "; "), "replication not read") {
		t.Errorf("missing %q", d.Delete.Missing)
	}
	items := g.guardReclaim([]topology.ReclaimItem{
		{Kind: "lun", Ref: d.NAA, Array: "000120000001", Groups: []string{"SG_CL-073"}, Safe: true, Reason: "x."},
		{Kind: "powerflex", Name: "v", Reason: "y."},
	})
	if items[0].Safe || !strings.HasSuffix(items[0].Reason, "Replication not checked.") {
		t.Errorf("unread replication: %+v", items[0])
	}
	if items[1].Reason != "y." {
		t.Errorf("PowerFlex item changed: %+v", items[1])
	}
}

func TestGuardReclaim(t *testing.T) {
	g := testGuard()
	in := []topology.ReclaimItem{
		{Kind: "lun", Ref: "naa.60000970000120000001533030384431", Name: "084A1", Array: "000120000001", Groups: []string{"SG_CL-073"},
			SizeBytes: 100 << 30, Detail: "seen by 16 hosts, no datastore or RDM", Reason: "Unmask from 16 hosts and rescan first."},
		{Kind: "datastore", Ref: "naa.600a098038304b733030303630303030", SizeBytes: 4 << 40, Reason: "Check for files."},
	}
	out := g.guardReclaim(in)
	if in[0].Reason != "Unmask from 16 hosts and rescan first." {
		t.Error("the cached candidates were changed")
	}
	byKind := map[string]topology.ReclaimItem{}
	for _, it := range out {
		byKind[it.Kind] = it
	}
	l := byKind["lun"]
	if l.Safe || !strings.HasPrefix(l.Reason, "In SRDF") || !strings.HasPrefix(l.Detail, "replicated") {
		t.Errorf("SRDF lun %+v", l)
	}
	ds := byKind["datastore"]
	if ds.AllocBytes == nil || *ds.AllocBytes != 1<<30 {
		t.Errorf("ONTAP used space not filled: %+v", ds)
	}
	tot := topology.ReclaimTotals(out)
	if tot["datastore"].AllocBytes != 1<<30 || tot["datastore"].AllocKnown != 1 || tot["lun"].AllocKnown != 0 {
		t.Errorf("totals %+v", tot)
	}
}

// A replication read that failed (SRDF, SnapVX or SnapMirror) must not leave
// a green "Yes: nothing maps or uses it" on the LUN page, nor "safe" on the
// Reclaim list: Unisphere answering in part is the normal state on site.
func TestDeleteGuardPartReadNotSafe(t *testing.T) {
	pm := &topology.PMVolume{Array: "000120000009", StorageGroups: []string{"SG_X"}}
	const pmNAA, naNAA = "naa.60000970000120000009533030384431", "naa.600a098038304b733030303630303030"
	cases := []struct {
		name              string
		srdf, snap, sm    bool
		naa               string
		pm                *topology.PMVolume
		verdict, hold     string
		reclaimSafe       bool
		reclaimReasonEnds string
	}{
		{"all read", true, true, true, pmNAA, pm, "safe_to_unmask", "", true, "x."},
		{"SRDF failed", false, true, true, pmNAA, pm, "check_first", "could not read SRDF for it", false, "SRDF not checked (the read failed)."},
		{"SnapVX failed", true, false, true, pmNAA, pm, "check_first", "could not read SnapVX snapshots", false, "SnapVX snapshots not checked (the read failed)."},
		{"both failed", false, false, true, pmNAA, pm, "check_first", "could not read SRDF and SnapVX", false, "SRDF and SnapVX not checked (the read failed)."},
		{"SnapMirror failed", true, true, false, naNAA, nil, "check_first", "could not read SnapMirror", false, "SnapMirror not checked (the read failed)."},
		{"SnapMirror failed, PowerMax device", true, true, false, pmNAA, pm, "safe_to_unmask", "", true, "x."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := testGuard()
			g.repl.srdfRead, g.repl.snapRead, g.repl.smRead = c.srdf, c.snap, c.sm
			d := &topology.LUNDetail{PowerMax: c.pm}
			d.NAA = c.naa
			d.Delete = topology.DeleteCheck{Verdict: "safe_to_unmask", Missing: []string{topology.MissingReplication}}
			g.checkDelete(d)
			if d.Delete.Verdict != c.verdict {
				t.Errorf("verdict %q, want %q (%q)", d.Delete.Verdict, c.verdict, d.Delete.Hold)
			}
			if got := strings.Join(d.Delete.Hold, "; "); (c.hold == "") != (got == "") || !strings.Contains(got, c.hold) {
				t.Errorf("hold %q, want %q", got, c.hold)
			}
			it := topology.ReclaimItem{Kind: "lun", Ref: c.naa, Safe: true, Reason: "x."}
			if c.pm != nil {
				it.Array, it.Groups = c.pm.Array, c.pm.StorageGroups
			}
			out := g.guardReclaim([]topology.ReclaimItem{it})
			if out[0].Safe != c.reclaimSafe || !strings.HasSuffix(out[0].Reason, c.reclaimReasonEnds) {
				t.Errorf("reclaim %+v", out[0])
			}
		})
	}
	// Already in use: the read failure adds no hold line.
	g := testGuard()
	g.repl.srdfRead = false
	d := &topology.LUNDetail{PowerMax: pm}
	d.NAA = pmNAA
	d.Delete = topology.DeleteCheck{Verdict: "in_use", Missing: []string{topology.MissingReplication}}
	g.checkDelete(d)
	if d.Delete.Verdict != "in_use" || len(d.Delete.Hold) != 0 {
		t.Errorf("in use: %+v", d.Delete)
	}
}

func TestArrayReplLine(t *testing.T) {
	repl := &replSet{srdfRead: true, smRead: true, Items: []ReplItem{
		{Kind: "srdf", System: "000120000001", Object: "SG1", Remote: "000197800786", Role: "R1"},
		{Kind: "srdf", System: "000120000001", Object: "SG2", Remote: "000197800786", Role: "R2"},
		{Kind: "snapmirror", System: "dr1", Object: "svm:v", SourceCluster: "prod1"},
	}}
	for _, c := range []struct {
		name  string
		repl  *replSet
		kind  string
		value string
		want  []string
	}{
		{"both sides", repl, "array", "PowerMax 000120000001", []string{"Replication: SRDF 2 storage groups (R1 1, R2 1)", "falls behind"}},
		{"partner only", &replSet{srdfRead: true, smRead: true, Items: repl.Items[:1]}, "array", "000197800786", []string{"R2 side of 1 storage groups"}},
		{"snapmirror dest", repl, "array", "dr1", []string{"1 destination and 0 source"}},
		{"snapmirror src", repl, "array", "PROD1", []string{"0 destination and 1 source"}},
		{"not read", nil, "array", "x", []string{"not known (not read)"}},
		{"read failed", &replSet{}, "array", "x", []string{"not known (the read failed)"}},
		{"none", &replSet{srdfRead: true, smRead: true}, "array", "x", nil},
		{"host", repl, "host", "vc/h", nil},
		{"node", repl, "node", "dr1/dr1-01", []string{"1 destination and 0 source", "those on this node pause"}},
		{"node no srdf", repl, "node", "000120000001/n1", nil},
		{"node no cluster", repl, "node", "dr1-01", nil},
		{"node read failed", &replSet{srdfRead: true}, "node", "dr1/dr1-01", []string{"not known (the read failed)"}},
		{"director", repl, "director", "000120000001/1D", []string{"SRDF 2 storage groups", "if this director has RDF ports"}},
		{"director no snapmirror", repl, "director", "dr1/1D", nil},
	} {
		got := arrayReplLine(c.repl, "", c.kind, c.value)
		if len(c.want) == 0 && got != "" {
			t.Errorf("%s: %q", c.name, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
	}
	g := &delGuard{repl: &replSet{Items: []ReplItem{{Kind: "srdf", System: "A", Object: "SG", Remote: "B", Role: "R2"}}}}
	h := g.holds("A", []string{"SG"}, "")
	if len(h) != 1 || !strings.Contains(h[0].text, "R2 (target)") || !strings.Contains(h[0].text, "breaks protection") {
		t.Errorf("R2 hold %+v", h)
	}
}
