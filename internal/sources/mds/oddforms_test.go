package mds

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// NX-OS copies port descriptions into JSON strings unescaped: one tab or
// "C:\data" in one description made the whole answer (every port's
// counters) unreadable (sansim -fault mds-bad-json).
func TestRepairJSON(t *testing.T) {
	for _, c := range []struct {
		name, in, desc string
		changed        bool
	}{
		{"clean", `{"description":"a \"q\" \\ \t \u00fc"}`, "a \"q\" \\ \t ü", false},
		{"raw tab", "{\"description\":\"esx01\tvmhba2\"}", "esx01\tvmhba2", true},
		{"bad escape", `{"description":"C:\data\x"}`, `C:\data\x`, true},
		{"bad unicode escape", `{"description":"\u12"}`, `\u12`, true},
		{"newline and unicode", "{\"description\":\"Zürich→DC2\nline2\"}", "Zürich→DC2\nline2", true},
		{"trailing backslash", `{"description":"x\`, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, repaired, err := decodeRepair([]byte(c.in))
			if c.desc == "" {
				if err == nil {
					t.Errorf("truncated body read: %v", m)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if repaired != c.changed || m["description"] != c.desc {
				t.Errorf("repaired %v desc %q, want %v %q", repaired, m["description"], c.changed, c.desc)
			}
		})
	}
}

func dec(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Zone members as real fabrics give them: single rows as objects, VSAN as
// a string, pWWNs without colons, a san-port-channel interface member, an
// interface member by domain id (hex), an fcid sent as a number.
func TestParseZonesOddForms(t *testing.T) {
	body := dec(t, `{"TABLE_zoneset":{"ROW_zoneset":{"zoneset_name":"ZS","zoneset_vsan_id":"10",
	 "TABLE_zone":{"ROW_zone":[
	  {"zone_name":"z1","zone_vsan_id":"10","TABLE_zone_member":{"ROW_zone_member":[
	    {"type":"pwwn","wwn":"500009730000A001","dev_alias":"pmax1_fa1"},
	    {"type":"pwwn","wwn":"0x10000000C9000001"},
	    {"type":"interface","intf_port_ch":"san-port-channel 5","wwn":"20:00:00:3a:9c:00:00:00"},
	    {"type":"interface","intf_fc":"FC1/7","domain_id":"0x0a"},
	    {"type":"fcid","fcid":66051},
	    {"type":"symbolic-nodename","symbolic_nodename":"host1"}]}},
	  {"zone_name":"z2","TABLE_zone_member":{"ROW_zone_member":{"type":"pwwn","wwn":"50-00-09-73-00-00-a0-02"}}}]}}}}`)
	zs := ParseZones(body)
	if len(zs) != 2 {
		t.Fatalf("zones %+v", zs)
	}
	z1, z2 := zs[0], zs[1]
	if z1.VSAN != 10 || z2.VSAN != 10 || z1.Zoneset != "ZS" {
		t.Errorf("vsan/zoneset %+v %+v", z1, z2)
	}
	if want := []string{"10:00:00:00:c9:00:00:01", "50:00:09:73:00:00:a0:01"}; !reflect.DeepEqual(z1.Members, want) {
		t.Errorf("z1 members %v, want %v", z1.Members, want)
	}
	if want := []string{"50:00:09:73:00:00:a0:02"}; !reflect.DeepEqual(z2.Members, want) {
		t.Errorf("z2 members %v", z2.Members)
	}
	want := []MemberRef{{FCID: "0x010203"}, {Port: "fc1/7", Domain: 10}, {}, {Port: "san-port-channel5", SWWN: "20:00:00:3a:9c:00:00:00"}}
	got := append([]MemberRef{}, z1.Refs...)
	if z1.Unresolved != 4 || !sameRefs(got, want) {
		t.Errorf("z1 refs %+v (unresolved %d), want %+v", got, z1.Unresolved, want)
	}
	aliases := ParseDeviceAliases(dec(t, `{"TABLE_device_alias_database":{"ROW_device_alias_database":{"dev_alias_name":"h1","pwwn":"10000000C9000001"}}}`))
	if aliases["h1"] != "10:00:00:00:c9:00:00:01" {
		t.Errorf("aliases %v", aliases)
	}
}

func sameRefs(a, b []MemberRef) bool {
	key := func(rs []MemberRef) map[string]bool {
		m := map[string]bool{}
		for _, r := range rs {
			m[refKey(r)] = true
		}
		return m
	}
	return len(a) == len(b) && reflect.DeepEqual(key(a), key(b))
}

func TestParseZonesTextOddForms(t *testing.T) {
	text := `zoneset name ZS vsan 10
  zone name z1 vsan 10
    pwwn 500009730000A001 [pmax1_fa1]
  * fcid 0x010000 [pwwn 10:00:00:00:c9:00:00:01]
    interface san-port-channel 5 swwn 20:00:00:3a:9c:00:00:00
    interface vfc12
    interface fc1/7 domain-id 10
    symbolic-nodename host1
`
	zs := ParseZonesText(text)
	if len(zs) != 1 {
		t.Fatalf("%+v", zs)
	}
	z := zs[0]
	if want := []string{"10:00:00:00:c9:00:00:01", "50:00:09:73:00:00:a0:01"}; !reflect.DeepEqual(z.Members, want) {
		t.Errorf("members %v", z.Members)
	}
	want := []MemberRef{{Port: "san-port-channel5", SWWN: "20:00:00:3a:9c:00:00:00"}, {Port: "vfc12"}, {Port: "fc1/7", Domain: 10}, {}}
	if z.Unresolved != 4 || !sameRefs(z.Refs, want) {
		t.Errorf("refs %+v (unresolved %d), want %+v", z.Refs, z.Unresolved, want)
	}
}

func TestParseFLOGIOddForms(t *testing.T) {
	// One login: the row is an object; vsan a string; fcid a number; pWWN without colons.
	l := ParseFLOGI(dec(t, `{"TABLE_flogi_entry":{"ROW_flogi_entry":{"interface":"fc1/3","vsan":"20","fcid":66051,"port_name":"10000000C9000001","node_name":"20000000c9000001"}}}`))
	want := []Login{{Port: "fc1/3", VSAN: 20, FCID: "0x010203", WWPN: "10:00:00:00:c9:00:00:01", NodeWWN: "20:00:00:00:c9:00:00:01"}}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("%+v", l)
	}
	for f, d := range map[string]int{"0x0a0100": 10, "0x010203": 1, "bad": 0, "": 0} {
		if FCIDDomain(f) != d {
			t.Errorf("FCIDDomain(%q) = %d, want %d", f, FCIDDomain(f), d)
		}
	}
}

// One broken saved inventory (cut short by a full disk, or another shape)
// used to fail LoadDir and with it the whole topology build.
func TestLoadDirSkipsBrokenFile(t *testing.T) {
	dir := t.TempDir()
	good := &Inventory{Switch: "mds-a01", Fabric: "A", Ports: []Port{{Name: "fc1/1"}}}
	if err := good.Save(dir); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"mds-a02.json": `{"switch":"mds-a02","ports":[{"na`, "mds-a03.json": ``, "mds-a04.json": `{"switch":"mds-a04","ports":{"x":1}}`} {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
	}
	invs, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, inv := range invs {
		names = append(names, inv.Switch)
	}
	if strings.Join(names, ",") != "mds-a01" {
		t.Errorf("loaded %v", names)
	}
}

// A switch named like "dc1/mds-a" is saved with the slash replaced; the
// reload after a restart must read the same file (it read "mds-dc1/mds-a.json",
// which never exists, so the old inventory was never used).
func TestLoadSavedSlashInName(t *testing.T) {
	dir := t.TempDir()
	inv := &Inventory{Switch: "dc1/mds-a"}
	if err := inv.Save(dir); err != nil {
		t.Fatal(err)
	}
	if got := loadSaved(dir, "dc1/mds-a"); got == nil || got.Switch != "dc1/mds-a" {
		t.Errorf("loadSaved: %+v", got)
	}
}
