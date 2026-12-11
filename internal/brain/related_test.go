package brain

import "testing"

// A page's related notes match on the cause and the objects, never on generic
// storage words alone (review O9: a NetApp QoS throttle offered "Runbook: remove a LUN").
func TestSearchRelatedSkipsGenericOnly(t *testing.T) {
	b := &Bundle{Files: []File{
		{Path: "knowledge/runbooks/lun-removal.md", Kind: "knowledge", Text: "# Runbook: remove a LUN\n\nUnmask the LUN from the storage group, check no host lost a path, delete the device."},
		{Path: "knowledge/notes/netapp-qos.md", Kind: "knowledge", Text: "# NetApp QoS\n\nA volume at its QoS max throttle limit: raise the policy group or move the LUN."},
		{Path: "knowledge/notes/powermax.md", Kind: "knowledge", Text: "# PowerMax notes\n\nSG_ORA_PROD01 write latency normal is 0.6 ms."},
	}}
	ix := newIndex(b)
	paths := func(hs []Hit) []string {
		var out []string
		for _, h := range hs {
			out = append(out, h.Path)
		}
		return out
	}
	for _, tc := range []struct {
		name, q string
		want    []string
	}{
		{"cause words find the QoS note, not the LUN runbook", "NetApp holds the LUN back on purpose: its QoS limit na-throttle vol_esx_throttle esx-r25-15", []string{"knowledge/notes/netapp-qos.md"}},
		{"generic words alone find nothing", "LUN volume storage disk array VM host", nil},
		{"an object name finds its note", "SG_ORA_PROD01 storage group latency", []string{"knowledge/notes/powermax.md"}},
		{"a removal question still finds the runbook", "remove LUN", []string{"knowledge/runbooks/lun-removal.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := paths(ix.search(tc.q, nil, 5, GenericWords))
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			}
		})
	}
	// Plain search (Ask, brain_search) keeps every word.
	if got := ix.search("LUN storage", nil, 5, nil); len(got) == 0 {
		t.Fatal("plain search lost generic words")
	}
}
