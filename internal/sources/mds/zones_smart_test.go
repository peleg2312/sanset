package mds

import "testing"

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
