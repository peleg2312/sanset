package gamelab

import (
	"context"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

func init() { jobPoll = 5 * time.Millisecond }

func labSys(name, typ, u string) System {
	return System{Name: name, Type: typ, URL: u, Username: sim.LabUser, Password: sim.LabPassword, Insecure: true}
}

func act(kind, sys string, kv ...string) Action {
	p := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i]] = kv[i+1]
	}
	return Action{Kind: kind, System: sys, Params: p}
}

// roundTrip runs Read, Apply, changed(), Undo, Same and checks the state is
// back; Apply and Undo run twice to show they are idempotent.
func roundTrip(t *testing.T, ex Executor, a Action, changed func() bool) State {
	t.Helper()
	ctx := context.Background()
	b, err := ex.Read(ctx, a)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := ex.Apply(ctx, a, b); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := ex.Apply(ctx, a, b); err != nil {
		t.Fatalf("apply again: %v", err)
	}
	if !changed() {
		t.Fatalf("apply changed nothing")
	}
	if ok, why, err := ex.Same(ctx, a, b); err != nil || ok {
		t.Fatalf("same after apply: %v %q %v", ok, why, err)
	}
	if err := ex.Undo(ctx, a, b); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if err := ex.Undo(ctx, a, b); err != nil {
		t.Fatalf("undo again: %v", err)
	}
	if ok, why, err := ex.Same(ctx, a, b); err != nil || !ok {
		t.Fatalf("same after undo: %v %q %v", ok, why, err)
	}
	return b
}

func TestGamelabCheckRejects(t *testing.T) {
	ontap := httptest.NewTLSServer(sim.NewLabONTAP())
	defer ontap.Close()
	exs := map[string]System{
		ONTAP:   labSys("lab-ntap-01", ONTAP, ontap.URL),
		MDS:     labSys("lab-mds-01", MDS, "https://127.0.0.1:1"),
		VCenter: labSys("lab-vc-01", VCenter, "https://127.0.0.1:1"),
	}
	cases := []struct {
		name string
		typ  string
		a    Action
		want string
	}{
		{"unknown kind", ONTAP, act("ontap-vol-delete", "", "svm", "s"), "not an allowed action"},
		{"wrong type", MDS, act("ontap-lif-admin", "", "svm", "s", "lif", "l", "state", "down"), "runs on ontap"},
		{"missing param", MDS, act("mds-port-shut", ""), "needs port"},
		{"extra param", MDS, act("mds-port-shut", "", "port", "fc1/1", "cmd", "x"), "takes no cmd"},
		{"semicolon", MDS, act("mds-port-shut", "", "port", "fc1/1 ; reload"), "not allowed"},
		{"newline", MDS, act("mds-zone-member", "", "zone", "z", "vsan", "10", "zoneset", "zs", "member", "member pwwn 20:00:00:25:b5:aa:00:01\nreload"), "not allowed"},
		{"space in port", MDS, act("mds-port-shut", "", "port", "fc1/1 reload"), "port must be"},
		{"member prefix", MDS, act("mds-zone-member", "", "zone", "z", "vsan", "10", "zoneset", "zs", "member", "pwwn 20:00:00:25:b5:aa:00:01"), "member must be"},
		{"member extra words", MDS, act("mds-zone-member", "", "zone", "z", "vsan", "10", "zoneset", "zs", "member", "member pwwn 20:00:00:25:b5:aa:00:01 exit"), "member must be"},
		{"vsan range", MDS, act("mds-zone-member", "", "zone", "z", "vsan", "5000", "zoneset", "zs", "member", "member fcalias a"), "1-4094"},
		{"zone name", MDS, act("mds-zone-member", "", "zone", "z!x", "vsan", "10", "zoneset", "zs", "member", "member fcalias a"), "zone must be"},
		{"speed", MDS, act("mds-port-speed", "", "port", "fc1/1", "speed", "fast"), "speed must be"},
		{"lun path", ONTAP, act("ontap-lun-qos", "", "svm", "s", "path", "/vol/v/../x?y", "iops", "10", "policy", "p"), "path must be"},
		{"iops zero", ONTAP, act("ontap-lun-qos", "", "svm", "s", "path", "/vol/v/l", "iops", "0", "policy", "p"), "iops must be"},
		{"lif state", ONTAP, act("ontap-lif-admin", "", "svm", "s", "lif", "l", "state", "off"), "up or down"},
		{"psp", VCenter, act("vc-lun-psp", "", "host", "h", "naa", "naa.6000", "policy", "VMW_PSP_X"), "policy must be"},
		{"naa", VCenter, act("vc-lun-psp", "", "host", "h", "naa", "6000", "policy", "VMW_PSP_RR"), "naa must be"},
		{"disk label", VCenter, act("vc-disk-iops", "", "vm", "v", "disk", "disk0", "iops", "10"), "disk must be"},
		{"limit", VCenter, act("vc-cpu-limit", "", "vm", "v", "mhz", "-2"), "mhz must be"},
		{"other system", ONTAP, act("ontap-lif-admin", "lab-ntap-02", "svm", "s", "lif", "l", "state", "down"), "is for"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ex, err := New(exs[c.typ])
			if err != nil {
				t.Fatal(err)
			}
			_, perr := ex.Preview(c.a)
			_, rerr := ex.Read(context.Background(), c.a)
			aerr := ex.Apply(context.Background(), c.a, State{})
			uerr := ex.Undo(context.Background(), c.a, State{})
			for _, err := range []error{perr, rerr, aerr, uerr} {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("want error with %q, got %v", c.want, err)
				}
			}
		})
	}
	if _, err := New(System{Type: "powermax"}); err == nil {
		t.Error("no executor for powermax expected")
	}
}

// The collectors and sources never import gamelab: lab mode cannot become
// a path for a collector to change a source.
func TestGamelabImportGuard(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not found")
	}
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..")
	cmd := exec.Command(gobin, "list", "-deps", "./internal/collector/...", "./internal/sources/...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.HasSuffix(p, "/internal/gamelab") {
			t.Fatalf("a collector or source depends on %s", p)
		}
	}
	if !strings.Contains(string(out), "/internal/sources/mds") {
		t.Fatalf("go list listed no sources: %.300s", out)
	}
}
