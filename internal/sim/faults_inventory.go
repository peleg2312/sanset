package sim

import (
	"os"
	"path/filepath"
)

// Topology input fault modes (docs/simulation.md): what the collector's
// inventory folder and the sources' lists look like on a real site and the
// tidy fake never makes.
const (
	// FaultTopologyBrokenInventory: the inventory folder holds one unreadable
	// saved file per kind (an empty PowerMax file as a power loss leaves it, a
	// PowerFlex file cut short, an OpenShift file of another shape, a UCS
	// file with an HTML page). Before the fix any of them failed every
	// topology build and the site kept an ever older snapshot.
	FaultTopologyBrokenInventory = "topology-broken-inventory"
	// FaultPFDupVolume: pflex-01 lists its first volume twice. Before the
	// fix the topology build failed on the volume table's unique key.
	FaultPFDupVolume = "pflex-dup-volume"
)

func init() {
	FaultModes = append(FaultModes, FaultTopologyBrokenInventory, FaultPFDupVolume)
}

// BrokenInventoryFiles are the files topology-broken-inventory writes.
var BrokenInventoryFiles = map[string]string{
	"powermax-sim-broken.json":  "",
	"powerflex-sim-broken.json": `{"name":"sim-broken","volumes":[{"id":"0`,
	"ocp-sim-broken.json":       `{"cluster":"sim-broken","pvs":{"name":"pv1"}}`,
	"ucs-sim-broken.json":       "<html><body>502 Bad Gateway</body></html>",
}

// WriteBrokenInventory applies topology-broken-inventory to the inventory
// folder dir.
func WriteBrokenInventory(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, body := range BrokenInventoryFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// pfDupVolume is the first volume again (pflex-dup-volume, pflex-01).
func (e *Estate) pfDupVolume(idx int, list []any) []any {
	if !e.Fault(FaultPFDupVolume) || idx != 0 || len(list) == 0 {
		return nil
	}
	return list[:1:1]
}
