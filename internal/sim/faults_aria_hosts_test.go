package sim

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/aria"
)

func labelOf(s metrics.Sample, name string) string {
	for _, l := range s.Labels {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}

// The Aria fake lists ESXi hosts with path properties and instanced HBA and
// per-LUN stats; aria-host-keys-variant spells them the other way and has
// no per-LUN stats. Every host maps to its kuparashit host (short names too).
func TestAriaHosts(t *testing.T) {
	for _, variant := range []bool{false, true} {
		e := New(Small, 1)
		if variant {
			if err := e.SetFaults(FaultAriaHostKeysVariant); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(e.Aria(0))
		t.Setenv("SIM_PW", "x")
		src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
		src.Interval.Duration = 5 * time.Minute
		src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		src.Aria = config.AriaOptions{BatchSize: 50, PageSize: 1000, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys, HostLUNs: 16}
		c, err := aria.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		col := aria.NewCollector(c)
		var vcs []string
		var kup []aria.KupHost
		for _, h := range e.Hosts {
			kup = append(kup, aria.KupHost{VC: h.VC, Name: h.Name, Cluster: h.Cluster, WWPNs: []string{h.HBA[0], h.HBA[1]}, LUNs: h.LUNs})
			vcs = append(vcs, h.VC)
		}
		col.VCNames = func() []string { return vcs }
		col.Hosts = func() []aria.KupHost { return kup }
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		r, err := col.Cycle(ctx, time.Now())
		cancel()
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		state := map[string]float64{}
		for _, s := range r.State {
			state[s.Name+"/"+labelOf(s, "host")] += s.Value
		}
		got := map[string]int{}
		slowHost, slowHBA := e.AriaSlowHBA()
		var slow float64
		for _, s := range r.Samples {
			got[s.Name]++
			if s.Name == "sanset_esx_hba_read_latency_ms" && labelOf(s, "host") == slowHost && labelOf(s, "hba") == slowHBA {
				slow = s.Value
			}
			if strings.HasPrefix(s.Name, "sanset_esx_hba") && labelOf(s, "wwpn") == "" {
				t.Errorf("variant %v: HBA sample without WWPN: %v", variant, s.Labels)
			}
		}
		if state["sanset_aria_hosts_unmapped/"] != 0 || state["sanset_aria_hosts/"] == 0 {
			t.Errorf("variant %v: hosts %v unmapped %v", variant, state["sanset_aria_hosts/"], state["sanset_aria_hosts_unmapped/"])
		}
		inactive := 0
		for _, h := range e.Hosts {
			if state["sanset_esx_paths/"+h.Name] > state["sanset_esx_paths_active/"+h.Name] {
				inactive++
			}
		}
		if inactive == 0 {
			t.Errorf("variant %v: no host with fewer active paths", variant)
		}
		if got["sanset_esx_hba_read_latency_ms"] == 0 || got["sanset_esx_hba_write_iops"] == 0 {
			t.Errorf("variant %v: HBA samples %v", variant, got)
		}
		if variant != (got["sanset_esx_lun_device_latency_ms"] == 0) {
			t.Errorf("variant %v: per-LUN samples %d", variant, got["sanset_esx_lun_device_latency_ms"])
		}
		if slowHost != "" && slow > 0 && slow < 5 {
			t.Errorf("variant %v: the slow HBA reads %v ms", variant, slow)
		}
	}
}
