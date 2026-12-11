package sim

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/gamelab"
)

// The lab gear takes one Apply and Undo of every allow-listed kind through
// gamelab.New, and writes the settings snippet naming the three systems.
func TestLabGear(t *testing.T) {
	dir := t.TempDir()
	g, err := StartLabGear(dir, "127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	raw, err := os.ReadFile(filepath.Join(dir, "gamelab.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"lab-ntap-01", "lab-mds-01", "lab-vc-01", "type: vcenter", "password_env: SANSET_LAB_PW", "insecure_skip_verify: true", g.ONTAPURL} {
		if !strings.Contains(string(raw), w) {
			t.Errorf("gamelab.yaml lacks %q:\n%s", w, raw)
		}
	}
	sys := map[string]gamelab.System{
		gamelab.ONTAP:   {Name: "lab-ntap-01", Type: gamelab.ONTAP, URL: g.ONTAPURL},
		gamelab.MDS:     {Name: "lab-mds-01", Type: gamelab.MDS, URL: g.MDSURL},
		gamelab.VCenter: {Name: "lab-vc-01", Type: gamelab.VCenter, URL: g.VC.URL()},
	}
	params := map[string]map[string]string{
		"ontap-lun-qos":   {"svm": "svm_lab", "path": "/vol/lab_vol1/lun1", "iops": "100", "policy": "gd_lab_1"},
		"ontap-lif-admin": {"svm": "svm_lab", "lif": "lab_fc_01", "state": "down"},
		"mds-port-speed":  {"port": "fc1/1", "speed": "4000"},
		"mds-port-shut":   {"port": "fc1/1"},
		"mds-zone-member": {"zone": "lab_z_esx02", "vsan": "20", "member": "member pwwn 50:0a:09:82:00:00:00:02", "zoneset": "lab_zs_b"},
		"vc-lun-psp":      {"host": "DC0_C0_H0", "naa": LabNAA, "policy": "VMW_PSP_MRU"},
		"vc-disk-iops":    {"vm": "DC0_C0_RP0_VM1", "disk": "Hard disk 1", "iops": "100"},
		"vc-cpu-limit":    {"vm": "DC0_C0_RP0_VM1", "mhz": "300"},
	}
	ctx := t.Context()
	for _, kind := range gamelab.KindNames() {
		t.Run(kind, func(t *testing.T) {
			spec := gamelab.Kinds[kind]
			s := sys[spec.Type]
			s.Username, s.Password, s.Insecure = LabUser, LabPassword, true
			ex, err := gamelab.New(s)
			if err != nil {
				t.Fatal(err)
			}
			a := gamelab.Action{Kind: kind, System: s.Name, Params: params[kind]}
			b, err := ex.Read(ctx, a)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if err := ex.Apply(ctx, a, b); err != nil {
				t.Fatalf("apply: %v", err)
			}
			if same, _, err := ex.Same(ctx, a, b); err != nil || same {
				t.Fatalf("nothing changed: %v %v", same, err)
			}
			if err := ex.Undo(ctx, a, b); err != nil {
				t.Fatalf("undo: %v", err)
			}
			if same, why, err := ex.Same(ctx, a, b); err != nil || !same {
				t.Fatalf("not back: %q %v", why, err)
			}
		})
	}
}
