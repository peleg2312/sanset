package aria

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPickAlias(t *testing.T) {
	agg := "virtualDisk:Aggregate of all instances|vDiskOIO"
	for _, tc := range []struct {
		name, key string
		have      []string
		want      string
	}{
		{"aggregate", "virtualDisk|vDiskOIO", []string{"virtualDisk|read_average", "virtualDisk:scsi0:0|vDiskOIO", agg}, agg},
		{"case", "virtualDisk|vdiskoio", []string{agg}, agg},
		{"one instance", "virtualDisk|vDiskOIO", []string{"virtualDisk:scsi0:0|vDiskOIO"}, "virtualDisk:scsi0:0|vDiskOIO"},
		{"several instances, no aggregate", "virtualDisk|vDiskOIO", []string{"virtualDisk:scsi0:0|vDiskOIO", "virtualDisk:scsi0:1|vDiskOIO"}, ""},
		{"other group", "virtualDisk|vDiskOIO", []string{"datastore:Aggregate of all instances|vDiskOIO"}, ""},
		{"not there", "virtualDisk|readLatency_peak", []string{agg}, ""},
		{"no group", "vDiskOIO", []string{agg}, ""},
	} {
		if got := pickAlias(tc.key, tc.have); got != tc.want {
			t.Errorf("%s: pickAlias = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Site 2026-12-10: 103 of 19,799 VMs had no vCenter.
func TestFallbackVCs(t *testing.T) {
	kup := map[string][]string{
		"a1": {"vc01"}, "a2": {"vc01"}, "a3": {"vc01"}, "dup": {"vc01", "vc02"},
		"lone": {"vc02"}, "b1": {"vc03"}, "b2": {"vc04"},
	}
	col := &Collector{VMVCs: func(n string) []string { return kup[strings.ToLower(n)] }}
	col.vcOf = map[string]string{"known": "vc09"}
	col.res = []Resource{
		{ID: "1", Name: "A1", VCID: "X"}, {ID: "2", Name: "a2", VCID: "x"}, {ID: "3", Name: "a3", VCID: "x"},
		{ID: "4", Name: "dup", VCID: "x"},                                  // follows its VCID's vote
		{ID: "5", Name: "lone"},                                            // empty VCID: by name
		{ID: "6", Name: "dup"},                                             // empty VCID, name in two vCenters: unknown
		{ID: "7", Name: "b1", VCID: "y"}, {ID: "8", Name: "b2", VCID: "y"}, // no majority of 3
		{ID: "9", Name: "dup", VCID: "known"},
	}
	col.fallbackVCs()
	want := map[string]string{"1": "vc01", "2": "vc01", "3": "vc01", "4": "vc01", "5": "vc02", "6": "", "7": "vc03", "8": "vc04", "9": "vc09"}
	for _, r := range col.res {
		if got := col.VC(r); got != want[r.ID] {
			t.Errorf("VM %s (%s, VCID %q): vc %q, want %q", r.ID, r.Name, r.VCID, got, want[r.ID])
		}
	}
}

// An empty configured key is read under the aggregate name Aria has.
func TestStatKeyAliasFound(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	inner := fakeAria(t)
	defer inner.Close()
	const agg = "virtualDisk:Aggregate of all instances|vDiskOIO"
	var keyCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/statkeys") {
			keyCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"stat-key": []any{
				map[string]string{"key": "virtualDisk|totalReadLatency_average"}, map[string]string{"key": agg},
			}})
			return
		}
		if r.URL.Path != pathQuery {
			proxy(inner.URL, w, r)
			return
		}
		var q statsQuery
		json.NewDecoder(r.Body).Decode(&q)
		var out []map[string]any
		for _, id := range q.ResourceID {
			var st []any
			for _, k := range q.StatKey {
				if k == "virtualDisk|totalReadLatency_average" || k == agg {
					st = append(st, map[string]any{"timestamps": []int64{q.End - 60_000}, "statKey": map[string]string{"key": k}, "data": []float64{2}})
				}
			}
			out = append(out, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": st}})
		}
		json.NewEncoder(w).Encode(map[string]any{"values": out})
	}))
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.StatKeys = []string{"virtualDisk|totalReadLatency_average", "virtualDisk|vDiskOIO"}
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c)
	t0 := time.Date(2026, 12, 10, 10, 0, 30, 0, time.UTC)
	oio := 0
	for i := range 3 {
		res, err := cycleCommit(col, t0.Add(time.Duration(i)*5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range res.Samples {
			if s.Name == "sanset_vm_outstanding_io" {
				oio++
			}
		}
	}
	if oio == 0 {
		t.Error("no sanset_vm_outstanding_io samples after the alias was found")
	}
	if n := keyCalls.Load(); n != 1 {
		t.Errorf("statkeys called %d times, want once per resource list", n)
	}
	if got := c.Aliases()["virtualDisk|vDiskOIO"]; got != agg {
		t.Errorf("alias %q", got)
	}
	if slices.Contains(c.queryKeys(), "virtualDisk|vDiskOIO") == false {
		t.Error("configured key dropped from the query")
	}
}
