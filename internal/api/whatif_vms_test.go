package api

import (
	"strings"
	"testing"
)

// What if, vm:name: VM names repeat across vCenters and a bare name takes
// every one. Seen live: vm:vm00002 simulated the VM in vc01 and in vc02 and
// said "1 VM on 5 groups".
func TestWIVMResolved(t *testing.T) {
	for _, c := range []struct {
		got  []string
		in   map[string][]string
		want []string
		not  []string
	}{
		{[]string{"vm00002"}, map[string][]string{"vm00002": {"vc01", "vc02"}}, []string{"2 VMs on 5 groups", "vm00002 is in vc01, vc02: all are simulated"}, []string{"1 VM "}},
		{[]string{"vc01/vm00002"}, map[string][]string{"vc01/vm00002": {"vc01"}}, []string{"1 VM on 5 groups"}, []string{"all are simulated"}},
		{[]string{"a", "vc02/b"}, map[string][]string{"a": {"vc01"}, "vc02/b": {"vc02"}}, []string{"2 VMs on 5 groups"}, []string{"all are simulated"}},
		{[]string{"a"}, nil, []string{"1 VM on 5 groups"}, nil}, // no vCenter list: still counted
	} {
		s := wiVMResolved(c.got, c.in, 5)
		for _, w := range c.want {
			if !strings.Contains(s, w) {
				t.Errorf("%v: %q, want %q", c.got, s, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(s, w) {
				t.Errorf("%v: %q has %q", c.got, s, w)
			}
		}
	}
}
