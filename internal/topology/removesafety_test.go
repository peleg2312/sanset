package topology

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// The worst answer SANset can give is "safe to remove" for a device that is
// in use. Each case below is a device where one source is missing, stale,
// partial or keyed differently. Only an array that says no host can reach
// the device (an unmapped PowerFlex volume, every OpenShift cluster read)
// may give "safe"; everything else in use is "in_use", and everything
// SANset cannot vouch for is "check_first" with the reason in a hold.
func TestRemoveVerdictNeverSafeOnMissingEvidence(t *testing.T) {
	esx := func(names ...string) []PFMap {
		var out []PFMap
		for _, n := range names {
			out = append(out, PFMap{SDC: n, OS: "Esx"})
		}
		return out
	}
	readMask := &PMMasking{Read: true, Views: []string{"MV_ESX"}}
	pmax := func(sgs []string, m *PMMasking) *PMVolume {
		return &PMVolume{Array: "000120000001", Device: "00A01", SizeBytes: 100 << 30, StorageGroups: sgs, Masking: m}
	}
	unused := func(hosts int) LUNRow { return LUNRow{NAA: "naa.x", Kind: kuparashit.KindUnused, Hosts: hosts} }
	noHost := LUNRow{NAA: "naa.x", Kind: KindNoHost}
	tests := []struct {
		name    string
		d       LUNDetail
		verdict string
		why     string // part of the reason or a hold
	}{
		// The one safe answer.
		{"PowerFlex unmapped, OpenShift read", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{System: "pf1", Name: "v"}, OpenShift: true}, "safe_to_unmask", ""},

		// PowerFlex.
		{"PowerFlex unmapped, OpenShift not read", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{System: "pf1"}}, "check_first", "persistent volume"},
		{"PowerFlex unmapped, one OpenShift cluster stale", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{System: "pf1"}, OpenShiftUnread: []string{"ocp2 (inventory 5h old)"}}, "check_first", "ocp2"},
		{"PowerFlex snapshot", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{System: "pf1", Snapshot: true}, OpenShift: true}, "check_first", "snapshot"},
		{"PowerFlex mapped to a Linux SDC", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{SDCs: []PFMap{{SDC: "db01", OS: "Linux"}}}, OpenShift: true}, "in_use", "non-VMware"},
		{"PowerFlex mapped to a Windows SDC and an ESXi one", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{SDCs: []PFMap{{SDC: "esx1", OS: "Esx"}, {SDC: "w1", OS: "Windows"}}}, OpenShift: true}, "in_use", "w1"},
		{"PowerFlex mapped to ESXi SDCs no host SANset reads reports (other vCenter)", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{SDCs: esx("esx-dr-01", "esx-dr-02")}, OpenShift: true}, "check_first", "esx-dr-01"},
		{"PowerFlex osType spelled ESXi", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{SDCs: []PFMap{{SDC: "e1", OS: "ESXi"}}}, OpenShift: true}, "check_first", "vCenter SANset does not read"},
		{"PowerFlex unmapped but hosts see it (stale PowerFlex read)", LUNDetail{LUNRow: unused(3), PowerFlex: &PFVolume{System: "pf1"}, OpenShift: true}, "check_first", "maps it to no SDC"},
		{"PowerFlex eui datastore", LUNDetail{LUNRow: LUNRow{NAA: "eui.x", Kind: "datastore", Hosts: 4}, DatastoreRefs: []string{"vc1/pf-ds"}, ListedVMs: 3, PowerFlex: &PFVolume{SDCs: esx("e1")}, OpenShift: true}, "in_use", "pf-ds"},

		// PowerMax, hosts see it but no datastore or RDM.
		{"PowerMax unused, masked only to ESXi", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, readMask), OpenShift: true}, "unmask_first", "Unmask"},
		// The vCenter export has no template list or power state: an RDM only a template or powered-off VM maps is not seen.
		{"PowerMax unused: templates and powered-off VMs may be missing from the export", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, readMask), OpenShift: true}, "unmask_first", "template, powered-off or unregistered VM"},
		{"PowerMax unused, view to a Windows/Linux host too", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, &PMMasking{Read: true, Views: []string{"MV"}, Foreign: []string{"IG_WIN01"}}), OpenShift: true}, "check_first", "IG_WIN01"},
		{"PowerMax unused, masking not read", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, &PMMasking{}), OpenShift: true}, "check_first", "were not read"},
		{"PowerMax unused, masking unknown (list read)", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, nil), OpenShift: true}, "check_first", "were not read"},
		{"PowerMax unused, initiators of the host group not read", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, &PMMasking{Read: true, Views: []string{"MV"}, Unread: []string{"HG_ALL"}}), OpenShift: true}, "check_first", "HG_ALL"},
		{"PowerMax unused, view on a parent storage group", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_CHILD"}, &PMMasking{Read: true}), OpenShift: true}, "check_first", "parent storage group"},
		{"PowerMax unused, in no storage group (stale array read)", LUNDetail{LUNRow: unused(2), PowerMax: pmax(nil, &PMMasking{Read: true}), OpenShift: true}, "check_first", "no storage group"},
		{"PowerMax Metro pair: same NAA on two arrays", LUNDetail{LUNRow: unused(2), PowerMax: &PMVolume{Array: "A1", Device: "001", SizeBytes: 1 << 40, StorageGroups: []string{"SG"}, Masking: readMask, Twins: []string{"A2/0F1"}}, OpenShift: true}, "check_first", "A2/0F1"},
		{"PowerMax gatekeeper or vVol protocol endpoint", LUNDetail{LUNRow: unused(8), PowerMax: &PMVolume{Array: "A1", Device: "0FF", SizeBytes: 6 << 20, StorageGroups: []string{"SG"}, Masking: readMask}, OpenShift: true}, "check_first", "protocol endpoint"},
		{"PowerMax unused, OpenShift not read", LUNDetail{LUNRow: unused(2), PowerMax: pmax([]string{"SG_ESX"}, readMask)}, "unmask_first", "Unmask"},

		// PowerMax, no ESXi host sees it.
		{"PowerMax in a view to non-ESXi hosts only", LUNDetail{LUNRow: noHost, PowerMax: pmax([]string{"SG_ORA"}, &PMMasking{Read: true, Views: []string{"MV_ORA"}, Foreign: []string{"IG_ORA"}}), OpenShift: true}, "check_first", "IG_ORA"},
		{"PowerMax SnapVX linked target or R2 in no storage group", LUNDetail{LUNRow: noHost, PowerMax: pmax(nil, readMask), OpenShift: true}, "check_first", "SnapVX"},
		{"PowerMax in a storage group with no view", LUNDetail{LUNRow: noHost, PowerMax: pmax([]string{"SG_SPARE"}, &PMMasking{Read: true}), OpenShift: true}, "check_first", "SG_SPARE"},

		// NetApp: igroups are never read.
		{"NetApp LUN hosts see, no datastore", LUNDetail{LUNRow: unused(2), NetApp: &NALUN{Cluster: "c1", SVM: "s", Volume: "v", LUN: "l"}, OpenShift: true}, "check_first", "igroups"},
		{"NetApp LUN no ESXi host sees (Windows, Linux)", LUNDetail{LUNRow: noHost, NetApp: &NALUN{Cluster: "c1"}, OpenShift: true}, "check_first", "igroups"},

		// No array read at all.
		{"hosts see it, array not read", LUNDetail{LUNRow: unused(4), OpenShift: true}, "check_first", "no array"},
		{"array-only row, array data missing", LUNDetail{LUNRow: noHost, OpenShift: true}, "check_first", "no array"},
		{"unused with no host rows (dropped host)", LUNDetail{LUNRow: unused(0), OpenShift: true}, "check_first", "no array"},
		{"unknown kind", LUNDetail{LUNRow: LUNRow{NAA: "naa.x"}, OpenShift: true}, "check_first", "no array"},

		// VMware and OpenShift use.
		{"datastore with no VM listed (ISOs, templates)", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: "datastore", Hosts: 2}, DatastoreRefs: []string{"vc1/iso"}, OpenShift: true}, "check_first", "files"},
		{"datastore with the same name in two vCenters", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: "datastore", Hosts: 2}, DatastoreRefs: []string{"vc1/ds01", "vc2/ds01"}, ListedVMs: 1, OpenShift: true}, "in_use", "vc2/ds01"},
		{"RDM of a VM", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: "rdm", Hosts: 2}, RDMVMRefs: []string{"vc1/db01"}, OpenShift: true}, "in_use", "db01"},
		{"stale RDM no host sees", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: "rdm", RDMNoHosts: true}, RDMVMRefs: []string{"vc1/db01"}, OpenShift: true}, "remove_mapping_first", "db01"},
		{"datastore and RDM", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: "conflict"}, DatastoreRefs: []string{"vc1/ds"}, RDMVMRefs: []string{"vc1/vm"}}, "do_not_delete", "RDM"},
		{"OpenShift Released PV on it", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: KindOpenShift}, PVCs: []PVCRef{{Cluster: "ocp1", PV: "pv1", Claim: "ns/c", Phase: "Released"}}, PowerMax: pmax([]string{"SG_OCP"}, readMask), OpenShift: true}, "check_first", "Released"},
		{"OpenShift Released PV with a pod still on it", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: KindOpenShift}, PVCs: []PVCRef{{Cluster: "ocp1", PV: "pv1", Claim: "ns/c", Phase: "Released", Pods: []string{"p1"}}}, OpenShift: true}, "in_use", "Released"},
		{"OpenShift Bound PV next to a Released one", LUNDetail{LUNRow: LUNRow{NAA: "naa.x", Kind: KindOpenShift}, PVCs: []PVCRef{{Cluster: "ocp1", PV: "pv1", Phase: "Released"}, {Cluster: "ocp1", PV: "pv2", Phase: "Bound"}}, OpenShift: true}, "in_use", "pv2"},
		{"OpenShift PV on a PowerFlex volume ESXi also maps", LUNDetail{LUNRow: noHost, PVCs: []PVCRef{{Cluster: "ocp1", PV: "pv1"}}, PowerFlex: &PFVolume{SDCs: esx("e1")}, OpenShift: true}, "in_use", "OpenShift"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.d
			got := deleteCheck(&d)
			text := got.Reason + " " + strings.Join(got.Hold, " ")
			if got.Verdict != tc.verdict || !strings.Contains(text, tc.why) {
				t.Errorf("got %s %q holds %q, want %s with %q", got.Verdict, got.Reason, got.Hold, tc.verdict, tc.why)
			}
			if got.Verdict == "safe_to_unmask" && len(got.Hold) > 0 {
				t.Errorf("safe with holds: %+v", got)
			}
			if got.Verdict == "check_first" && got.Reason == "" {
				t.Errorf("check first without a reason")
			}
		})
	}
}

// The LUN page reads who a device's storage groups are masked to: an
// initiator group with a WWPN that is no ESXi HBA (case and colon forms
// normalised), or whose initiators were not read, is named.
func TestPMaxMaskingForDeleteCheck(t *testing.T) {
	const pmDev = "naa.60000970000120000001533030303031"
	esx1 := unisphere.InitiatorGroup{ID: "IH_esx1", WWPNs: []string{"20:00:00:25:b5:0a:00:01", "20:00:00:25:B5:0B:00:01"}}
	win := unisphere.InitiatorGroup{ID: "IH_win", WWPNs: []string{"10000090FA000001"}}
	pg := []unisphere.PortGroup{{ID: "PG", Ports: []string{"FA-1D:4"}}}
	view := func(id, sg, ig string) unisphere.MaskingView {
		return unisphere.MaskingView{ID: id, SG: sg, PG: "PG", IG: ig}
	}
	for _, tc := range []struct {
		name            string
		mask            *unisphere.Masking
		read            bool
		views           int
		foreign, unread []string
	}{
		{"ESXi only", &unisphere.Masking{Views: []unisphere.MaskingView{view("MV1", "SG1", "IH_esx1")}, PortGroups: pg, Initiators: []unisphere.InitiatorGroup{esx1}}, true, 1, nil, nil},
		{"Windows host too", &unisphere.Masking{Views: []unisphere.MaskingView{view("MV1", "SG1", "IH_esx1"), view("MV2", "SG1", "IH_win")}, PortGroups: pg, Initiators: []unisphere.InitiatorGroup{esx1, win}}, true, 2, []string{"IH_win"}, nil},
		{"initiators not read", &unisphere.Masking{Views: []unisphere.MaskingView{view("MV1", "SG1", "HG_all")}, PortGroups: pg}, true, 1, nil, []string{"HG_all"}},
		{"other storage group's view only", &unisphere.Masking{Views: []unisphere.MaskingView{view("MV1", "SG_X", "IH_win")}, PortGroups: pg, Initiators: []unisphere.InitiatorGroup{win}}, true, 0, nil, nil},
		{"masking not read", nil, false, 0, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := impactEstateMask(t, nil, tc.mask)
			d, err := s.LUN(context.Background(), pmDev)
			if err != nil || d.PowerMax == nil || d.PowerMax.Masking == nil {
				t.Fatalf("%v %+v", err, d)
			}
			m := d.PowerMax.Masking
			if m.Read != tc.read || len(m.Views) != tc.views || !slices.Equal(m.Foreign, tc.foreign) && len(m.Foreign)+len(tc.foreign) > 0 ||
				!slices.Equal(m.Unread, tc.unread) && len(m.Unread)+len(tc.unread) > 0 {
				t.Errorf("masking %+v", m)
			}
		})
	}
}

// "Not checked: non-VMware hosts in masking views" only where the array does
// not name every host it gives the device to.
func TestDeleteCheckNonVMwareHostsCovered(t *testing.T) {
	const miss = "non-VMware hosts in masking views"
	noHost := LUNRow{NAA: "naa.x", Kind: KindNoHost}
	unused := LUNRow{NAA: "naa.x", Kind: "unused", Hosts: 2}
	pm := func(m *PMMasking) *PMVolume {
		return &PMVolume{Array: "A1", Device: "001", SizeBytes: 1 << 30, StorageGroups: []string{"SG"}, Masking: m}
	}
	for _, tc := range []struct {
		name    string
		d       LUNDetail
		missing bool
	}{
		{"PowerFlex: SDC mappings name every host", LUNDetail{LUNRow: noHost, PowerFlex: &PFVolume{System: "pf1"}, OpenShift: true}, false},
		{"PowerMax masking read", LUNDetail{LUNRow: unused, PowerMax: pm(&PMMasking{Read: true, Views: []string{"MV"}}), OpenShift: true}, false},
		{"PowerMax initiators not read", LUNDetail{LUNRow: unused, PowerMax: pm(&PMMasking{Read: true, Views: []string{"MV"}, Unread: []string{"HG"}}), OpenShift: true}, true},
		{"PowerMax masking not read", LUNDetail{LUNRow: unused, PowerMax: pm(nil), OpenShift: true}, true},
		{"no array", LUNDetail{LUNRow: unused, OpenShift: true}, true},
	} {
		d := tc.d
		c := deleteCheck(&d)
		if slices.Contains(c.Missing, miss) != tc.missing {
			t.Errorf("%s: missing %v", tc.name, c.Missing)
		}
	}
}
