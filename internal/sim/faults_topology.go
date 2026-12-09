package sim

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FaultTopologySplitVC: the first vCenter's kuparashit export is split in
// two files that both name that vCenter (an export per datacenter): half
// of its hosts, with their VMs, move to "<vc>-dc2.json". Every datastore
// is in both. Before the fix the topology build failed on the duplicate
// vCenter and the site kept an ever older snapshot.
const FaultTopologySplitVC = "topology-split-vc"

func init() { FaultModes = append(FaultModes, FaultTopologySplitVC) }

// SplitExport applies topology-split-vc to the exports in dir and returns
// the new file.
func SplitExport(dir string) (string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		return "", fmt.Errorf("no exports in %s", dir)
	}
	sort.Strings(files)
	b, err := os.ReadFile(files[0])
	if err != nil {
		return "", err
	}
	var x map[string]json.RawMessage
	if err := json.Unmarshal(b, &x); err != nil {
		return "", err
	}
	var esx, vms map[string]json.RawMessage
	if err := json.Unmarshal(x["esx"], &esx); err != nil {
		return "", err
	}
	if err := json.Unmarshal(x["vms"], &vms); err != nil {
		return "", err
	}
	names := make([]string, 0, len(esx))
	for n := range esx {
		names = append(names, n)
	}
	sort.Strings(names)
	moved := map[string]bool{}
	esxA, esxB := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for i, n := range names {
		if i >= len(names)/2 {
			moved[n] = true
			esxB[n] = esx[n]
		} else {
			esxA[n] = esx[n]
		}
	}
	vmA, vmB := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for n, v := range vms {
		var h struct {
			Hostname string `json:"hostname"`
		}
		_ = json.Unmarshal(v, &h)
		if moved[h.Hostname] {
			vmB[n] = v
		} else {
			vmA[n] = v
		}
	}
	write := func(f string, e, v map[string]json.RawMessage) error {
		y := map[string]json.RawMessage{}
		for k, val := range x {
			y[k] = val
		}
		y["esx"], _ = json.Marshal(e)
		y["vms"], _ = json.Marshal(v)
		out, err := json.Marshal(y)
		if err != nil {
			return err
		}
		return os.WriteFile(f, out, 0o644)
	}
	second := strings.TrimSuffix(files[0], ".json") + "-dc2.json"
	if err := write(files[0], esxA, vmA); err != nil {
		return "", err
	}
	return second, write(second, esxB, vmB)
}
