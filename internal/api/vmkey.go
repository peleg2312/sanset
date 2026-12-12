package api

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// VM names repeat across vCenters, so every VM metric is keyed by vCenter
// and name: vmKey(vc, name) = "vc/name", the same form as the topology's VM
// refs. Aria VM series carry the labels vc and vm. vc is empty on series
// written before the label existed and for VMs whose vCenter the collector
// could not map; those are matched by name only when that name belongs to
// exactly one VM in the topology (vmIndex.resolve), else they are dropped:
// a number that may be another VM's is worse than none.
//
// One VM's number is max by (vc, vm), never sum by (vc, vm), IOPS too: two
// Aria sources may report the same vCenter (an Aria migration, both nodes
// of one cluster configured), and a sum counts that VM twice.

// vmKey names one VM in metric maps.
func vmKey(vc, name string) string { return vc + "/" + name }

// vmKeyOf is the key of a VM series (labels vc and vm). Group VM queries
// by (vc, vm) so it sees both.
func vmKeyOf(l map[string]string) string { return vmKey(l["vc"], l["vm"]) }

// splitVMKey is vmKey reversed (vCenter names hold no "/").
func splitVMKey(k string) (vc, name string) {
	vc, name, _ = strings.Cut(k, "/")
	return vc, name
}

// vmIndex maps each VM name of a snapshot to its vCenter, or to "" when the
// name is in more than one vCenter. nil (no snapshot) resolves nothing
// without a vCenter.
type vmIndex map[string]string

// vmNameIndex is the snapshot's vmIndex, built once per snapshot.
func (s *Server) vmNameIndex(t *topology.Snapshot) vmIndex {
	if t == nil {
		return nil
	}
	n, err := s.vmNameCache.get(t, "names", func() (vmIndex, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		keys, err := t.VMKeys(ctx, topology.VMFilter{})
		if err != nil {
			return nil, err
		}
		return newVMIndex(keys), nil
	})
	if err != nil {
		return nil
	}
	return n
}

// vmKeySet is every VM key ("vc/name") of a snapshot, built once per
// snapshot; nil without a snapshot or when it cannot be read.
func (s *Server) vmKeySet(t *topology.Snapshot) map[string]bool {
	if t == nil {
		return nil
	}
	m, err := s.vmSetCache.get(t, "keys", func() (map[string]bool, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		keys, err := t.VMKeys(ctx, topology.VMFilter{})
		if err != nil {
			return nil, err
		}
		m := make(map[string]bool, len(keys))
		for _, k := range keys {
			m[vmKey(k.VC, k.Name)] = true
		}
		return m, nil
	})
	if err != nil {
		return nil
	}
	return m
}

func newVMIndex(keys []topology.VMKey) vmIndex {
	n := make(vmIndex, len(keys))
	many := map[string]bool{} // names seen in two vCenters: "" stays, a third must not revive them
	for _, k := range keys {
		if many[k.Name] {
			continue
		}
		if have, ok := n[k.Name]; ok && have != k.VC {
			n[k.Name] = ""
			many[k.Name] = true
		} else {
			n[k.Name] = k.VC
		}
	}
	return n
}

// resolve is the VM key a series key stands for: itself when it names its
// vCenter; for a series without one, the only VM of that name, else "".
func (n vmIndex) resolve(k string) string {
	vc, name := splitVMKey(k)
	if vc != "" {
		return k
	}
	if vc = n[name]; vc == "" {
		return ""
	}
	return vmKey(vc, name)
}

// unique reports whether a series without vc for this VM can only be its own.
func (n vmIndex) unique(vc, name string) bool { return vc != "" && n[name] == vc }

// get is one VM's value in a map keyed by vmKeyOf (not canon'd): its own
// series, else the series without vCenter when its name is unique.
func (n vmIndex) get(m map[string]float64, vc, name string) (float64, bool) {
	if v, ok := m[vmKey(vc, name)]; ok {
		return v, true
	}
	if n.unique(vc, name) {
		v, ok := m[vmKey("", name)]
		return v, ok
	}
	return 0, false
}

// canon re-keys a metric map (keys from vmKeyOf) by VM key. A series that
// names its vCenter wins over one matched by name only.
func (n vmIndex) canon(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	var byName []string
	for k, v := range m {
		if vc, _ := splitVMKey(k); vc != "" {
			out[k] = v
		} else {
			byName = append(byName, k)
		}
	}
	for _, k := range byName {
		if r := n.resolve(k); r != "" {
			if _, ok := out[r]; !ok {
				out[r] = m[k]
			}
		}
	}
	return out
}

// sel is a PromQL selector for the series of these VMs (keys "vc/name"):
// their vCenters and names, plus vc="" when a name is unique, so older
// series still count. It may match other pairs (vc01/a with vc02/b also
// matches vc01/b); callers group by (vc, vm), canon the result and keep
// only the keys they asked for.
func (n vmIndex) sel(keys []string) string {
	var vcs, names []string
	blank := false
	for _, k := range keys {
		vc, name := splitVMKey(k)
		vcs, names = append(vcs, vc), append(names, name)
		blank = blank || n.unique(vc, name)
	}
	vcs = uniq(vcs)
	if blank {
		vcs = append(vcs, "")
	}
	return fmt.Sprintf("{vc=~%s,vm=~%s}", metricRE(vcs), metricRE(uniq(names)))
}

// sel1 is the selector for one VM: exact, so an aggregate over it (max,
// sum) never takes in a namesake from another vCenter.
func (n vmIndex) sel1(vc, name string) string {
	if n.unique(vc, name) {
		return fmt.Sprintf("{vc=~%s,vm=%s}", strconv.Quote("|"+regexp.QuoteMeta(vc)), strconv.Quote(name))
	}
	return fmt.Sprintf("{vc=%s,vm=%s}", strconv.Quote(vc), strconv.Quote(name))
}

// pick is canon, keeping only the VMs asked for (a selector from sel may
// match namesakes in the other vCenters asked for).
func (n vmIndex) pick(m map[string]float64, keys []string) map[string]float64 {
	c := n.canon(m)
	out := make(map[string]float64, len(keys))
	for _, k := range keys {
		if v, ok := c[k]; ok {
			out[k] = v
		}
	}
	return out
}
