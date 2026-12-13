package vcenter

import (
	"testing"

	"github.com/vmware/govmomi/vim25/types"
)

// A real vCenter's "info" decodes to the struct, not a pointer (v1.1.2 read
// only the pointer and wrote the ds:///vmfs/volumes/ URL as the device).
func TestDatastoreInfoValueOrPointer(t *testing.T) {
	vmfs := types.VmfsDatastoreInfo{Vmfs: &types.HostVmfsVolume{Extent: []types.HostScsiDiskPartition{{DiskName: "naa.600a"}, {DiskName: "naa.600b"}}}}
	nas := types.NasDatastoreInfo{Nas: &types.HostNasVolume{RemoteHost: "10.1.1.1", RemotePath: "/vol/a"}}
	for _, tc := range []struct {
		name string
		val  any
		ext  int
		nas  string
	}{
		{"vmfs value", vmfs, 2, ""},
		{"vmfs pointer", &vmfs, 2, ""},
		{"nas value", nas, 0, "10.1.1.1:/vol/a"},
		{"nas pointer", &nas, 0, "10.1.1.1:/vol/a"},
	} {
		var d Datastore
		d.set(types.PropertyChange{Name: "info", Val: tc.val})
		if len(d.Extents) != tc.ext || d.NAS != tc.nas {
			t.Errorf("%s: extents %v nas %q", tc.name, d.Extents, d.NAS)
		}
	}
}
