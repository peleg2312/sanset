package advisory

import "encoding/json"

// SampleFiles is a small example pack: the browser demo carries it, tests
// use it, and `sanset advisory-pack sample` writes it as a starting point.
// The ids and texts are made up for the demo; they are not real advisories.
func SampleFiles() map[string][]byte {
	rules := []Rule{
		{ID: "DSA-2026-123", Vendor: "Dell", Product: "powermax", Severity: "critical", Title: "PowerMaxOS: data unavailable after a director reset under heavy write load (example)",
			Summary:  "A director reset during heavy writes can leave devices not ready until the director is reset again.",
			Affected: []Range{{From: "6079.0.0", Below: "6079.225.0"}}, FixedIn: []string{"6079.225.0"},
			Workaround: "Avoid planned director resets until upgraded.", Link: "https://www.dell.com/support/security/", Published: "2026-11-18"},
		{ID: "DSA-2026-140", Kind: "bug", Vendor: "Dell", Product: "powermax", Severity: "high", Title: "PowerMaxOS 5978: SRDF/A session drop after link flap (example)",
			Affected: []Range{{Prefix: "5978"}}, FixedIn: []string{"5978.714.714"}, Features: []string{"srdf"},
			Workaround: "Set the SRDF/A transmit idle on.", Published: "2026-10-02"},
		{ID: "DSA-2026-151", Vendor: "Dell", Product: "powermax", Severity: "medium", Title: "PowerMaxOS 10.1: NVMe/TCP host may lose a path on target port reset (example)",
			Affected: []Range{{Prefix: "6079"}}, FixedIn: []string{"6079.300.0"}, Features: []string{"nvme"}, Published: "2026-11-30"},
		{ID: "cisco-sa-mds-fcdos-2026", Vendor: "Cisco", Product: "mds", Severity: "high", Title: "NX-OS for MDS: crafted FC frame reloads the line card (example)",
			Affected: []Range{{Below: "9.3(2)"}}, FixedIn: []string{"9.3(2)"}, Link: "https://sec.cloudapps.cisco.com/security/center/publicationListing.x", Published: "2026-09-14"},
		{ID: "FN-74321", Kind: "field_notice", Vendor: "Cisco", Product: "mds", Severity: "medium", Title: "64G SFPs of one lot may stop transmitting after 3 years (example)",
			Affected: []Range{{From: "9.2(1)"}}, Features: []string{"port_64g"}, Workaround: "Check the SFP serials against the field notice.", Published: "2026-08-01"},
		{ID: "NTAP-20261104-0001", Kind: "bug", Vendor: "NetApp", Product: "ontap", Severity: "high", Title: "ONTAP: FC LIF moves during takeover can stall SAN I/O for 60 s (example)",
			Affected: []Range{{From: "9.14.1", Below: "9.14.1P6"}, {From: "9.15.1", Below: "9.15.1P1"}}, FixedIn: []string{"9.14.1P6", "9.15.1P1"},
			Workaround: "Do not run a takeover during busy hours.", Link: "https://security.netapp.com/advisory/", Published: "2026-11-04"},
		{ID: "DSA-2026-160", Vendor: "Dell", Product: "powerflex", Severity: "critical", Title: "PowerFlex 4.5: MDM failover can corrupt volume metadata (example)",
			Affected: []Range{{From: "4.5", Below: "4.5.3"}}, FixedIn: []string{"4.5.3", "4.6.0"}, Published: "2026-12-01"},
	}
	eos := []EOS{
		{Product: "mds", Title: "NX-OS 8.4 release train", Versions: []Range{{Prefix: "8.4"}}, EndOfSupport: "2026-03", Note: "Move to 9.3 or 9.4.", Link: "https://www.cisco.com/c/en/us/products/eos-eol-listing.html"},
		{Product: "powermax", Title: "PowerMaxOS 5978", Versions: []Range{{Prefix: "5978"}}, EndOfSupport: "2027-09", Note: "Plan the move to PowerMaxOS 10."},
		{Product: "ontap", Title: "ONTAP 9.14.1 (limited support)", Versions: []Range{{Prefix: "9.14"}}, EndOfSupport: "2027-07"},
	}
	docs := []Doc{
		{ID: "NTAP-20261201-0003", Title: "ONTAP: LUN may go offline after a volume move to a FabricPool aggregate (example)", Vendor: "NetApp", Product: "ontap", File: "docs/NTAP-20261201-0003.txt", Link: "https://security.netapp.com/advisory/"},
		{ID: "VMSA-2026-0021", Title: "ESXi: storage stack PSOD with a high number of paths (example)", Vendor: "VMware", Product: "esxi", File: "docs/VMSA-2026-0021.txt"},
	}
	j := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	return map[string][]byte{
		"rules.json": j(rules),
		"eos.json":   j(eos),
		"docs.json":  j(docs),
		"docs/NTAP-20261201-0003.txt": []byte(`NetApp advisory NTAP-20261201-0003 (example text for the SANset demo)
Severity: High
Summary: After a volume move to an aggregate with a FabricPool cloud tier, a LUN in the moved volume may go offline
until the volume is remounted.
Affected releases: ONTAP 9.15.1 through 9.15.1P2, and ONTAP 9.16.1.
Fixed in: ONTAP 9.15.1P3 and 9.16.1P1.
Workaround: do not move SAN volumes to FabricPool aggregates until the fix is installed.
`),
		"docs/VMSA-2026-0021.txt": []byte(`VMware advisory VMSA-2026-0021 (example text for the SANset demo)
Hosts with more than 4,096 storage paths may stop with a purple screen during a rescan.
Affected: ESXi 8.0 before 8.0 Update 3c. Fixed in ESXi 8.0 Update 3c.
`),
	}
}
