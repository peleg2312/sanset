package mds

import (
	"testing"
	"time"
)

// Smart zoning prints a role after each member; a device-alias member with a
// role was dropped (the alias pattern wanted the line to end with the name).
func TestParseZonesTextSmartRoles(t *testing.T) {
	txt := `zoneset name ZS_A vsan 10
  zone name esx01_ntap vsan 10
  * fcid 0x010001 [device-alias esx01_hba0] init
    device-alias ntap_lif_a1 target
    device-alias ntap_lif_a2 target
    pwwn 20:01:00:a0:98:6e:00:40 [ntap_lif_a3] target
`
	zs := ParseZonesText(txt)
	if len(zs) != 1 {
		t.Fatalf("zones %+v", zs)
	}
	z := zs[0]
	if len(z.Members) != 1 || z.Members[0] != "20:01:00:a0:98:6e:00:40" {
		t.Errorf("members %v", z.Members)
	}
	aliases := map[string]bool{}
	for _, r := range z.Refs {
		if r.Alias != "" {
			aliases[r.Alias] = true
		}
	}
	for _, a := range []string{"esx01_hba0", "ntap_lif_a1", "ntap_lif_a2"} {
		if !aliases[a] {
			t.Errorf("alias %s not kept: refs %+v", a, z.Refs)
		}
	}
}

// fcalias members: expanded ones count by their pWWNs; one the zoneset does
// not expand is resolved from "show fcalias".
func TestFCAliasMembers(t *testing.T) {
	txt := `zoneset name ZS_A vsan 10
  zone name esx01_ntap vsan 10
    fcalias name esx01_hba0 vsan 10 init
      pwwn 20:00:00:25:b5:01:fe:00
    fcalias name ntap_lifs vsan 10 target
`
	zs := ParseZonesText(txt)
	if len(zs) != 1 || len(zs[0].Members) != 1 || !HasFCAliasRefs(zs) {
		t.Fatalf("zones %+v", zs)
	}
	pw, al := ParseFCAliases("fcalias name ntap_lifs vsan 10\n  pwwn 20:01:00:a0:98:6e:00:40\n  pwwn 20:02:00:a0:98:6e:00:41\n\nfcalias name other vsan 20\n  device-alias x\n")
	ResolveFCAliases(zs, pw, al)
	if z := zs[0]; len(z.Members) != 3 || z.Unresolved != 0 || len(z.Refs) != 0 {
		t.Errorf("resolved %+v", z)
	}
}

// Roles and fcalias names are kept, text and JSON, in every member form.
func TestSmartRolesAndFCAliasNames(t *testing.T) {
	txt := `zoneset name ZS_A vsan 10
  zone name esx01_pmax vsan 10
    fcalias name esx01_hba0 vsan 10 init
      * fcid 0x010001 [pwwn 20:00:00:25:b5:01:fe:00]
    fcalias name pmax1_fa vsan 10 target
      pwwn 50:00:09:73:00:00:00:01
      pwwn 50:00:09:73:00:00:00:02
    pwwn 50:00:09:73:00:00:00:03 [pmax1_fa3] target
    pwwn 50:00:09:73:00:00:00:04
    device-alias ntap_lif_a1 init
  zone name old_style vsan 10
    pwwn 20:00:00:25:b5:01:fe:09
`
	zs := ParseZonesText(txt)
	if len(zs) != 2 {
		t.Fatalf("zones %+v", zs)
	}
	z := zs[0]
	want := map[string]string{"20:00:00:25:b5:01:fe:00": "init", "50:00:09:73:00:00:00:01": "target", "50:00:09:73:00:00:00:02": "target", "50:00:09:73:00:00:00:03": "target"}
	for w, r := range want {
		if z.Roles[w] != r {
			t.Errorf("role %s = %q, want %q (%v)", w, z.Roles[w], r, z.Roles)
		}
	}
	if _, ok := z.Roles["50:00:09:73:00:00:00:04"]; ok || !z.RolesRead {
		t.Errorf("no-role member got one: %v", z.Roles)
	}
	if len(z.FCAliases["esx01_hba0"]) != 1 || len(z.FCAliases["pmax1_fa"]) != 2 {
		t.Errorf("fcaliases %v", z.FCAliases)
	}
	if len(z.Refs) != 1 || z.Refs[0].Alias != "ntap_lif_a1" || z.Refs[0].Role != "init" || z.Unresolved != 1 {
		t.Errorf("refs %+v unresolved %d", z.Refs, z.Unresolved)
	}

	// JSON: fcalias rows with members nested beneath (mdssdk keys), a role key.
	body := map[string]any{"TABLE_zoneset": map[string]any{"ROW_zoneset": map[string]any{"zoneset_name": "ZS_A", "zoneset_vsan_id": "10",
		"TABLE_zone": map[string]any{"ROW_zone": map[string]any{"zone_name": "z1", "zone_vsan_id": "10",
			"TABLE_zone_member": map[string]any{"ROW_zone_member": []any{
				map[string]any{"type": "fcalias", "fcalias_name": "esx01_hba0", "fcalias_vsan_id": "10", "dev_type": "init",
					"TABLE_fcalias_member": map[string]any{"ROW_fcalias_member": map[string]any{"fcalias_member_type": "pwwn", "fcalias_wwn": "20:00:00:25:b5:01:fe:00"}}},
				map[string]any{"type": "pwwn", "wwn": "50:00:09:73:00:00:00:01", "dev_type": "target"},
				map[string]any{"type": "pwwn", "wwn": "50:00:09:73:00:00:00:02"},
				map[string]any{"type": "fcalias", "fcalias_name": "unexpanded", "dev_type": "both"},
			}}}}}}}
	zj := ParseZones(body)
	if len(zj) != 1 {
		t.Fatalf("json zones %+v", zj)
	}
	j := zj[0]
	if j.Roles["20:00:00:25:b5:01:fe:00"] != "init" || j.Roles["50:00:09:73:00:00:00:01"] != "target" || j.Roles["50:00:09:73:00:00:00:02"] != "" {
		t.Errorf("json roles %v", j.Roles)
	}
	if len(j.FCAliases["esx01_hba0"]) != 1 || len(j.Refs) != 1 || j.Refs[0].FCAlias != "unexpanded" || j.Refs[0].Role != "both" {
		t.Errorf("json fcaliases %v refs %+v", j.FCAliases, j.Refs)
	}
	ResolveFCAliases(zj, map[string][]string{"10/unexpanded": {"50:00:09:73:00:00:00:09"}}, nil)
	if zj[0].Roles["50:00:09:73:00:00:00:09"] != "both" || len(zj[0].FCAliases["unexpanded"]) != 1 {
		t.Errorf("resolved %+v", zj[0])
	}
}

func TestSmartZoningSources(t *testing.T) {
	cfg := "fcalias name esx01 vsan 10\n  member pwwn 20:00:00:25:b5:01:fe:00\n\nfcalias name empty1 vsan 10\n\nzone smart-zoning enable vsan 10\nzone name z1 vsan 10\n  member pwwn 50:00:09:73:00:00:00:01\n"
	if sz := SmartZoningFromConfig(cfg); !sz[10] || len(sz) != 1 {
		t.Errorf("config smart %v", sz)
	}
	pw, _ := FCAliasesFromConfig(cfg)
	if len(pw["10/esx01"]) != 1 || pw["10/empty1"] != nil || len(pw) != 2 {
		t.Errorf("config fcaliases %v", pw)
	}
	status := "VSAN: 10 default-zone: deny distribute: full Interop: default\n    mode: enhanced merge-control: allow\n    session: none\n    hard-zoning: enabled broadcast: unsupported\n    smart-zoning: enabled\nVSAN: 20 default-zone: deny distribute: full Interop: default\n    session: none\n    smart-zoning: disabled\n"
	h := ParseHealth([]Output{{Cmd: "show zone status", Body: status}}, time.Now())
	if !h.SmartZoning[10] || h.SmartZoning[20] || len(h.SmartZoning) != 2 {
		t.Errorf("text status %v", h.SmartZoning)
	}
	js := map[string]any{"TABLE_zone_status": map[string]any{"ROW_zone_status": []any{
		map[string]any{"vsan_id": "10", "session": "none", "smart_zoning": "enabled"},
		map[string]any{"vsan_id": "20", "session": "none", "smart_zoning": "disabled"}}}}
	h = ParseHealth([]Output{{Cmd: "show zone status", Body: js}}, time.Now())
	if !h.SmartZoning[10] || h.SmartZoning[20] {
		t.Errorf("json status %v", h.SmartZoning)
	}
}
