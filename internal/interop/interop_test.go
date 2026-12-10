package interop

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/advisory"
)

func TestSplitDriver(t *testing.T) {
	for in, want := range map[string][2]string{
		"nfnic 5.0.0.43":                 {"nfnic", "5.0.0.43"},
		"lpfc-14.4.0.12":                 {"lpfc", "14.4.0.12"},
		"qlnativefc 5.4.81.2-1OEM.800.1": {"qlnativefc", "5.4.81.2-1OEM.800.1"},
		"nfnic":                          {"nfnic", ""},
		"5.0.0.43":                       {"", "5.0.0.43"},
		"":                               {"", ""},
	} {
		n, v := SplitDriver(in)
		if n != want[0] || v != want[1] {
			t.Errorf("SplitDriver(%q) = %q %q, want %v", in, n, v, want)
		}
	}
}

func TestModelMatch(t *testing.T) {
	for _, c := range []struct {
		row, host string
		want      bool
	}{
		{"VIC 1440", "Cisco UCS VIC 1440 mLOM", true},
		{"Cisco UCS VIC 1440", "Cisco VIC 1440", true}, // host words all in the row
		{"VIC 1440", "Cisco VIC 14400", false},
		{"QLE2772", "QLogic QLE2772 Dual Port 32Gb FC", true},
		{"LPe32002", "Emulex LPe35002", false},
		{"VIC 1440", "", false},
	} {
		if got := ModelMatch(c.row, c.host); got != c.want {
			t.Errorf("ModelMatch(%q, %q) = %v", c.row, c.host, got)
		}
	}
}

func r(v ...string) []advisory.Range {
	var out []advisory.Range
	for _, x := range v {
		out = append(out, advisory.Range{From: x, To: x})
	}
	return out
}

func p(v ...string) []advisory.Range {
	var out []advisory.Range
	for _, x := range v {
		out = append(out, advisory.Range{Prefix: x})
	}
	return out
}

// TestMatchVerdicts: listed, off-list, known-bad and unknown hosts, the
// HBA check and an array check, against a small set of rows.
func TestMatchVerdicts(t *testing.T) {
	rows := []Row{
		{ID: "ok", Source: "broadcom", Component: CompHBA, Models: []string{"VIC 1440"}, Driver: "nfnic", DriverVersions: r("5.0.0.43"), Firmware: r("5.2(3c)"), ESXi: p("8.0U3")},
		{ID: "ucs", Source: "cisco", Component: CompHBA, Models: []string{"VIC 1440"}, Driver: "nfnic", DriverVersions: r("5.0.0.41"), UCS: p("4.3"), ServerModels: []string{"UCSB-B200-M6"}},
		{ID: "bad", Source: "cisco", Component: CompHBA, Status: Bad, Models: []string{"VIC 1440"}, Driver: "nfnic", DriverVersions: r("5.0.0.43"), ESXi: p("8.0U3c")},
		{ID: "pmax", Source: "dell", Component: CompPowerMax, OS: p("6079"), ESXi: p("8.0U3")},
		{ID: "pci", Source: "broadcom", Component: CompHBA, PCI: []string{"1077:2261"}, Driver: "qlnativefc"},
	}
	for i := range rows {
		if err := rows[i].Validate(); err != nil {
			t.Fatal(err)
		}
	}
	vic := func(drv, fw string) []HBA {
		return []HBA{{WWPN: "a", Model: "Cisco VIC 1440", Driver: drv, Firmware: fw}, {WWPN: "b", Model: "Cisco VIC 1440", Driver: drv, Firmware: fw}}
	}
	pm := func(v string) []Target { return []Target{{Component: CompPowerMax, Name: "000197900123", Version: v}} }
	for _, c := range []struct {
		name    string
		h       Host
		verdict string
		hba     string // the HBA check's verdict
		rows    string
		missing string
	}{
		{"listed", Host{ESXi: "8.0U3b", HBAs: vic("nfnic 5.0.0.43", "5.2(3c)"), Targets: pm("6079.225.0")}, VerdictListed, VerdictListed, "ok", ""},
		{"listed, build form", Host{ESXi: "8.0.3-24022510", HBAs: vic("nfnic 5.0.0.43", "5.2(3c)")}, VerdictListed, VerdictListed, "ok", ""},
		{"old driver", Host{ESXi: "8.0U3b", HBAs: vic("nfnic 5.0.0.37", "5.2(1a)")}, VerdictOffList, VerdictOffList, "", ""},
		{"known bad", Host{ESXi: "8.0U3c", HBAs: vic("nfnic 5.0.0.43", "5.2(3c)")}, VerdictBad, VerdictBad, "bad", ""},
		{"no firmware known", Host{ESXi: "8.0U3b", HBAs: vic("nfnic 5.0.0.43", "")}, VerdictUnknown, VerdictUnknown, "", "HBA firmware"},
		{"no HBA details", Host{ESXi: "8.0U3b"}, VerdictUnknown, VerdictUnknown, "", "HBA model"},
		{"UCS release unknown", Host{ESXi: "7.0U3", UCSDomain: "ucs-1", HBAs: vic("nfnic 5.0.0.41", "5.2(3c)")}, VerdictUnknown, VerdictUnknown, "", "UCS release"},
		{"UCS release listed", Host{ESXi: "7.0U3", UCSDomain: "ucs-1", UCS: "4.3(4a)", HBAs: vic("nfnic 5.0.0.41", "5.2(3c)")}, VerdictListed, VerdictListed, "ucs", ""},
		{"not UCS: the UCS row does not apply", Host{ESXi: "7.0U3", HBAs: vic("nfnic 5.0.0.41", "5.2(3c)")}, VerdictOffList, VerdictOffList, "", ""},
		{"array off-list", Host{ESXi: "8.0U3b", HBAs: vic("nfnic 5.0.0.43", "5.2(3c)"), Targets: pm("5978.711.711")}, VerdictOffList, VerdictListed, "ok", ""},
		{"array version unknown", Host{ESXi: "8.0U3b", HBAs: vic("nfnic 5.0.0.43", "5.2(3c)"), Targets: pm("")}, VerdictUnknown, VerdictListed, "ok", ""},
		{"PCI-only row cannot match", Host{ESXi: "8.0U3b", HBAs: []HBA{{Model: "QLE2772", Driver: "qlnativefc 5.4.81.2", Firmware: "9.14.1"}}}, VerdictUnknown, VerdictUnknown, "", "HBA PCI id (not polled)"},
	} {
		m := NewMatcher(rows)
		res := m.Host(c.h)
		if res.Verdict != c.verdict {
			t.Errorf("%s: verdict %s, want %s (%+v)", c.name, res.Verdict, c.verdict, res.Checks)
			continue
		}
		hc := res.Checks[0]
		if hc.Component != CompHBA || hc.Verdict != c.hba {
			t.Errorf("%s: HBA check %+v, want %s", c.name, hc, c.hba)
		}
		if got := strings.Join(hc.Rows, ","); got != c.rows {
			t.Errorf("%s: rows %q, want %q", c.name, got, c.rows)
		}
		if c.missing != "" && !contains(hc.Missing, c.missing) {
			t.Errorf("%s: missing %v, want %s", c.name, hc.Missing, c.missing)
		}
		if c.name == "UCS release listed" && !strings.Contains(strings.Join(hc.CheckBy, " "), "UCSB-B200-M6") {
			t.Errorf("%s: no server model to check: %+v", c.name, hc)
		}
		if c.name == "old driver" && len(hc.Nearest) == 0 {
			t.Errorf("%s: no nearest listed rows", c.name)
		}
		if strings.HasPrefix(c.name, "array") && (len(res.Checks) != 2 || res.Checks[1].Target != "000197900123") {
			t.Errorf("%s: checks %+v", c.name, res.Checks)
		}
	}
	// No rows for a component: not checked.
	if res := NewMatcher(nil).Host(Host{ESXi: "8.0U3b"}); res.Verdict != VerdictNotChecked || len(res.Checks) != 0 {
		t.Errorf("no rows: %+v", res)
	}
	// Hosts that share a stack are judged once.
	m := NewMatcher(rows)
	for i := 0; i < 50; i++ {
		m.Host(Host{Name: "h", ESXi: "8.0U3b", HBAs: vic("nfnic 5.0.0.43", "5.2(3c)"), Targets: pm("6079.225.0")})
	}
	if m.Combos() != 2 {
		t.Errorf("%d combinations judged, want 2", m.Combos())
	}
}

func TestValidate(t *testing.T) {
	for _, c := range []struct {
		row  Row
		want string
	}{
		{Row{ID: "x", Component: "hba"}, "needs a model or a PCI id"},
		{Row{ID: "x", Component: "powermax"}, "needs the PowerMaxOS versions"},
		{Row{ID: "x", Component: "tape", Models: []string{"a"}}, "component"},
		{Row{ID: "x", Component: "hba", Models: []string{"a"}, Status: "maybe"}, "status"},
		{Row{ID: "x", Component: "hba", Models: []string{"a"}, ESXi: []advisory.Range{{}}}, "empty esxi range"},
		{Row{ID: "x", Component: "hba", PCI: []string{"zz:1"}}, "PCI id"},
		{Row{Component: "hba", Models: []string{"a"}}, "no id"},
		{Row{ID: "x", Component: "HBA", Models: []string{"a"}, Source: "Broadcom VCG"}, ""},
	} {
		err := c.row.Validate()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v, want %q", c.row, err, c.want)
		}
	}
	x := Row{ID: "x", Component: "HBA", Models: []string{"a"}, Source: "Broadcom VCG"}
	x.Validate()
	if x.Component != "hba" || x.Source != "broadcom" || x.Status != Supported {
		t.Errorf("defaults: %+v", x)
	}
}

func TestParseRanges(t *testing.T) {
	for _, c := range []struct {
		in        string
		in1, out1 string // a version inside and one outside
	}{
		{"9.14.1P3", "9.14.1P3", "9.14.1P4"},
		{"9.14.*", "9.14.1P9", "9.15.1"},
		{"9.14.x", "9.14.0", "9.141.0"},
		{"9.14.1..9.14.1P6", "9.14.1P2", "9.14.1P7"},
		{">=5.0.0.41 <5.0.0.45", "5.0.0.43", "5.0.0.45"},
		{"<=5.2(3c)", "5.2(3a)", "5.2(3e)"},
		{"8.0 GA", "8.0.0-20513097", "8.0U1"},
		{"8.0U3", "8.0U3b", "8.0U2"},
		{"7.0U3; 8.0U2", "8.0U2c", "8.0U3"},
	} {
		rs, err := ParseRanges(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if !inRanges(c.in1, rs) || inRanges(c.out1, rs) {
			t.Errorf("%q (%v): %s in %v, %s in %v", c.in, rs, c.in1, inRanges(c.in1, rs), c.out1, inRanges(c.out1, rs))
		}
	}
	for _, bad := range []string{">5.0", "abc", ">=x"} {
		if _, err := ParseRanges(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	for in, want := range map[string]string{"ESXi 8.0 U3": "8.0 U3.x", "ESXi 8.0": "8.0 to before 8.0.1", "VMware ESXi 7.0 Update 3": "7.0 Update 3.x"} {
		g, ok := ESXiRange(in)
		if !ok || g.String() != want {
			t.Errorf("ESXiRange(%q) = %v %v, want %s", in, g, ok, want)
		}
	}
}

func TestImport(t *testing.T) {
	csv := "ID,Component,Model,Driver,Driver Version,Firmware,ESXi,Status,Colour\n" +
		"a,hba,Cisco VIC 1440,nfnic,5.0.0.43,5.2(3c),8.0U3,,blue\n" +
		"b,hba,,nfnic,5.0.0.43,,8.0U3,,red\n" + // no model: reported
		"c,powermax,,,,,8.0U3,bad,\n" + // no os: reported
		",ontap,,,,,8.0U3,,\n" // no os either
	res, err := Import("site.csv", []byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if res.Format != "csv" || len(res.Rows) != 1 || res.Rows[0].ID != "a" || len(res.Problems) != 3 || strings.Join(res.Ignored, ",") != "Colour" {
		t.Fatalf("csv: %+v", res)
	}
	if !strings.HasPrefix(res.Problems[0], "line 3:") || res.Rows[0].Origin != "csv:site.csv" {
		t.Errorf("csv problems %v origin %s", res.Problems, res.Rows[0].Origin)
	}
	// Semicolon-separated (a spreadsheet's locale).
	if res, err := Import("s.csv", []byte("id;component;models;os\nx;mds;;9.4*\n")); err != nil || len(res.Rows) != 1 || res.Rows[0].OS[0].Prefix != "9.4" {
		t.Errorf("semicolon csv: %+v %v", res, err)
	}
	// No component column: refused with a pointer to the doc.
	if _, err := Import("x.csv", []byte("a,b\n1,2\n")); err == nil || !strings.Contains(err.Error(), "docs/interop.md") {
		t.Errorf("no component: %v", err)
	}
	// Our JSON.
	res, err = Import("rows.json", []byte(`[{"id":"j","component":"hba","models":["VIC 1440"]},{"id":"k","component":"hba"}]`))
	if err != nil || res.Format != "rows-json" || len(res.Rows) != 1 || len(res.Problems) != 1 {
		t.Errorf("json: %+v %v", res, err)
	}
	// Broadcom Compatibility Guide CSV: brand + model, PCI id, release, driver, firmware.
	vcg := SampleFiles()["vcg/broadcom-io-fc.csv"]
	res, err = Import("vcg.csv", vcg)
	if err != nil || res.Format != "vcg-csv" || len(res.Rows) != 3 {
		t.Fatalf("vcg csv: %+v %v", res, err)
	}
	r0 := res.Rows[0]
	if r0.Models[0] != "Cisco UCS VIC 1440" || r0.PCI[0] != "1137:0045:1137:02a2" || r0.Driver != "nfnic" || r0.DriverVersions[0].From != "5.0.0.45" ||
		r0.Firmware[0].To != "5.2(3e)" || r0.ESXi[0].Prefix != "8.0 U3" || r0.Source != "broadcom" || r0.Component != CompHBA {
		t.Errorf("vcg row %+v", r0)
	}
	// VCG JSON with nested releases, and an unknown key.
	js := `{"data":[{"brandName":"Broadcom","model":"LPe35002-M2","vid":"10df","did":"f400","extra":1,
	  "releases":[{"release":"ESXi 8.0 U3","deviceDriver":"lpfc version 14.4.0.12","firmwareVersion":"14.4.393.0"},
	              {"release":"ESXi 8.0","deviceDriver":"lpfc 14.2.0.10","firmwareVersion":"14.2.539.16"}]}]}`
	res, err = Import("vcg.json", []byte(js))
	if err != nil || res.Format != "vcg-json" || len(res.Rows) != 2 || strings.Join(res.Ignored, ",") != "extra" {
		t.Fatalf("vcg json: %+v %v", res, err)
	}
	if r1 := res.Rows[1]; r1.Models[0] != "Broadcom LPe35002-M2" || r1.Driver != "lpfc" || r1.DriverVersions[0].From != "14.2.0.10" || r1.ESXi[0].Below != "8.0.1" || r1.PCI[0] != "10df:f400" {
		t.Errorf("vcg json row %+v", r1)
	}
}

func TestPack(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	files := SampleFiles()
	if err := SignFiles(files, advisory.Manifest{Name: "t", Version: "2026-12-01"}, priv); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := advisory.WriteTarGz(files, &b); err != nil {
		t.Fatal(err)
	}
	pk, err := Read(b.Bytes(), []ed25519.PublicKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	if len(pk.Rows) != 12 || len(pk.Docs) != 1 || len(pk.Problems) != 0 || len(pk.Files) != 3 || pk.Docs[0].Text == "" {
		t.Fatalf("pack: %d rows, %d docs, problems %v, files %+v", len(pk.Rows), len(pk.Docs), pk.Problems, pk.Files)
	}
	// An advisory pack is not an interop pack, and the other way round.
	adv := advisory.SampleFiles()
	advisory.SignFiles(adv, advisory.Manifest{Name: "a", Version: "1"}, priv)
	if _, err := FromFiles(adv, []ed25519.PublicKey{pub}); err == nil || !strings.Contains(err.Error(), "Advisories page") {
		t.Errorf("advisory pack as interop: %v", err)
	}
	if _, err := advisory.FromFiles(files, []ed25519.PublicKey{pub}); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Errorf("interop pack as advisory: %v", err)
	}
	// A changed file is refused whole.
	files["interop.json"] = append(files["interop.json"], ' ')
	if _, err := FromFiles(files, []ed25519.PublicKey{pub}); err == nil || !strings.Contains(err.Error(), "interop.json") {
		t.Errorf("changed file: %v", err)
	}
}

func TestParseDraft(t *testing.T) {
	doc := advisory.Doc{ID: "UCS-HCL", Text: string(SampleFiles()["docs/UCS-HCL-B200M6-43.txt"])}
	rng := func(prefix string) []any {
		return []any{map[string]any{"from": "", "to": "", "below": "", "prefix": prefix}}
	}
	raw := map[string]any{"applies": true, "rows": []any{
		map[string]any{"component": "hba", "status": "supported", "source": "cisco", "models": []any{"Cisco UCS VIC 1440"}, "driver": "nfnic",
			"driver_versions": []any{map[string]any{"from": "5.0.0.43", "to": "5.0.0.43", "below": "", "prefix": ""}}, "firmware": []any{},
			"esxi": rng("8.0U3"), "ucs": rng("4.3"), "server_models": []any{"UCSB-B200-M6"}, "os": []any{}, "title": "t", "note": "",
			"evidence": "Cisco UCS VIC 1440   nfnic 5.0.0.43     5.2(3c)"},
		map[string]any{"component": "hba", "status": "supported", "source": "cisco", "models": []any{}, "driver": "nfnic",
			"driver_versions": []any{}, "firmware": []any{}, "esxi": []any{}, "ucs": []any{}, "server_models": []any{}, "os": []any{},
			"title": "t", "note": "", "evidence": "made up"},
	}}
	applies, rows, err := ParseDraft(raw, doc)
	if err != nil || !applies || len(rows) != 2 {
		t.Fatalf("draft: %v %v %+v", applies, err, rows)
	}
	if rows[0].Problem != "" || !rows[0].EvidenceFound || rows[0].Row.ID != "UCS-HCL-1" || rows[0].Row.Origin != "draft:UCS-HCL" {
		t.Errorf("row 0: %+v", rows[0])
	}
	if rows[1].Problem == "" || rows[1].EvidenceFound {
		t.Errorf("row 1 should fail validation and evidence: %+v", rows[1])
	}
}

func TestMixed(t *testing.T) {
	h := func(name, cluster, dom, esxi, drv, fw string) Host {
		var hbas []HBA
		if drv != "" || fw != "" {
			hbas = []HBA{{WWPN: name + "a", Model: "Cisco VIC 1440", Driver: drv, Firmware: fw}}
		}
		return Host{VC: "vc1", Name: name, Cluster: cluster, UCSDomain: dom, ESXi: esxi, HBAs: hbas}
	}
	hosts := []Host{
		h("h1", "C1", "ucs-1", "8.0U3b", "nfnic 5.0.0.43", "5.2(3c)"),
		h("h2", "C1", "ucs-1", "8.0U3b", "nfnic 5.0.0.43", "5.2(3c)"),
		h("h3", "C1", "ucs-1", "8.0U3c", "nfnic 5.0.0.37", "5.2(3c)"),
		h("h4", "C1", "ucs-1", "", "", ""), // nothing known: never makes a group mixed
		h("h5", "C2", "ucs-1", "8.0U3b", "nfnic 5.0.0.43", "5.2(1a)"),
		h("h6", "C2", "ucs-1", "8.0U3b", "nfnic 5.0.0.43", "5.2(1a)"),
	}
	got := map[string]MixedGroup{}
	for _, g := range Mixed(hosts) {
		got[g.Scope+" "+g.Name+" "+g.What] = g
	}
	if len(got) != 4 {
		t.Fatalf("groups: %+v", got)
	}
	c := got["cluster vc1/C1 HBA driver"]
	if c.Hosts != 3 || c.Unknown != 0 || c.Values[0].Value != "nfnic 5.0.0.43" || c.Values[0].Hosts != 2 || strings.Join(c.Odd, ",") != "vc1/h3" || c.Model != "Cisco VIC 1440" {
		t.Errorf("C1 driver: %+v", c)
	}
	if e := got["cluster vc1/C1 ESXi build"]; e.Unknown != 1 || e.OddCount != 1 {
		t.Errorf("C1 ESXi: %+v", e)
	}
	if u := got["ucs ucs-1 HBA firmware"]; u.Values[0].Value != "5.2(3c)" || u.Values[0].Hosts != 3 || u.OddCount != 2 {
		t.Errorf("UCS firmware: %+v", u)
	}
	if _, ok := got["cluster vc1/C2 HBA firmware"]; ok {
		t.Errorf("C2 is not mixed")
	}
	if _, ok := got["ucs ucs-1 HBA driver"]; !ok {
		t.Errorf("UCS driver mix missing")
	}
}
