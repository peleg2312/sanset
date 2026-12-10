package sim

import (
	"context"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// Every inventory command answered with other row keys reads the same.
func TestFaultMDSOddKeys(t *testing.T) {
	read := func(fault string) map[string]any {
		e := New(Small, 1)
		if fault != "" {
			if err := e.SetFaults(fault); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(e.MDS(3))
		defer srv.Close()
		col := mdsCollector(t, srv.URL)
		col.Dir = t.TempDir()
		r, err := col.Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil {
			t.Fatalf("%q: err %v reason %q", fault, err, r.Pull.Reason)
		}
		inv := r.Inventory
		// One slow extra read per cycle: optics, health, then hardware.
		now := time.Now()
		for k := 1; k <= 4 && err == nil && (r.Inventory == nil || r.Inventory.Hardware == nil); k++ {
			r, err = col.Cycle(context.Background(), now.Add(time.Duration(k)*5*time.Minute))
		}
		if err != nil || r.Inventory == nil || r.Inventory.Hardware == nil {
			t.Fatalf("%q: hardware cycle: %v", fault, err)
		}
		inv = r.Inventory
		zm := 0
		for _, z := range inv.Zones {
			zm += len(z.Members) + len(z.Refs)
		}
		h := inv.Hardware
		return map[string]any{"logins": len(inv.Logins), "zones": len(inv.Zones), "zone members": zm, "aliases": len(inv.Aliases),
			"port-channels": len(inv.PortChannels), "isls": len(inv.ISLs), "ports": len(inv.Ports), "version": inv.Version,
			"vsans": len(h.VSANs), "items": len(h.Items), "licenses": len(h.Licenses), "temps": len(h.Temps), "fans": len(h.Fans)}
	}
	want, got := read(""), read(FaultMDSOddKeys)
	if want["logins"].(int) == 0 || want["zones"].(int) == 0 {
		t.Fatalf("baseline read nothing: %v", want)
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("with odd keys:\n got %v\nwant %v", got, want)
	}
}
