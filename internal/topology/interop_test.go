package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ucs"
)

// TestInteropHosts: every host's stack for the interop check (HBAs, ESXi
// build, UCS domain and release) and the hba_mixed_ucs check.
func TestInteropHosts(t *testing.T) {
	ctx := context.Background()
	ex := synthEstate(1, 32, 100, 64)
	dom := &ucs.Inventory{Domain: "ucs-1", Version: "4.3(4a)", Collected: time.Now()}
	var odd string
	for _, name := range sortedKeys(ex[0].ESX) {
		h := ex[0].ESX[name]
		drv, fw := "nfnic 5.0.0.43", "5.2(3c)"
		if odd == "" && len(h.PWWNs) > 0 {
			drv, fw, odd = "nfnic 5.0.0.37", "5.2(1a)", name
		}
		h.Build = "8.0U3b"
		for i, w := range h.PWWNs {
			h.HBAs = append(h.HBAs, kuparashit.HBAInfo{WWPN: w, Model: "Cisco VIC 1440", Driver: drv, Firmware: fw})
			dom.VHBAs = append(dom.VHBAs, ucs.VHBA{WWPN: w, FI: string(rune('A' + i%2)), Name: "vhba" + string(rune('0'+i)), Profile: name, Server: "sys/chassis-1/blade-" + name})
		}
		ex[0].ESX[name] = h
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(ctx, path, ex, Inputs{UCS: []*ucs.Inventory{dom}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	hosts, rel, err := s.InteropHosts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != len(ex[0].ESX) {
		t.Fatalf("%d hosts, want %d", len(hosts), len(ex[0].ESX))
	}
	if r := rel["ucs-1"]; r.Version != "4.3(4a)" || !r.Direct {
		t.Errorf("UCS release %+v, want 4.3(4a) read directly", r)
	}
	found := false
	for _, h := range hosts {
		if len(h.HBAs) == 0 {
			continue
		}
		if h.ESXi != "8.0U3b" || h.UCSDomain != "ucs-1" || h.HBAs[0].Model != "Cisco VIC 1440" || h.Cluster == "" {
			t.Errorf("host %+v", h)
		}
		if h.Name == odd {
			found = true
			if h.HBAs[0].Driver != "nfnic 5.0.0.37" || h.HBAs[0].Firmware != "5.2(1a)" {
				t.Errorf("odd host HBAs %+v", h.HBAs)
			}
		}
	}
	if !found {
		t.Fatalf("odd host %s not listed", odd)
	}
	fs, err := s.Findings(ctx, "hba_mixed_ucs")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].Object != "ucs-1" || !strings.Contains(fs[0].Detail, "nfnic 5.0.0.37 on 1 host") ||
		!strings.Contains(strings.Join(fs[0].Refs, " "), "host:"+ex[0].VC+"/"+odd) {
		t.Errorf("hba_mixed_ucs: %+v", fs)
	}
}
