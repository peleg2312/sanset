package topology

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Multipath checks: with no records they say "no data"; with records they
// find the planted bad hosts and nothing on the good ones.
func TestMultipathChecks(t *testing.T) {
	ctx := context.Background()
	run := func(ex []*kuparashit.Export, minQD int) map[string]CheckResult {
		path := filepath.Join(t.TempDir(), "topology.db")
		if _, err := Build(ctx, path, ex, Inputs{MinQueueDepth: minQD}); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		res, err := s.CheckResults(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]CheckResult{}
		for _, r := range res {
			out[r.ID] = r
		}
		if r := out["mp_not_rr"]; r.Ran {
			if fs, _ := s.Findings(ctx, "mp_not_rr"); len(fs) > 0 && !strings.Contains(fs[0].Detail, "MRU") {
				t.Errorf("mp_not_rr detail %q", fs[0].Detail)
			}
		}
		return out
	}

	// No records: every check is "no data".
	ex := synthEstate(1, 32, 100, 64)
	for id, r := range run(ex, 0) {
		if strings.HasPrefix(id, "mp_") && (r.Ran || !strings.HasPrefix(r.Note, "no data")) {
			t.Errorf("%s without records: ran %v note %q", id, r.Ran, r.Note)
		}
	}

	// Records: every host good (RR, IOPS 1, SYMM, QD 64, 4 active paths), then plant one bad host per check.
	good := kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 4, 4, 0, 0)
	bad := map[string]kuparashit.PathInfo{
		"esx-00-000-01": kuparashit.NewPathInfo("VMW_PSP_MRU", "VMW_SATP_SYMM", -1, 64, 4, 4, 0, 0),     // mp_not_rr
		"esx-00-000-02": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1000, 64, 4, 4, 0, 0),    // mp_rr_iops
		"esx-00-000-03": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_DEFAULT_AA", 1, 64, 4, 4, 0, 0), // mp_satp
		"esx-00-000-04": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 4, 3, 0, 1),       // mp_paths_down
		"esx-00-000-05": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 64, 2, 2, 0, 0),       // mp_paths_uneven
		"esx-00-000-06": kuparashit.NewPathInfo("VMW_PSP_RR", "VMW_SATP_SYMM", 1, 16, 4, 4, 0, 0),       // mp_queue_depth
	}
	ex = synthEstate(1, 32, 100, 64)
	for name, h := range ex[0].ESX {
		h.MP = make([]kuparashit.PathInfo, len(h.LUNs))
		for i := range h.MP {
			h.MP[i] = good
			if p, ok := bad[name]; ok && i < 3 {
				h.MP[i] = p
			}
		}
		ex[0].ESX[name] = h
	}
	got := run(ex, 32)
	for _, id := range []string{"mp_not_rr", "mp_rr_iops", "mp_satp", "mp_paths_down", "mp_paths_uneven", "mp_queue_depth"} {
		if r := got[id]; !r.Ran || r.Findings != 1 {
			t.Errorf("%s: ran %v, %d findings, want 1 (%s)", id, r.Ran, r.Findings, r.Note)
		}
	}
	// A lower floor clears the queue depth finding.
	if r := run(ex, 8)["mp_queue_depth"]; r.Findings != 0 {
		t.Errorf("queue depth floor 8: %d findings", r.Findings)
	}
}
