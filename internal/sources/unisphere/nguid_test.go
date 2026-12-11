package unisphere

import (
	"encoding/json"
	"testing"
)

// The NVMe NGUID is read from any attribute named like it, in the forms a
// release may print it; a device without one (or with a zero id) has none.
func TestVolumeNGUID(t *testing.T) {
	raw := json.RawMessage(`[
 {"id":"00A01","wwn":"60000970000120000005533030413031","nguid":"0302533030413031000097600005A0B1"},
 {"id":"00A02","effective_wwn":"60000970000120000005533030413032","volume_nguid":"eui.03:02:53:30:30:41:30:32:00:00:97:60:00:05:a0:b2"},
 {"id":"00A03","wwn":"60000970000120000005533030413033","nguid":"00000000000000000000000000000000"},
 {"id":"00A04","wwn":"60000970000120000005533030413034"}]`)
	vs, err := parseVolumes(raw, "000120000005")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"00A01": "0302533030413031000097600005a0b1", "00A02": "0302533030413032000097600005a0b2", "00A03": "", "00A04": ""}
	for _, v := range vs {
		if v.NGUID != want[v.ID] {
			t.Errorf("%s: nguid %q, want %q", v.ID, v.NGUID, want[v.ID])
		}
	}
	if sel := volumeSelectFrom(json.RawMessage(`{"attributes":[{"name":"id"},{"name":"wwn"},{"name":"nguid"}]}`)); sel != "id,wwn,nguid" {
		t.Errorf("select %q", sel)
	}
}
