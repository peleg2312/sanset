package topology

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

type estate struct {
	ex []*kuparashit.Export
	in Inputs
}

func smallEstate() estate {
	ex := synthEstate(2, 64, 400, 128)
	return estate{ex, Inputs{Fabric: synthFabric(ex), PowerMax: synthPowerMax(ex)}}
}

func TestChangeHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// First build: history starts, nothing to compare.
	e := smallEstate()
	e.in.At = t0
	st, err := Build(ctx, path, e.ex, e.in)
	if err != nil {
		t.Fatal(err)
	}
	if st.Changes != 0 {
		t.Fatalf("first build recorded %d changes", st.Changes)
	}

	// Same input again: no changes.
	e = smallEstate()
	e.in.At = t0.Add(time.Hour)
	if st, err = Build(ctx, path, e.ex, e.in); err != nil || st.Changes != 0 {
		t.Fatalf("unchanged rebuild: %d changes, %v", st.Changes, err)
	}

	// Third build with changes.
	e = smallEstate()
	e.in.At = t0.Add(2 * time.Hour)
	vc := e.ex[0]
	// A VM moves host; a datastore grows; a host stops seeing a device.
	vm := vc.VMs["vm-00-00001"]
	oldHost := vm.Hostname
	vm.Hostname = "esx-00-000-05"
	vc.VMs["vm-00-00001"] = vm
	ds := vc.DS["ds-00-000-000"]
	ds.Size *= 2
	vc.DS["ds-00-000-000"] = ds
	h := vc.ESX["esx-00-001-03"]
	dropped := h.LUNs[0]
	h.LUNs = append([]string(nil), h.LUNs[1:]...)
	vc.ESX["esx-00-001-03"] = h
	// An HBA logs out; a port goes down; a zone loses a member.
	var sw *mds.Inventory
	for _, f := range e.in.Fabric {
		if f.Switch == "mds-a1" {
			sw = f
		}
	}
	lost := sw.Logins[len(sw.Logins)-1]
	sw.Logins = sw.Logins[:len(sw.Logins)-1]
	sw.Ports = append(sw.Ports, mds.Port{Name: lost.Port, VSAN: 10, State: "down"}) // its port, polled and empty now
	sw.Ports[0].State = "down"
	sw.Zones[0].Members = sw.Zones[0].Members[:2]
	// A device joins a storage group.
	arr := &e.in.PowerMax[0].Arrays[0]
	arr.Volumes[0].SGs = append(arr.Volumes[0].SGs, "SG_NEW")
	// A whole switch is missing this time: no removals from it.
	var fab []*mds.Inventory
	for _, f := range e.in.Fabric {
		if f.Switch != "mds-b6" {
			fab = append(fab, f)
		}
	}
	e.in.Fabric = fab

	if st, err = Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, err := s.Changes(ctx, ChangeQuery{}, Page{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if page.From != t0.Format(time.RFC3339) {
		t.Errorf("history from %q", page.From)
	}
	got := map[string]string{}
	for _, c := range page.Rows {
		got[c.Kind+"/"+c.Action] = c.Detail
		if c.Since != t0.Add(time.Hour).Format(time.RFC3339) || c.At != t0.Add(2*time.Hour).Format(time.RFC3339) {
			t.Errorf("change window %s..%s", c.Since, c.At)
		}
	}
	for _, want := range []string{"vm/moved", "datastore/grown", "masking/unpresented", "login/logged out", "port/down",
		"zone/members removed", "sg/LUNs added", "source/removed"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing change %s; got %v", want, keys(got))
		}
	}
	if d := got["vm/moved"]; !strings.Contains(d, oldHost) || !strings.Contains(d, "esx-00-000-05") {
		t.Errorf("vm moved detail %q", d)
	}
	if page.Kinds[ChangeLogin] != 1 {
		t.Errorf("logins %d, want 1 (the missing switch must not count as logouts)", page.Kinds[ChangeLogin])
	}
	if st.Changes != len(page.Rows) {
		t.Errorf("stats %d, rows %d", st.Changes, len(page.Rows))
	}

	// The VM's page finds its move; the host that lost the device finds that.
	refs, err := s.RelatedRefs(ctx, "vm", "vc-00/vm-00-00001")
	if err != nil {
		t.Fatal(err)
	}
	vmPage, err := s.Changes(ctx, ChangeQuery{Refs: refs}, Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if vmPage.Kinds[ChangeVM] != 1 {
		t.Errorf("VM page changes %v", vmPage.Kinds)
	}
	// The VM relation is direct: no whole switch, fabric, FI or array, and no
	// WWPN but its own host's HBAs (not the array ports other hosts zone to).
	vmHost := "vc-00/esx-00-000-05"
	own := map[string]bool{}
	hr, err := s.db.QueryContext(ctx, `SELECT b.wwpn FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name || '/' || h.name = ?`, vmHost)
	if err != nil {
		t.Fatal(err)
	}
	for hr.Next() {
		var w string
		_ = hr.Scan(&w)
		own[w] = true
	}
	hr.Close()
	if len(own) == 0 {
		t.Fatalf("no HBAs on %s", vmHost)
	}
	refSet := map[string]bool{}
	for _, r := range refs {
		refSet[r] = true
		p, v, _ := strings.Cut(r, ":")
		switch p {
		case "switch", "fabric", "fi", "array":
			t.Errorf("VM relation names a whole %s: %s", p, r)
		case "wwpn":
			if !own[v] {
				t.Errorf("VM relation names WWPN %s, not an HBA of its host", v)
			}
		case "host":
			if v != vmHost {
				t.Errorf("VM relation names host %s", v)
			}
		}
	}
	if !refSet["host:"+vmHost] || !refSet["vm:vc-00/vm-00-00001"] {
		t.Errorf("VM relation misses itself or its host: %v", refs)
	}
	// Logins and zones of other hosts on the same switch or array ports stay off the VM page.
	all, _ := s.Changes(ctx, ChangeQuery{Kinds: []string{ChangeLogin, ChangeZone}}, Page{Limit: 1000})
	onVM := map[int64]bool{}
	for _, c := range vmPage.Rows {
		onVM[c.ID] = true
	}
	others := 0
	for _, c := range all.Rows {
		mine := false
		for _, r := range c.Refs {
			if r == "host:"+vmHost || strings.HasPrefix(r, "wwpn:") && own[strings.TrimPrefix(r, "wwpn:")] {
				mine = true
			}
		}
		if !mine {
			others++
			if onVM[c.ID] {
				t.Errorf("VM page shows another host's %s change: %s", c.Kind, c.Detail)
			}
		}
	}
	if others == 0 {
		t.Error("test needs a login or zone change on another host")
	}
	hostRefs, _ := s.RelatedRefs(ctx, "host", "vc-00/esx-00-001-03")
	hp, _ := s.Changes(ctx, ChangeQuery{Refs: hostRefs}, Page{})
	if hp.Kinds[ChangeMasking] != 1 {
		t.Errorf("host page changes %v", hp.Kinds)
	}
	lp, _ := s.Changes(ctx, ChangeQuery{Refs: []string{"lun:" + dropped}}, Page{})
	if lp.Total == 0 {
		t.Error("device page has no change")
	}
	// Filters.
	f, _ := s.Changes(ctx, ChangeQuery{Kinds: []string{ChangeLogin}, Q: lost.WWPN}, Page{})
	if f.Total != 1 || f.Kinds[ChangeLogin] != 1 {
		t.Errorf("kind+text filter: total %d kinds %v", f.Total, f.Kinds)
	}
	// The logged-out HBA's port keeps its last login, marked as such; the
	// HBA's last port is known (a flapping HBA says where it flaps).
	ports, err := s.FabricPorts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, p := range ports {
		if p.Switch == "mds-a1" && p.Port == lost.Port {
			seen = p.Logins == 0 && p.LastSeen && p.WWPN == lost.WWPN
		}
	}
	if !seen {
		t.Errorf("port %s: last login %s not kept", lost.Port, lost.WWPN)
	}
	lp2, err := s.LastPorts(ctx, []string{lost.WWPN, "no:such"})
	if err != nil || lp2[lost.WWPN] != [3]string{"mds-a1", lost.Port, "A"} || len(lp2) != 1 {
		t.Errorf("last ports %v %v", lp2, err)
	}

	// History is carried forward into the next build.
	e = smallEstate()
	e.in.At = t0.Add(3 * time.Hour)
	if _, err = Build(ctx, path, e.ex, e.in); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	p2, _ := s2.Changes(ctx, ChangeQuery{To: t0.Add(2 * time.Hour).Format(time.RFC3339)}, Page{Limit: 1000})
	if p2.Total != page.Total {
		t.Errorf("carried %d of %d old changes", p2.Total, page.Total)
	}
	back, _ := s2.Changes(ctx, ChangeQuery{From: t0.Add(3 * time.Hour).Format(time.RFC3339)}, Page{Limit: 1000})
	if back.Kinds[ChangeLogin] != 1 || back.Kinds[ChangeSource] != 1 {
		t.Errorf("revert build: %v", back.Kinds)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A rebuild at site scale with a handful of changes must stay cheap, and the
// VM page's change query fast.
func TestChangesAtScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test")
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	ex := synthEstate(14, 2540, 36180, 83330)
	if _, err := Build(ctx, path, ex, Inputs{Fabric: synthFabric(ex), PowerMax: synthPowerMax(ex)}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	same, err := Build(ctx, path, ex, Inputs{Fabric: synthFabric(ex), PowerMax: synthPowerMax(ex)})
	if err != nil {
		t.Fatal(err)
	}
	plain := time.Since(t0)
	ex = synthEstate(14, 2540, 36180, 83330)
	fab := synthFabric(ex)
	fab[0].Logins = fab[0].Logins[:len(fab[0].Logins)-50]
	h := ex[3].ESX["esx-03-002-04"]
	h.LUNs = h.LUNs[5:]
	ex[3].ESX["esx-03-002-04"] = h
	t0 = time.Now()
	st, err := Build(ctx, path, ex, Inputs{Fabric: fab, PowerMax: synthPowerMax(ex)})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rebuild %v (no changes: %v, diff %v), with changes %v, diff %v, %d changes", plain, same.Duration, same.ChangesTook, time.Since(t0), st.ChangesTook, st.Changes)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, err := s.Changes(ctx, ChangeQuery{}, Page{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if all.Kinds[ChangeLogin] != 50 || all.Kinds[ChangeMasking] != 5 || st.Changes != all.Total {
		t.Errorf("changes %v (stats %d), want 50 logouts and 5 devices", all.Kinds, st.Changes)
	}
	t0 = time.Now()
	refs, err := s.RelatedRefs(ctx, "vm", "vc-03/vm-03-00100")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Changes(ctx, ChangeQuery{Refs: refs}, Page{Limit: 50}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Errorf("VM change query %v (%d refs), budget 300 ms", d, len(refs))
	} else {
		t.Logf("VM change query %v, %d refs", d, len(refs))
	}
}

func TestProblemGroup(t *testing.T) {
	var hba [][]string
	for h := 0; h < 5; h++ {
		for p := 0; p < 2; p++ {
			hba = append(hba, []string{"hba_not_logged_in", "vc1", fmt.Sprintf("esx%02d", h), fmt.Sprintf("HBA %d", p)})
		}
	}
	hba = append(hba, []string{"hba_not_logged_in", "vc2", "esx00", "HBA 0"}) // same name, other vCenter
	var luns [][]string
	for i := 0; i < 9; i++ {
		luns = append(luns, []string{"rdm_no_hosts", "", fmt.Sprintf("naa.%d", i), "stale"})
	}
	tests := []struct {
		name, kind string
		rows       [][]string
		want       string
		refs       int
	}{
		{"HBAs counted on hosts, names once", "hba_not_logged_in", hba,
			"HBA not logged in: 11 HBAs on 6 hosts cleared: esx00, esx01, esx02, esx03, esx04", 6},
		{"one row per object keeps the plain count", "rdm_no_hosts", luns, "Stale RDM: 9 cleared: naa.0", 9},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, refs := problemGroup(tc.kind, "cleared", tc.rows)
			if !strings.HasPrefix(got, tc.want) {
				t.Errorf("got %q, want prefix %q", got, tc.want)
			}
			if strings.Count(got, "esx00") > 1 {
				t.Errorf("host listed twice: %q", got)
			}
			if len(refs) != tc.refs {
				t.Errorf("%d refs, want %d", len(refs), tc.refs)
			}
		})
	}
	if c := commas(4651); c != "4,651" {
		t.Errorf("commas %s", c)
	}
}

func TestEarlierRFC3339(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"2026-12-11T21:14:00Z", "2026-12-06T08:00:00Z", "2026-12-06T08:00:00Z"},
		{"2026-12-11T21:14:00Z", "2026-12-12T08:00:00Z", "2026-12-11T21:14:00Z"},
		{"", "2026-12-06T08:00:00Z", "2026-12-06T08:00:00Z"},
		{"2026-12-11T21:14:00Z", "", "2026-12-11T21:14:00Z"},
		{"", "", ""},
	} {
		if got := earlierRFC3339(c.a, c.b); got != c.want {
			t.Errorf("earlierRFC3339(%q, %q) = %q", c.a, c.b, got)
		}
	}
}
