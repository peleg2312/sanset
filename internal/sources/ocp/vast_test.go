package ocp

import "testing"

// TestResolveVAST: every VAST CSI release's PV shape (see VASTRef).
func TestResolveVAST(t *testing.T) {
	cls := storageClass{Parameters: map[string]string{"root_export": "/k8s", "vip_pool_name": "vippool-1"}}
	tests := []struct {
		name, driver, handle string
		attrs                map[string]string
		class                storageClass
		want                 VASTRef
	}{
		{"2.0 bare handle, class gives the root", "csi.vastdata.com", "pvc-1", nil, cls,
			VASTRef{Kind: "file", Path: "/k8s/pvc-1", Root: "/k8s", Volume: "pvc-1", VIPPool: "vippool-1", Protocol: "nfs"}},
		{"2.0 migrated: export_path", "csi.vastdata.com", "pvc-2", map[string]string{"export_path": "k8s/old/pvc-2", "root_export": "/k8s/old", "vip_pool_name": "p"}, storageClass{},
			VASTRef{Kind: "file", Path: "/k8s/old/pvc-2", Root: "/k8s/old", Volume: "pvc-2", VIPPool: "p", Protocol: "nfs"}},
		{"2.5 with cluster and ids", "csi.vastdata.com", "pvc-3@vast-dc1", map[string]string{"root_export": "/k8s", "volume_name": "pvc-3", "quota_id": "42", "view_id": "7", "tenant_id": "1", "vip_pool_fqdn": "vip.example", "protocol": "NFS4", "view_policy": "default"}, storageClass{},
			VASTRef{Kind: "file", Cluster: "vast-dc1", Path: "/k8s/pvc-3", Root: "/k8s", Volume: "pvc-3", QuotaID: "42", ViewID: "7", Tenant: "1", VIPPool: "vip.example", Protocol: "nfs4", ViewPolicy: "default"}},
		{"camelCase attributes", "csi.vastdata.com", "pvc-4", map[string]string{"rootExport": "/k8s", "vipPoolName": "p2"}, storageClass{},
			VASTRef{Kind: "file", Path: "/k8s/pvc-4", Root: "/k8s", Volume: "pvc-4", VIPPool: "p2", Protocol: "nfs"}},
		{"block", "block.csi.vastdata.com", "ns1/pvc-5", map[string]string{"subsystem": "k8s-sub", "transport_type": "TCP", "nguid": "2E1DE820-8659-2217-8C87-260002000000", "volume_id": "88", "tenant_name": "default", "subsystem_nqn": "nqn.x"}, storageClass{},
			VASTRef{Kind: "block", Volume: "ns1/pvc-5", VolumeID: "88", NGUID: "2e1de820865922178c87260002000000", Tenant: "default", Subsystem: "k8s-sub", Protocol: "tcp"}},
		{"block by renamed driver, nguid only", "block.vastdata.example", "pvc-6", map[string]string{"nguid": "abcd"}, storageClass{},
			VASTRef{Kind: "block", Volume: "pvc-6", NGUID: "abcd"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pv := PV{Driver: tc.driver, Handle: tc.handle}
			if tc.driver == "block.vastdata.example" {
				pv.Driver = "block.csi.vastdata.com"
			}
			resolve(&pv, tc.attrs, pvHints{class: tc.class})
			if pv.VAST == nil || *pv.VAST != tc.want {
				t.Errorf("got %+v\nwant %+v", pv.VAST, tc.want)
			}
		})
	}
}
