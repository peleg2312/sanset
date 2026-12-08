package topology

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"9.3(9)", "9.4(2)", -1},
		{"9.4(2)", "9.3(9)", 1},
		{"8.0.3-24022510", "8.0.3-24280767", -1},
		{"10.1.0.2", "10.1.0.2", 0},
		{"4.5.2", "4.5.10", -1},
		{"6079.175.0", "5978.711.711", 1},
	} {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestRolloutRef(t *testing.T) {
	r := RolloutRef("ESXi", "8.0.3-24022510", "8.0.3-24280767")
	c, f, to, ok := ParseRolloutRef(r)
	if !ok || c != "ESXi" || f != "8.0.3-24022510" || to != "8.0.3-24280767" {
		t.Fatalf("round trip: %q -> %q %q %q %v", r, c, f, to, ok)
	}
	if _, _, _, ok := ParseRolloutRef("switch:mds-a1"); ok {
		t.Fatal("not a rollout ref")
	}
}

// A switch's NX-OS and a host's ESXi build change between two builds: two
// "version" changes; a version read in one build only is not a change.
func TestVersionChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	set := func(e estate, nxos, esxi string) estate {
		for _, f := range e.in.Fabric {
			f.Version = "9.3(9)"
			if f.Switch == "mds-a1" {
				f.Version = nxos
			}
		}
		vc := e.ex[0]
		for n, h := range vc.ESX {
			h.Build = "8.0.3-24022510"
			if n == "esx-00-000-01" {
				h.Build = esxi
			}
			vc.ESX[n] = h
		}
		return e
	}
	e := set(smallEstate(), "9.3(9)", "")
	e.in.At = t0
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	e = set(smallEstate(), "9.3(9)", "8.0.3-24022510") // first read: not a change
	e.in.At = t0.Add(time.Hour)
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	e = set(smallEstate(), "9.4(2)", "8.0.3-24280767")
	e.in.At = t0.Add(2 * time.Hour)
	if _, err := Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	vs, err := s.Versions(ctx)
	if err != nil || len(vs) == 0 {
		t.Fatalf("versions: %d, %v", len(vs), err)
	}
	ch, err := s.VersionChanges(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]VersionChange{}
	for _, c := range ch {
		got[c.Ref] = c
	}
	if len(ch) != 2 {
		t.Fatalf("want 2 version changes, got %+v", ch)
	}
	if c := got["switch:mds-a1"]; c.Component != CompNXOS || c.From != "9.3(9)" || c.To != "9.4(2)" || !c.At.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("switch change: %+v", c)
	}
	var host VersionChange
	for r, c := range got {
		if r != "switch:mds-a1" {
			host = c
		}
	}
	if host.Component != CompESXi || host.To != "8.0.3-24280767" || host.Name != "esx-00-000-01" {
		t.Errorf("host change: %+v", host)
	}
}
