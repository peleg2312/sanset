package api

import (
	"errors"
	"reflect"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/vcenter"
)

func TestFineFamily(t *testing.T) {
	for in, want := range map[string]string{
		"sanset_vm_read_latency_ms":          "read_latency_ms",
		"sanset_vm_read_latency_peak_ms":     "read_latency_ms",
		"sanset_vm_write_iops_peak":          "write_iops",
		"sanset_vm_read_kbps" + vmMax5Suffix: "read_kbps",
		"sanset_vm_latency_peak_ms":          "read_latency_ms",
		"sanset_vm_cpu_ready_pct":            "cpu_ready_pct",
		"sanset_vm_outstanding_io":           "",
		"normal":                             "",
	} {
		if got := fineFamily(in); got != want {
			t.Errorf("fineFamily(%s) = %q, want %q", in, got, want)
		}
	}
}

// 20 s points replace the 5-minute points (and peaks) whose 5 minutes they
// cover; where the 20 s store has a hole, the 5-minute numbers stay.
func TestMergeFine(t *testing.T) {
	// 5-minute points at 300..1500; 20 s samples for (300, 600] and (1200, 1500].
	five := [][2]float64{{300, 1}, {600, 2}, {900, 3}, {1200, 4}, {1500, 5}}
	var fine [][2]float64
	for ts := 320.0; ts <= 600; ts += 20 {
		fine = append(fine, [2]float64{ts, 9})
	}
	for ts := 1220.0; ts <= 1500; ts += 20 {
		fine = append(fine, [2]float64{ts, 7})
	}
	out := map[string][]Series{
		"sanset_vm_read_latency_ms":      {{Labels: map[string]string{"vm": "a"}, Points: append([][2]float64(nil), five...)}},
		"sanset_vm_read_latency_peak_ms": {{Labels: map[string]string{}, Points: append([][2]float64(nil), five...)}},
		"sanset_vm_outstanding_io":       {{Labels: map[string]string{}, Points: append([][2]float64(nil), five...)}},
	}
	from := mergeFine(out, map[string][][2]float64{"read_latency_ms": fine})
	if from != 320 {
		t.Errorf("from = %v, want 320", from)
	}
	lat := out["sanset_vm_read_latency_ms"][0]
	if lat.Labels["vm"] != "a" {
		t.Errorf("labels lost: %v", lat.Labels)
	}
	if n := len(lat.Points); n != 3+len(fine) { // 300, 900, 1200 kept
		t.Errorf("points = %d, want %d", n, 3+len(fine))
	}
	for i := 1; i < len(lat.Points); i++ {
		if lat.Points[i][0] <= lat.Points[i-1][0] {
			t.Fatalf("not in time order at %d: %v", i, lat.Points[i-1:i+1])
		}
	}
	if got := out["sanset_vm_read_latency_peak_ms"][0].Points; !reflect.DeepEqual(got, [][2]float64{{300, 1}, {900, 3}, {1200, 4}}) {
		t.Errorf("peaks = %v", got)
	}
	if got := out["sanset_vm_outstanding_io"][0].Points; len(got) != 5 {
		t.Errorf("outstanding IO changed: %v", got)
	}
	if mergeFine(out, nil) != 0 {
		t.Error("no 20 s points: from must be 0")
	}
}

// Both copies answer: union by time, the first copy's value wins; one copy
// down: the other's points; both down: an error.
func TestFinePointsUnion(t *testing.T) {
	n := len(fineNamesForTest())
	fr := &fineRead{res: make([][]Series, 2*n), errs: make([]error, 2*n)}
	fr.res[0] = []Series{{Points: [][2]float64{{20, 1}, {40, 2}}}}
	fr.res[n] = []Series{{Points: [][2]float64{{40, 5}, {60, 3}}}}
	pts, err := fr.points()
	if err != nil {
		t.Fatal(err)
	}
	if got := pts["read_latency_ms"]; !reflect.DeepEqual(got, [][2]float64{{20, 1}, {40, 2}, {60, 3}}) {
		t.Errorf("union = %v", got)
	}
	for i := range fr.errs {
		fr.errs[i] = errTest
	}
	if _, err := fr.points(); err == nil {
		t.Error("both copies down: want an error")
	}
}

var errTest = errors.New("down")

func fineNamesForTest() []string { return vcenter.FineNames }
