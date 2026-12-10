package topology

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// sansim array-broken, end to end: the real collector reads the faulty
// Unisphere, saves its inventory, the topology is built from the saved file.
// The array whose volume read fails (no earlier good copy) is in
// arrays_unread and an array_unread issue, not nowhere.
func TestUnreadArrayFromSimFault(t *testing.T) {
	t.Setenv("SANSET_TEST_UNREAD_PW", "pw")
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultArrayBroken); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Unisphere(1 % e.Scale.Unispheres))
	defer srv.Close()
	src := config.Source{Name: "u4p-test", Type: config.TypeUnisphere, URL: srv.URL, Username: "monitor", PasswordEnv: "SANSET_TEST_UNREAD_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 1, MaxCallsPerSecond: 1000, Retries: new(int)}
	src.Unisphere.Categories = []string{"StorageGroup"}
	c, err := unisphere.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := unisphere.NewCollector(c)
	col.Dir = t.TempDir()
	_, _ = col.Cycle(context.Background(), time.Now()) // partial: the broken array is said, the rest goes on
	invs, err := unisphere.LoadDir(col.Dir)
	if err != nil || len(invs) != 1 || len(invs[0].Unread) != 1 {
		t.Fatalf("saved inventory: %v %+v", err, invs)
	}
	bad := invs[0].Unread[0].Array

	st, s := buildWith(t, Inputs{PowerMax: invs})
	defer s.Close()
	_ = st
	ctx := context.Background()
	un, err := s.UnreadArrays(ctx)
	if err != nil || len(un) != 1 || un[0].Array != bad || un[0].Platform != PlatPowerMax || un[0].State != unisphere.UnreadFailed || un[0].Source != "u4p-test" || un[0].Reason == "" || un[0].Since == "" {
		t.Fatalf("arrays_unread %+v %v", un, err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM issues WHERE kind = ? AND object = ?", IssueArrayUnread, bad).Scan(&n); err != nil || n != 1 {
		t.Errorf("array_unread issues %d %v", n, err)
	}
}

// A device ESXi sees whose NAA carries an unread array's serial links to that
// array as unread; devices of a read array and other vendors' do not.
func TestUnreadArrayLinksDevices(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{{Array: "000120000009", Volumes: []unisphere.Volume{{ID: "00001", NAA: "naa.60000970000120000009533030303031"}}}},
		Unread: []unisphere.UnreadArray{
			{Array: "000120000001", State: unisphere.UnreadNotRegistered, Reason: "no role on it", Since: time.Now()},
			{Array: "000120000009", State: unisphere.UnreadFailed, Reason: "read by another server too"},
		}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{PowerMax: []*unisphere.Inventory{pm}}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	un, _ := s.UnreadArrays(ctx)
	if len(un) != 1 || un[0].Array != "000120000001" || un[0].State != unisphere.UnreadNotRegistered {
		t.Fatalf("unread %+v (an array another server reads is not unread)", un)
	}
	l, err := s.LUN(ctx, "naa.60000970000120000001533030303031")
	if err != nil {
		t.Fatal(err)
	}
	u, ok, err := s.UnreadArrayOf(ctx, lunRowID(t, s, l.NAA))
	if err != nil || !ok || u.Array != "000120000001" || !strings.Contains(u.Reason, "no role") {
		t.Fatalf("device not linked to its unread array: %+v %v %v", u, ok, err)
	}
	if l.Array != "" {
		t.Errorf("a device of an unread array has no array row: %q", l.Array)
	}
}

// harvest-gap: a NetApp cluster Harvest names but sends no labels for.
func TestUnreadClusterIssue(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	oi := &ontap.Inventory{Unread: []ontap.UnreadCluster{{Cluster: "ntap-gap", State: ontap.UnreadNoInventory, Reason: "no labels", Since: time.Now()}}}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := Build(context.Background(), path, ex, Inputs{ONTAP: oi}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	un, _ := s.UnreadArrays(context.Background())
	if len(un) != 1 || un[0].Platform != PlatONTAP || un[0].Array != "ntap-gap" || un[0].Source != "harvest" {
		t.Fatalf("unread %+v", un)
	}
	var n int
	s.db.QueryRow("SELECT count(*) FROM issues WHERE kind = ?", IssueClusterUnread).Scan(&n)
	if n != 1 {
		t.Errorf("cluster_unread issues %d", n)
	}
}

func buildWith(t *testing.T, in Inputs) (Stats, *Snapshot) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := Build(context.Background(), path, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return st, s
}

func lunRowID(t *testing.T, s *Snapshot, naa string) int64 {
	t.Helper()
	var id int64
	if err := s.db.QueryRow("SELECT id FROM luns WHERE naa = ?", naa).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
