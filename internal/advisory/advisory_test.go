package advisory

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/upgrade"
)

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"9.14.1", "9.14.1", 0},
		{"9.14.1", "9.14.1P3", -1},
		{"9.14.1P3", "9.14.1P10", -1},
		{"9.15.1", "9.14.1P10", 1},
		{"8.4(2)", "8.4(2c)", -1},
		{"8.4(2c)", "8.4(2b)", 1},
		{"9.3(2)", "8.4(2c)", 1},
		{"NX-OS 9.3(2)", "9.3(2)", 0},
		{"10.1.0.6", "10.1.0.5", 1},
		{"6079.175.0", "5978.711.711", 1},
		{"8.0 Update 2", "8.0.2", 0},
		{"8.0U3", "8.0.2", 1},
		{"4.5.2.100", "4.5.2", 1},
		{"9.16.1RC1", "9.16.1", -1},
		{"v4.6", "4.6", 0},
		{"8.4(2b)", "8.4(2)", 1},
		{"8.0U3b", "8.0U3", 1},
	} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestRangeAndFixed(t *testing.T) {
	for _, c := range []struct {
		r    Range
		v    string
		want bool
	}{
		{Range{From: "10.1.0.0", Below: "10.1.0.6"}, "10.1.0.4", true},
		{Range{From: "10.1.0.0", Below: "10.1.0.6"}, "10.1.0.6", false},
		{Range{Prefix: "8.4"}, "8.4(2c)", true},
		{Range{Prefix: "8.4"}, "8.5(1)", false},
		{Range{From: "9.12.1", To: "9.14.1"}, "9.14.1P3", true}, // a patch of the last version is in
		{Range{From: "9.12.1", To: "9.14.1"}, "9.15.1", false},
		{Range{Below: "9.3(2)"}, "9.2(2)", true},
	} {
		if got := c.r.Contains(c.v); got != c.want {
			t.Errorf("%v contains %q = %v, want %v", c.r, c.v, got, c.want)
		}
	}
	for _, c := range []struct {
		v     string
		fixes []string
		want  bool
	}{
		{"9.14.1P2", []string{"9.14.1P4", "9.15.1P1"}, false},
		{"9.14.1P4", []string{"9.14.1P4", "9.15.1P1"}, true},
		{"9.16.1", []string{"9.14.1P4", "9.15.1P1"}, true},
		{"9.13.1P9", []string{"9.14.1P4", "9.15.1P1"}, false}, // a train with no fix stays hit
		{"8.4(2c)", []string{"9.2(2)", "9.3(1)"}, false},
	} {
		if got := Fixed(c.v, c.fixes); got != c.want {
			t.Errorf("Fixed(%q, %v) = %v, want %v", c.v, c.fixes, got, c.want)
		}
	}
}

func estate() []Object {
	var objs []Object
	for i := 0; i < 24; i++ {
		v := "10.1.0.6"
		if i < 6 {
			v = "10.1.0.3"
		}
		srdf := i%2 == 0
		objs = append(objs, Object{Product: "powermax", Name: "0001979" + string(rune('A'+i)), Model: "PowerMax_8500", Version: v,
			Features: map[string]bool{"srdf": srdf}, Known: map[string]bool{"srdf": true}})
	}
	for i := 0; i < 12; i++ {
		v := "9.3(2)"
		if i < 4 {
			v = "8.4(2c)"
		}
		objs = append(objs, Object{Product: "mds", Name: "mds-" + string(rune('a'+i)), Version: v})
	}
	objs = append(objs, Object{Product: "esxi", Name: "esx01"}) // no version
	return objs
}

func TestMatch(t *testing.T) {
	rules := []Rule{
		{ID: "DSA-2026-123", Product: "powermax", Severity: "critical", Title: "x", Affected: []Range{{From: "10.1.0.0", Below: "10.1.0.6"}}, FixedIn: []string{"10.1.0.6"}},
		{ID: "DSA-SRDF", Product: "powermax", Severity: "high", Title: "x", Affected: []Range{{Prefix: "10.1"}}, Features: []string{"srdf"}, FixedIn: []string{"10.1.0.6"}},
		{ID: "NVME", Product: "powermax", Severity: "medium", Title: "x", Affected: []Range{{Prefix: "10.1"}}, Features: []string{"nvme"}},
		{ID: "MODEL", Product: "powermax", Severity: "low", Title: "x", Affected: []Range{{Prefix: "10.1"}}, Models: []string{"PowerMax 2500"}},
		{ID: "ESX", Product: "esxi", Severity: "high", Title: "x", Affected: []Range{{Prefix: "8.0"}}},
	}
	got := Match(rules, estate())
	if len(got) != 3 {
		t.Fatalf("got %d results, want 3 (MODEL and ESX hit nothing): %+v", len(got), got)
	}
	r := got[0]
	if r.Rule.ID != "DSA-2026-123" || r.Affected != 6 || r.Of != 24 {
		t.Fatalf("first = %s %d of %d", r.Rule.ID, r.Affected, r.Of)
	}
	if want := "6 of 24 PowerMax match DSA-2026-123 (fixed in 10.1.0.6)"; r.Line() != want {
		t.Errorf("line %q, want %q", r.Line(), want)
	}
	if got[1].Rule.ID != "DSA-SRDF" || got[1].Affected != 3 {
		t.Errorf("srdf: %s %d", got[1].Rule.ID, got[1].Affected)
	}
	if got[2].Rule.ID != "NVME" || got[2].Check != 24 || got[2].Affected != 0 || !strings.Contains(got[2].Hits[0].Why, "NVMe") {
		t.Errorf("nvme unknown: %+v", got[2])
	}
	esx := MatchRule(rules[4], estate())
	if esx.NoVersion != 1 || len(esx.Hits) != 0 {
		t.Errorf("esx with no version: %+v", esx)
	}
}

func TestEndOfSupport(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	rows := []EOS{{Product: "mds", Title: "NX-OS 8.4", Versions: []Range{{Prefix: "8.4"}}, EndOfSupport: "2026-03"}}
	for i := range rows {
		if err := rows[i].Validate(); err != nil {
			t.Fatal(err)
		}
	}
	got := EndOfSupport(rows, estate(), now)
	if len(got) != 1 || len(got[0].Hits) != 4 || got[0].Days >= 0 {
		t.Fatalf("%+v", got)
	}
	if want := "4 MDS on 8.4(2c): out of support since 2026-03"; got[0].Line() != want {
		t.Errorf("%q, want %q", got[0].Line(), want)
	}
}

func keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func samplePack() map[string][]byte {
	return map[string][]byte{
		"rules.json":      []byte(`[{"id":"DSA-1","product":"PowerMax","severity":"Critical","title":"t","affected":[{"prefix":"10.1"}]}]`),
		"eos.json":        []byte(`[{"product":"mds","title":"NX-OS 8.4","versions":[{"prefix":"8.4"}],"end_of_support":"2026-03"}]`),
		"docs.json":       []byte(`[{"id":"NTAP-1","title":"ONTAP bug","file":"docs/ntap-1.txt"}]`),
		"docs/ntap-1.txt": []byte("ONTAP 9.14.1 before 9.14.1P4 may panic."),
	}
}

func TestPackSignRead(t *testing.T) {
	pub, priv := keys(t)
	other, _ := keys(t)
	files := samplePack()
	if err := SignFiles(files, Manifest{Name: "test", Version: "2026-12-01"}, priv); err != nil {
		t.Fatal(err)
	}
	var tgz bytes.Buffer
	if err := WriteTarGz(files, &tgz); err != nil {
		t.Fatal(err)
	}
	pk, err := Read(tgz.Bytes(), []ed25519.PublicKey{other, pub})
	if err != nil {
		t.Fatal(err)
	}
	if len(pk.Rules) != 1 || pk.Rules[0].Product != "powermax" || pk.Rules[0].Severity != "critical" || len(pk.EOS) != 1 || len(pk.Docs) != 1 || !strings.Contains(pk.Docs[0].Text, "panic") {
		t.Fatalf("%+v", pk)
	}
	if pk.Signer != upgrade.KeyID(pub) {
		t.Errorf("signer %s", pk.Signer)
	}
	// zip, in a top folder
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for p, b := range files {
		w, _ := zw.Create("pack-2026-12/" + p)
		w.Write(b)
	}
	zw.Close()
	if _, err := Read(zb.Bytes(), []ed25519.PublicKey{pub}); err != nil {
		t.Fatalf("zip: %v", err)
	}
	// wrong key
	if _, err := Read(tgz.Bytes(), []ed25519.PublicKey{other}); !errors.Is(err, upgrade.ErrSignature) {
		t.Errorf("untrusted key: %v", err)
	}
	// a changed file
	bad := map[string][]byte{}
	for p, b := range files {
		bad[p] = b
	}
	bad["rules.json"] = []byte(`[]`)
	if _, err := FromFiles(bad, []ed25519.PublicKey{pub}); err == nil || !strings.Contains(err.Error(), "rules.json") {
		t.Errorf("changed file: %v", err)
	}
	// an extra file
	bad["rules.json"] = files["rules.json"]
	bad["rules/extra.json"] = []byte(`[]`)
	if _, err := FromFiles(bad, []ed25519.PublicKey{pub}); err == nil || !strings.Contains(err.Error(), "not in pack.json") {
		t.Errorf("extra file: %v", err)
	}
	// a bad rule is refused even when signed
	bad = samplePack()
	bad["rules.json"] = []byte(`[{"id":"X","product":"netbackup","severity":"high","title":"t","affected":[{"prefix":"1"}]}]`)
	SignFiles(bad, Manifest{Version: "1"}, priv)
	if _, err := FromFiles(bad, []ed25519.PublicKey{pub}); err == nil || !strings.Contains(err.Error(), "product") {
		t.Errorf("bad product: %v", err)
	}
	if _, err := Read([]byte("hello"), []ed25519.PublicKey{pub}); err == nil {
		t.Error("not an archive")
	}
}

func TestParseDraft(t *testing.T) {
	d := Doc{ID: "NTAP-1", Title: "ONTAP bug", Link: "https://x", Text: "ONTAP 9.14.1 before   9.14.1P4 may panic when NVMe is used."}
	raw := map[string]any{"applies": true, "id": "NTAP-20261201", "kind": "bug", "vendor": "NetApp", "product": "ontap", "title": "Panic",
		"severity": "high", "summary": "s", "affected": []any{map[string]any{"from": "9.14.1", "to": "", "below": "9.14.1P4", "prefix": ""}},
		"fixed_in": []any{"9.14.1P4"}, "models": []any{}, "features": []any{"nvme"}, "workaround": "", "evidence": "ONTAP 9.14.1 before 9.14.1P4 may panic"}
	dr, err := ParseDraft(raw, d)
	if err != nil {
		t.Fatal(err)
	}
	if dr.Problem != "" || !dr.EvidenceFound || dr.Rule.Source != "draft:NTAP-1" || dr.Rule.Link != "https://x" || len(dr.Rule.Affected) != 1 {
		t.Fatalf("%+v", dr)
	}
	raw["evidence"] = "made up"
	raw["severity"] = "urgent"
	dr, _ = ParseDraft(raw, d)
	if dr.EvidenceFound || dr.Problem == "" {
		t.Errorf("made-up quote and bad severity: %+v", dr)
	}
}
