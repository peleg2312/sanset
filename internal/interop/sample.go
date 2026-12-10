package interop

import (
	"encoding/json"

	"github.com/peleg2312/sanset/internal/advisory"
)

// SampleFiles is a small example interop pack: the browser demo carries
// it, tests use it, and `sanset interop-pack sample` writes it as a
// starting point. The rows are made up for the demo (versions like the
// demo estate's); they are not real vendor statements.
func SampleFiles() map[string][]byte {
	pfx := func(p ...string) []advisory.Range {
		var out []advisory.Range
		for _, x := range p {
			out = append(out, advisory.Range{Prefix: x})
		}
		return out
	}
	exact := func(v ...string) []advisory.Range {
		var out []advisory.Range
		for _, x := range v {
			out = append(out, advisory.Range{From: x, To: x})
		}
		return out
	}
	rows := []Row{
		{ID: "BCM-VIC1440-80U3-50043", Source: "broadcom", Component: CompHBA, Models: []string{"Cisco UCS VIC 1440"}, PCI: []string{"1137:0045:1137:02a2"},
			Driver: "nfnic", DriverVersions: exact("5.0.0.43"), Firmware: exact("5.2(3c)", "5.2(3e)"), ESXi: pfx("8.0U3"),
			Title: "FCoE CNA, async driver (example)", Link: "https://compatibilityguide.broadcom.com/"},
		{ID: "BCM-VIC1440-80U2-50041", Source: "broadcom", Component: CompHBA, Models: []string{"Cisco UCS VIC 1440"},
			Driver: "nfnic", DriverVersions: exact("5.0.0.41"), Firmware: exact("5.2(3c)"), ESXi: pfx("8.0U2", "8.0U3"),
			Title: "FCoE CNA, async driver (example)"},
		{ID: "CSCwx-VIC1440-80U3c", Source: "cisco", Component: CompHBA, Status: Bad, Models: []string{"VIC 1440"},
			Driver: "nfnic", DriverVersions: exact("5.0.0.43"), ESXi: pfx("8.0U3c"),
			Title: "nfnic 5.0.0.43 on ESXi 8.0U3c: FC links reset under load (example)",
			Note:  "Move to nfnic 5.0.0.45 before ESXi 8.0U3c, or stay on 8.0U3b."},
		{ID: "DELL-ELAB-PMAX10-80U3", Source: "dell", Component: CompPowerMax, OS: pfx("6079"), ESXi: pfx("8.0U3"),
			Driver: "nfnic", DriverVersions: []advisory.Range{{From: "5.0.0.41"}},
			Title: "PowerMaxOS 10 with ESXi 8.0 U3, Cisco nfnic 5.0.0.41 and later (example)"},
		{ID: "DELL-ELAB-PMAX5978-80U3", Source: "dell", Component: CompPowerMax, OS: pfx("5978.711"), ESXi: pfx("8.0U3"),
			Driver: "nfnic", DriverVersions: []advisory.Range{{From: "5.0.0.43"}},
			Title: "PowerMaxOS 5978 Q3 2023 SR with ESXi 8.0 U3, nfnic 5.0.0.43 and later (example)"},
		{ID: "DELL-ELAB-PFLEX-80U3", Source: "dell", Component: CompPowerFlex, OS: pfx("4.5", "4.6"), ESXi: pfx("8.0U2", "8.0U3"),
			Title: "PowerFlex 4.5 and 4.6 SDC on ESXi 8.0 U2 and U3 (example)"},
		{ID: "DELL-ELAB-MDS-93", Source: "dell", Component: CompMDS, OS: pfx("9.3", "9.4"), ESXi: pfx("8.0"),
			Title: "MDS NX-OS 9.3 and 9.4 with ESXi 8.0 hosts (example)"},
	}
	// NetApp IMT rows as our CSV, to show the CSV form.
	imt := `id,source,component,status,os,esxi,models,driver,driver_versions,firmware,title,note
IMT-ONTAP914-80U3,netapp,ontap,supported,9.14.1*,8.0U3,,nfnic,>=5.0.0.41,,ONTAP 9.14.1 FC SAN host ESXi 8.0 U3 (example),ALUA; Round Robin
IMT-ONTAP915-80U3,netapp,ontap,supported,9.15.1*,8.0U3,,nfnic,>=5.0.0.41,,ONTAP 9.15.1 FC SAN host ESXi 8.0 U3 (example),ALUA; Round Robin
`
	// A Broadcom Compatibility Guide export as the converter reads it (column names assumed: docs/interop.md).
	vcg := `Brand Name,Model,Device Type,VID,DID,SVID,SSID,Release,Device Driver(s),Firmware Version
Cisco,UCS VIC 1440,FCoE-CNA,1137,0045,1137,02a2,ESXi 8.0 U3,nfnic version 5.0.0.45,5.2(3e)
Cisco,UCS VIC 1440,FCoE-CNA,1137,0045,1137,02a2,ESXi 8.0 U2,nfnic version 5.0.0.41,5.2(3c)
Cisco,UCS VIC 15428,FCoE-CNA,1137,0045,1137,0217,ESXi 8.0 U3,nfnic version 5.0.0.45,5.3(2a)
`
	docs := []advisory.Doc{
		{ID: "UCS-HCL-B200M6-43", Title: "Cisco UCS HCL: B200 M6 with UCS 4.3 and ESXi 8.0 (example text)", Vendor: "Cisco", Product: "hba",
			File: "docs/UCS-HCL-B200M6-43.txt"},
	}
	j := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	return map[string][]byte{
		"interop.json":           j(rows),
		"interop/netapp-imt.csv": []byte(imt),
		"vcg/broadcom-io-fc.csv": []byte(vcg),
		"docs.json":              j(docs),
		"docs/UCS-HCL-B200M6-43.txt": []byte(`Cisco UCS Hardware Compatibility List (example text for the SANset demo)
Server: UCSB-B200-M6   UCS Manager release: 4.3(4)
Operating system: VMware ESXi 8.0 U3
Adapter              Driver             Firmware
Cisco UCS VIC 1440   nfnic 5.0.0.43     5.2(3c)
Cisco UCS VIC 1440   nfnic 5.0.0.45     5.2(3e)
Note: nfnic 5.0.0.37 is not supported with UCS 4.3.
`),
	}
}
