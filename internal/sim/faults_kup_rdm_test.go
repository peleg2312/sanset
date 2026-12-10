package sim

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// kup-placeholders with kup-joined-ids: a VM's RDMs (a joined string) stay; only VMs with no device
// get N/A. Before, the placeholder pass overwrote every joined string and the estate had no RDM at all.
func TestKupPlaceholdersKeepJoinedRDMs(t *testing.T) {
	e := New(Small, 1)
	get := func(faults string) string {
		if err := e.SetFaults(faults); err != nil {
			t.Fatal(err)
		}
		h, err := e.KuparashitAPI("a", "tok")
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/vm", nil)
		r.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	joined := get("kup-joined-ids")
	if !strings.Contains(joined, `"naas":"naa.`) {
		t.Skip("small estate has no RDM VM")
	}
	both := get("kup-joined-ids,kup-placeholders")
	if !strings.Contains(both, `"naas":"naa.`) && !strings.Contains(both, `"naas":"vml.`) {
		t.Error("RDM VMs lost their devices to the placeholder pass")
	}
	if !strings.Contains(both, `"naas":"N/A"`) {
		t.Error("VMs without devices got no placeholder")
	}
}
