package mds

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestMaskSecrets(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"username admin password 5 $5$abc$def  role network-admin", "username admin password 5 <masked> role network-admin"},
		{"snmp-server community nmsRO group network-operator", "snmp-server community <masked> group network-operator"},
		{"snmp-server user admin network-admin auth md5 0xabc priv aes-128 0xdef localizedkey",
			"snmp-server user admin network-admin auth md5 <masked> priv aes-128 <masked> localizedkey"},
		{"snmp-server user u1 network-operator auth sha 0xabc priv 0xdef localizedkey",
			"snmp-server user u1 network-operator auth sha <masked> priv <masked> localizedkey"},
		{`tacacs-server key 7 "Fewhg1234"`, "tacacs-server key 7 <masked>"},
		{`tacacs-server host 10.1.1.1 key 7 "x"`, "tacacs-server host 10.1.1.1 key 7 <masked>"},
		{"snmp-server host 10.1.1.9 traps version 2c nmsRO udp-port 162", "snmp-server host 10.1.1.9 traps version 2c <masked> udp-port 162"},
		{"snmp-server host 10.1.1.9 informs version 3 priv u3", "snmp-server host 10.1.1.9 informs version 3 priv <masked>"},
		{"radius-server key secret123", "radius-server key <masked>"},
		{"  fcsp dhchap password 0 hunter2", "  fcsp dhchap password 0 <masked>"},
		{"ssh key rsa 2048", "ssh key rsa 2048"},
		{"feature password-strength", "feature password-strength"},
		{"interface fc1/1", "interface fc1/1"},
		{"  switchport description key server des moines", "  switchport description key server des moines"},
	} {
		if got := MaskSecrets(tc.in); got != tc.want {
			t.Errorf("MaskSecrets(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

func TestCleanConfigDropsVolatile(t *testing.T) {
	in := "!Command: show running-config\r\n!Time: Tue Dec  8 01:00:40 2026\n\nversion 9.4(1)  \nsnmp-server community x group network-operator\n"
	want := "version 9.4(1)\nsnmp-server community <masked> group network-operator"
	if got := CleanConfig(in); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestDiffConfigs(t *testing.T) {
	old := strings.Join([]string{
		"feature npiv",
		"port-monitor name p1",
		"  counter tx-credit-not-available rising-threshold 10",
		"zone name z_a vsan 10",
		"    member pwwn 10:00:00:00:00:00:00:01",
		"zone name z_b vsan 10",
		"    member pwwn 10:00:00:00:00:00:00:02",
		"interface fc1/5",
		"  no shutdown",
		"interface fc1/6",
		"  no shutdown",
	}, "\n")
	cur := strings.Join([]string{
		"feature npiv",
		"feature analytics",
		"port-monitor name p1",
		"  counter tx-credit-not-available rising-threshold 20",
		"zone name z_a vsan 10",
		"    member pwwn 10:00:00:00:00:00:00:01",
		"    member pwwn 50:00:00:00:00:00:00:09",
		"zone name z_c vsan 10",
		"    member pwwn 10:00:00:00:00:00:00:03",
		"interface fc1/5",
		"  shutdown",
		"interface fc1/6",
		"  no shutdown",
	}, "\n")
	d := DiffConfigs(old, cur, "sw 2026-12-07", "sw 2026-12-08")
	wantItems := []string{"feature analytics enabled", "port-monitor policy changed", "zone z_a members changed",
		"zone z_b removed", "zone z_c added", "interface fc1/5 shut"}
	got := map[string]bool{}
	for _, it := range d.Items {
		got[it] = true
	}
	for _, w := range wantItems {
		if !got[w] {
			t.Errorf("missing item %q in %v", w, d.Items)
		}
	}
	if d.Added != 6 || d.Removed != 4 {
		t.Errorf("added %d removed %d, want 6 and 4\n%s", d.Added, d.Removed, d.Unified)
	}
	if !strings.HasPrefix(d.Unified, "--- sw 2026-12-07\n+++ sw 2026-12-08\n@@ ") || !strings.Contains(d.Unified, "+  shutdown\n") ||
		!strings.Contains(d.Unified, "-  no shutdown\n") {
		t.Errorf("unified:\n%s", d.Unified)
	}
	if strings.Join(d.Ports, ",") != "fc1/5" || strings.Join(d.Zones, ",") != "z_a,z_b,z_c" {
		t.Errorf("ports %v zones %v", d.Ports, d.Zones)
	}
	if !strings.Contains(d.Summary(), "and 3 more") {
		t.Errorf("summary %q", d.Summary())
	}
	if e := DiffConfigs(old, old, "a", "b"); !e.Empty() || e.Unified != "" || e.Summary() != "no change" {
		t.Errorf("same config: %+v", e)
	}
}

// The diff must be exact: applying it to the old lines gives the new ones.
func TestMyersRoundTrip(t *testing.T) {
	for day := 20000; day < 20040; day++ {
		a := lines(CleanConfig(SampleConfig(SampleSpec{Switch: "s", Fabric: "A", VSAN: 10, Ports: 12, Day: day, Zones: sampleZones()})))
		b := lines(CleanConfig(SampleConfig(SampleSpec{Switch: "s", Fabric: "A", VSAN: 10, Ports: 12, Day: day + 1, Zones: sampleZones()})))
		es, ok := myers(a, b, MaxDiffEdits)
		if !ok {
			t.Fatal("gave up")
		}
		var out, back []string
		for _, e := range es {
			if e.op != '-' {
				out = append(out, b[e.b])
			}
			if e.op != '+' {
				back = append(back, a[e.a])
			}
		}
		if strings.Join(out, "\n") != strings.Join(b, "\n") || strings.Join(back, "\n") != strings.Join(a, "\n") {
			t.Fatalf("day %d: edit script does not rebuild the configs", day)
		}
	}
	// Over the cap: falls back to counts and lines by kind.
	big := func(p string) string {
		var s []string
		for i := range 300 {
			s = append(s, p+string(rune('a'+i%26))+strings.Repeat("x", i))
		}
		return strings.Join(s, "\n")
	}
	if _, ok := myers(lines(big("p")), lines(big("q")), 100); ok {
		t.Fatal("cap not applied")
	}
}

func sampleZones() []Zone {
	return []Zone{
		{Name: "z_esx01_hba0", Members: []string{"10:00:00:00:c9:00:00:01", "50:00:09:70:00:00:00:01", "50:00:09:70:00:00:00:02"}},
		{Name: "z_esx02_hba0", Members: []string{"10:00:00:00:c9:00:00:02", "50:00:09:70:00:00:00:01", "50:00:09:70:00:00:00:02"}},
	}
}

func TestSampleConfigChangesDaily(t *testing.T) {
	spec := SampleSpec{Switch: "mds-a-01", Fabric: "A", VSAN: 10, Ports: 8, Zones: sampleZones()}
	changed := 0
	for day := 20400; day < 20410; day++ {
		spec.Day = day
		a := CleanConfig(SampleConfig(spec))
		spec.Day = day + 1
		b := CleanConfig(SampleConfig(spec))
		d := DiffConfigs(a, b, "a", "b")
		if !d.Empty() {
			changed++
		}
		if strings.Contains(b, "nmsRO") || strings.Contains(b, "Fewhg") || strings.Contains(b, "0x8f1a") {
			t.Fatalf("secret left in the copy:\n%s", b)
		}
	}
	if changed < 9 {
		t.Errorf("only %d of 10 days changed", changed)
	}
}

func TestTwinAndGolden(t *testing.T) {
	a := CleanConfig(SampleConfig(SampleSpec{Switch: "mds-a-01", Fabric: "A", VSAN: 10, Ports: 4, Day: 20400, Zones: sampleZones()}))
	// Same day offset (Index 0) and same policy: only names, WWNs, VSANs differ.
	bz := []Zone{{Name: "z_other_hba1", Members: []string{"10:00:00:00:c9:00:00:11", "50:00:09:70:00:00:00:11", "50:00:09:70:00:00:00:12"}},
		{Name: "z_other2_hba1", Members: []string{"10:00:00:00:c9:00:00:12", "50:00:09:70:00:00:00:11", "50:00:09:70:00:00:00:12"}}}
	b := CleanConfig(SampleConfig(SampleSpec{Switch: "mds-b-01", Fabric: "B", VSAN: 20, Ports: 4, Day: 20400, Zones: bz}))
	if td := CompareTwins(a, "mds-a-01", b, "mds-b-01"); len(td.OnlyHere)+len(td.OnlyTwin) != 0 {
		// VSAN names (VSAN_A_PROD vs VSAN_B_PROD) are names: left out like the rest
		t.Errorf("twins differ: %+v", td)
	}
	drift := CleanConfig(SampleConfig(SampleSpec{Switch: "mds-b-01", Fabric: "B", VSAN: 20, Ports: 4, Day: 20400, Zones: bz, Drift: true}))
	td := CompareTwins(a, "mds-a-01", drift, "mds-b-01")
	if len(td.OnlyTwin) != 1 || !strings.HasPrefix(td.OnlyTwin[0], "port-monitor name fabricmon_edge_policy > counter tx-credit-not-available") {
		t.Errorf("drift: %+v", td)
	}
	if TwinOf("mds-a-01", map[string]string{"mds-a-01": "A", "mds-a-02": "A", "mds-b-01": "B", "mds-b-02": "B"}) != "mds-b-01" {
		t.Error("twin")
	}
	cfgs := map[string]string{"mds-a-01": a, "mds-b-01": b, "mds-b-02": drift}
	fab := map[string]string{"mds-a-01": "A", "mds-b-01": "B", "mds-b-02": "B"}
	r := CheckGolden(GoldenRule{Name: "pm", Match: "port-monitor"}, cfgs, fab)
	if r.Switches != 3 || r.Agree != 2 || len(r.Off) != 1 || r.Off[0].Switch != "mds-b-02" || len(r.Off[0].Missing) != 1 || len(r.Off[0].Extra) != 1 {
		t.Errorf("golden: %+v", r)
	}
	if r := CheckGolden(GoldenRule{Name: "f", Match: "feature ", Fabric: "A"}, cfgs, fab); r.Switches != 1 || r.Agree != 1 {
		t.Errorf("fabric scope: %+v", r)
	}
}

func TestSaveLoadPrune(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	for i := 0; i < 35; i++ {
		at := now.Add(-time.Duration(i) * 24 * time.Hour)
		if err := SaveConfig(dir, &ConfigCopy{Switch: "mds-a-01", Fabric: "A", At: at, Text: "feature npiv"}); err != nil {
			t.Fatal(err)
		}
	}
	if !HasConfig(dir, "mds-a-01", "2026-12-08") || HasConfig(dir, "mds-a-01", "2026-12-09") {
		t.Fatal("HasConfig")
	}
	if err := PruneConfigs(dir, "mds-a-01", ConfigKeep, now); err != nil {
		t.Fatal(err)
	}
	hs, err := LoadConfigs(dir)
	if err != nil || len(hs) != 1 {
		t.Fatal(hs, err)
	}
	h := hs[0]
	if h.Fabric != "A" || len(h.Copies) != 31 || !h.Copies[30].At.Equal(now) || h.Copies[0].Day() != "2026-11-08" {
		t.Errorf("%s %d %v %s", h.Fabric, len(h.Copies), h.Copies[30].At, h.Copies[0].Day())
	}
	if hs, err := LoadConfigs(dir + "/none"); err != nil || len(hs) != 0 {
		t.Error("missing dir")
	}
	_ = os.Remove(dir)
}

// A twin pair at one site names its VSANs per fabric and keeps a persistent
// FCID per logged-in WWN: neither is a difference between twins.
func TestNormalizeForTwinNamesAndFCIDs(t *testing.T) {
	cfg := func(letter, fcid string) string {
		return "vsan database\n  vsan 10 name VSAN_" + letter + "_PROD loadbalancing src-dst-id\n" +
			"fcdomain fcid database\n  vsan 10 wwn 20:00:00:25:b5:0a:00:01 fcid " + fcid + " dynamic\n" +
			"interface fc1/1\n  no shutdown\n"
	}
	for _, tc := range []struct {
		name  string
		a, b  string
		diffs int
	}{
		{"names and fcids only", cfg("A", "0x010000"), cfg("B", "0x070000"), 0},
		{"a real port difference", cfg("A", "0x010000"), strings.Replace(cfg("B", "0x070000"), "  no shutdown", "  shutdown", 1), 2},
		{"load balancing differs", cfg("A", "0x010000"), strings.Replace(cfg("B", "0x070000"), "src-dst-id", "src-dst-ox-id", 1), 2},
	} {
		td := CompareTwins(tc.a, "mds-a01", tc.b, "mds-b01")
		if n := len(td.OnlyHere) + len(td.OnlyTwin); n != tc.diffs {
			t.Errorf("%s: %d differences %+v", tc.name, n, td)
		}
	}
}
