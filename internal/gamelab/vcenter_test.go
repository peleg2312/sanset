package gamelab

import (
	"context"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestGamelabVCenter(t *testing.T) {
	vc, err := sim.StartLabVCenter("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vc.Close()
	ex, err := New(labSys("lab-vc-01", VCenter, vc.URL()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	read := func(a Action, k string) string {
		s, err := ex.Read(ctx, a)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return s[k]
	}
	const host, vm = "DC0_C0_H0", "DC0_C0_RP0_VM0"
	cases := []struct {
		name   string
		a      Action
		key    string
		before string
		after  string
	}{
		{"lun psp", act("vc-lun-psp", "lab-vc-01", "host", host, "naa", sim.LabNAA, "policy", "VMW_PSP_MRU"), "policy", "VMW_PSP_RR", "VMW_PSP_MRU"},
		{"disk iops", act("vc-disk-iops", "lab-vc-01", "vm", vm, "disk", "Hard disk 1", "iops", "200"), "iops", "-1", "200"},
		{"cpu limit", act("vc-cpu-limit", "lab-vc-01", "vm", vm, "mhz", "500"), "mhz", "-1", "500"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := roundTrip(t, ex, c.a, func() bool { return read(c.a, c.key) == c.after })
			if b[c.key] != c.before {
				t.Errorf("before %v, want %s=%s", b, c.key, c.before)
			}
			if got := read(c.a, c.key); got != c.before {
				t.Errorf("after undo %s=%s", c.key, got)
			}
		})
	}
	// The other host's policy did not move with the first one's.
	if got := read(act("vc-lun-psp", "", "host", "DC0_C0_H1", "naa", sim.LabNAA, "policy", "VMW_PSP_MRU"), "policy"); got != "VMW_PSP_RR" {
		t.Errorf("other host policy %s", got)
	}
	if _, err := ex.Read(ctx, act("vc-cpu-limit", "", "vm", "no_such_vm", "mhz", "1")); err == nil || !strings.Contains(err.Error(), "no VirtualMachine") {
		t.Errorf("missing VM: %v", err)
	}
	p, err := ex.Preview(cases[0].a)
	if err != nil || p.Calls[0] != "HostStorageSystem.SetMultipathLunPolicy("+sim.LabNAA+", VMW_PSP_MRU) on host "+host {
		t.Errorf("preview %+v %v", p, err)
	}
}
