package ocp

import "testing"

// Handles and attributes as the vendors' driver code writes them:
// csi-powermax controller.go parseCsiID comment (file system form),
// csi-vxflexos service.go getCSIVolume (StorageSystem attribute),
// trident storage_drivers/ontap CreateLUNInternalID / CreateQtreeInternalID.
func TestResolveDriverForms(t *testing.T) {
	for _, tc := range []struct {
		name, driver, handle string
		attrs                map[string]string
		pfSys, pfVol         string
		ontapVol, ontapLUN   string
		proto, unresolved    string
	}{
		{name: "powermax file system is not a missing device", driver: "csi-powermax.dellemc.com",
			handle: "csi-ABC-pmax-448c258b72-ns1-nsx-000120000549-649112ce-742b-b93a-abcd-026048200208"},
		{name: "powerflex handle names the system, StorageSystem holds the id", driver: "csi-vxflexos.dellemc.com",
			handle: "pflex-dc1-a-4a1b3c2d00000006", attrs: map[string]string{"StorageSystem": "7B2F7C3A3FA1E00F"},
			pfSys: "7b2f7c3a3fa1e00f", pfVol: "4a1b3c2d00000006"},
		{name: "trident economy LUN without class backendType", driver: "csi.trident.netapp.io", handle: "pvc-1",
			attrs:    map[string]string{"internalName": "trident_pvc_1", "protocol": "block", "internalID": "/svm/svm1/flexvol/trident_lun_pool_trident_ABCDEFGHIJ/lun/trident_pvc_1"},
			ontapLUN: "trident_pvc_1", proto: "block"},
		{name: "trident nas economy qtree: the FlexVol, not the qtree", driver: "csi.trident.netapp.io", handle: "pvc-2",
			attrs:    map[string]string{"internalName": "trident_pvc_2", "protocol": "file", "internalID": "/svm/svm1/flexvol/trident_qtree_pool_trident_ZXCVBNMLKJ/qtree/trident_pvc_2"},
			ontapVol: "trident_qtree_pool_trident_ZXCVBNMLKJ", proto: "file"},
		{name: "trident ontap-san internalID is a plain FlexVol", driver: "csi.trident.netapp.io", handle: "pvc-3",
			attrs:    map[string]string{"internalName": "trident_pvc_3", "protocol": "block", "internalID": "/svm/svm1/flexvol/trident_pvc_3"},
			ontapVol: "trident_pvc_3", proto: "block"},
	} {
		pv := PV{Name: "pv", Driver: tc.driver, Handle: tc.handle}
		kind := resolve(&pv, tc.attrs, pvHints{})
		if pv.PFSystem != tc.pfSys || pv.PFVolume != tc.pfVol || pv.ONTAPVolume != tc.ontapVol || pv.ONTAPLUN != tc.ontapLUN ||
			pv.Protocol != tc.proto || kind != tc.unresolved || pv.NAA != "" {
			t.Errorf("%s: %+v unresolved %q", tc.name, pv, kind)
		}
	}
}
