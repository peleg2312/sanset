package probe

import "testing"

func TestTextModeFields(t *testing.T) {
	r := &Report{Source: "mds", Notes: map[string]string{"text mode": "show cfs lock, show interface transceiver details: JSON refused or unreadable, read as printed text"},
		Fields: []FieldResult{
			{Field: "mds:show interface transceiver details: ~(rxpwr|rxpower|rxoptical)", Status: Missing},
			{Field: "mds:show cfs lock: application_name", Status: Missing},
			{Field: "mds:show version: rr_ctime", Status: Missing},
			{Field: "mds:show interface: rx_bytes", Status: Found},
		}}
	textModeFields(r)
	want := []string{Found, Found, Missing, Found}
	for i, f := range r.Fields {
		if f.Status != want[i] {
			t.Errorf("%s: %s, want %s", f.Field, f.Status, want[i])
		}
	}
	Summarize(r)
	if r.Status != StatusCheck || r.Why != "F1 field check: 1 MISSING (mds:show version: rr_ctime)" {
		t.Errorf("verdict %s %q", r.Status, r.Why)
	}
}
