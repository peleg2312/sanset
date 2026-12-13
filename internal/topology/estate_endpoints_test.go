package topology

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Two sites each have a fabric A with the same VSAN, and each switch hands out
// the same FCID (domain ids repeat between separate fabrics). A flow seen on
// site 2's switch must name site 2's host, not the first login of either.
func TestEndpointsTwoSitesSameFCID(t *testing.T) {
	const h1, h2 = "20:00:00:25:b5:0a:00:01", "20:00:00:25:b5:0a:00:02"
	ex := []*kuparashit.Export{{VC: "vc-x", ESX: map[string]kuparashit.Host{
		"esx-s1": {PWWNs: []string{h1}}, "esx-s2": {PWWNs: []string{h2}}}}}
	fab := []*mds.Inventory{
		{Switch: "mds-s1-a", Fabric: "A", Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: h1, FCID: "0x010001"}}},
		{Switch: "mds-s2-a", Fabric: "A", Logins: []mds.Login{{Port: "fc1/1", VSAN: 10, WWPN: h2, FCID: "0x010001"}}},
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{Fabric: fab, Sites: config.SiteRules{Sites: []config.Site{{Name: "s1", Match: []string{"mds-s1-*"}}, {Name: "s2", Match: []string{"mds-s2-*"}}}}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.EndpointsAt(context.Background(), "A", "mds-s2-a")
	if err != nil {
		t.Fatal(err)
	}
	if e := got[EndpointKey(10, "0x010001")]; e.Host != "esx-s2" {
		t.Errorf("site 2 flow end is %q, want esx-s2", e.Host)
	}
}
