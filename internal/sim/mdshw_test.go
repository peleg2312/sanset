package sim

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Every simulated switch lists its ISL peers, and each ISL is listed back by
// the far end; the hardware read finds the planted fan, power and licence.
func TestSimISLsAndHardware(t *testing.T) {
	e := New(Small, 1)
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: sw, type: mds, url: https://sw.example, username: ro, password_file: " + pw + ", mds: {zones: false, optics: false}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	invs := map[string]*mds.Inventory{}
	now := time.Now()
	for i := 0; i < e.Scale.Switches; i++ {
		srv := httptest.NewServer(e.MDS(i))
		src := cfg.Sources[0]
		src.URL = srv.URL
		name, _ := e.SwitchName(i)
		src.Name = name
		resetMDSLogins(t) // one test's refused login must not hold the next one's
		c, err := mds.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		col := mds.NewCollector(c, t.TempDir())
		r, err := col.Cycle(context.Background(), now)
		if err != nil || r.Inventory == nil {
			t.Fatalf("switch %d: %v", i, err)
		}
		if r.Inventory.Hardware != nil {
			t.Errorf("switch %d: hardware read in the health cycle", i)
		}
		// One slow extra read per cycle: optics (+5 min), health (+10), hardware (+15).
		var r2 mds.Result
		for k := 1; k <= 3 && err == nil && (r2.Inventory == nil || r2.Inventory.Hardware == nil); k++ {
			r2, err = col.Cycle(context.Background(), now.Add(time.Duration(k)*5*time.Minute))
		}
		srv.Close()
		if err != nil || r2.Inventory == nil || r2.Inventory.Hardware == nil {
			t.Fatalf("switch %d: hardware cycle %v %+v", i, err, r2.Inventory)
		}
		invs[name] = r2.Inventory
	}
	for name, inv := range invs {
		if inv.Hostname != name || !inv.ISLsRead || len(inv.ISLs) != islPortChannels {
			t.Fatalf("%s: hostname %q read %v isls %+v", name, inv.Hostname, inv.ISLsRead, inv.ISLs)
		}
		for _, p := range inv.ISLs {
			far := invs[p.PeerName]
			if far == nil {
				t.Fatalf("%s %s: peer %q unknown", name, p.Port, p.PeerName)
			}
			back := false
			for _, q := range far.ISLs {
				if q.Port == p.PeerPort && q.PeerName == name && q.PeerPort == p.Port {
					back = true
				}
			}
			if !back {
				t.Errorf("%s %s -> %s %s not listed back", name, p.Port, p.PeerName, p.PeerPort)
			}
		}
		h := inv.Hardware
		if pid, _, _ := h.Model(); pid != "DS-C9706" || len(h.VSANs) != 2 || len(h.Licenses) != 4 || len(h.Temps) == 0 {
			t.Errorf("%s: hardware %+v", name, h)
		}
	}
	a3, _ := e.SwitchName(2)
	bad := 0
	for _, f := range invs[a3].Hardware.Fans {
		if !f.OK {
			bad++
		}
	}
	if bad != 1 {
		t.Errorf("%s: %d failed fans, want 1", a3, bad)
	}
}
