package sim

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

func harvestBody(t *testing.T, e *Estate, idx int) string {
	t.Helper()
	rec := httptest.NewRecorder()
	e.Harvest(idx).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

// Each ONTAP fault mode changes what the fake Harvest exporter serves.
func TestONTAPFaultModes(t *testing.T) {
	clean := New(Small, 1)
	if clean.Scale.ONTAPClusters < 2 {
		t.Skip("needs two ONTAP clusters")
	}
	if strings.Contains(harvestBody(t, clean, 0), `datacenter="sim",path="/vol/`) {
		t.Fatal("clean exporter already serves path")
	}
	for _, c := range []struct {
		mode      string
		idx       int
		want, not []string
	}{
		{FaultONTAPLUNPath, 0, []string{`lun_size{cluster="ntap-01",datacenter="sim",path="/vol/vol_san_0000/lun_0000_0"`, `vserver="svm_san1"`}, []string{`lun_size{cluster="ntap-01",datacenter="sim",lun="lun_0000_0"`}},
		{FaultONTAPLUNPath, 1, []string{`lun="/vol/vol_san_0000/lun_0000_0"`}, []string{`lun_labels{cluster="ntap-02",datacenter="sim",lun="lun_0000_0"`}},
		{FaultONTAPBadLine, 0, []string{"comment=\"moved from\nold array\"", `lun="lun_bad",svm="svm_san1",volume="vol_san_0001"} N/A`}, nil},
		{FaultONTAPNaNSize, 0, []string{"} NaN\n", "} -1\n"}, nil},
		{FaultONTAPQtreeDup, 0, []string{`qtree="q1",svm="svm_san2",volume="vol_san_0001"} 1.073741824e+11`, `path="/vol/vol_san_0001/q2/lun_q"`}, nil},
	} {
		t.Run(c.mode, func(t *testing.T) {
			e := New(Small, 1)
			if err := e.SetFaults(c.mode); err != nil {
				t.Fatal(err)
			}
			body := harvestBody(t, e, c.idx)
			for _, w := range c.want {
				if !strings.Contains(body, w) {
					t.Errorf("no %q", w)
				}
			}
			for _, n := range c.not {
				if strings.Contains(body, n) {
					t.Errorf("still %q", n)
				}
			}
		})
	}
	// Other clusters are untouched.
	e := New(Small, 1)
	if err := e.SetFaults(FaultONTAPBadLine + "," + FaultONTAPNaNSize + "," + FaultONTAPQtreeDup); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(harvestBody(t, e, 1), `lun="lun_q"`) || strings.Contains(harvestBody(t, e, 1), "N/A") {
		t.Error("cluster 2 changed")
	}
}

func TestONTAPFaultLUNDeleted(t *testing.T) {
	e := New(Small, 1)
	if e.Scale.ONTAPClusters == 0 {
		t.Skip("no ONTAP")
	}
	victim := ontapDeleteVictim(0, e.ONTAPVolumes(0))
	if victim == "" {
		t.Fatal("no victim")
	}
	if err := e.SetFaults(FaultONTAPLUNDeleted); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(harvestBody(t, e, 0), `lun="`+victim+`"`) {
		t.Fatal("deleted before ONTAPDeleteAfter")
	}
	e.started = time.Now().Add(-ONTAPDeleteAfter - time.Second)
	body := harvestBody(t, e, 0)
	if strings.Contains(body, `lun="`+victim+`"`) { // labels, sizes and perf
		t.Errorf("%s still served", victim)
	}
	if !strings.Contains(body, `lun_labels{cluster="ntap-01",datacenter="sim",lun="lun_0000_0"`) {
		t.Error("other LUNs gone too")
	}
}

// exportVM answers SANset's Harvest reads from parsed exporter samples: the
// metric in "(name[" and the labels of "max by (...)", like VictoriaMetrics.
type exportVM struct{ s []metrics.Sample }

func (v exportVM) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	by := strings.Split(q[strings.Index(q, "(")+1:strings.Index(q, ")")], ",")
	name := q[strings.Index(q, "last_over_time(")+len("last_over_time(") : strings.Index(q, "[")]
	seen := map[string]int{}
	var out []metrics.Series
	for _, s := range v.s {
		if s.Name != name {
			continue
		}
		l := map[string]string{}
		for _, x := range s.Labels {
			for _, b := range by {
				if strings.TrimSpace(b) == x.Name && x.Value != "" {
					l[x.Name] = x.Value
				}
			}
		}
		k := fmt.Sprint(l)
		if i, ok := seen[k]; ok {
			if s.Value > out[i].Points[0][1] || math.IsNaN(out[i].Points[0][1]) {
				out[i].Points[0][1] = s.Value
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, metrics.Series{Labels: l, Points: [][2]float64{{0, s.Value}}})
	}
	return out, nil
}

// TestONTAPFaultsEndToEnd: what the fake exporter serves under each mode,
// parsed like the collector's exporter scrape and read like the hourly
// inventory, gives every LUN with its own size.
func TestONTAPFaultsEndToEnd(t *testing.T) {
	e := New(Small, 1)
	if e.Scale.ONTAPClusters < 2 {
		t.Skip("needs two ONTAP clusters")
	}
	read := func(modes string, idx int) *ontap.Inventory {
		t.Helper()
		e := New(Small, 1)
		if err := e.SetFaults(modes); err != nil {
			t.Fatal(err)
		}
		s, err := metrics.ParseExposition(strings.NewReader(harvestBody(t, e, idx)), time.Unix(0, 0), nil)
		var bl *metrics.BadLines
		if err != nil && !errors.As(err, &bl) {
			t.Fatal(err)
		}
		inv, err := ontap.FromHarvest(context.Background(), exportVM{s}, time.Unix(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	want := 0
	for _, v := range e.ONTAPVolumes(0) {
		want += len(v.LUNs)
	}
	check := func(name string, inv *ontap.Inventory, n int) {
		t.Helper()
		sized := 0
		for _, l := range inv.LUNs {
			if l.SizeBytes > 0 {
				sized++
			}
		}
		if len(inv.LUNs) != n || sized != n {
			t.Errorf("%s: %d LUNs, %d sized, want %d (%+v)", name, len(inv.LUNs), sized, n, inv.Read)
		}
	}
	check("clean", read("", 0), want)
	pathOnly := read(FaultONTAPLUNPath, 0)
	check(FaultONTAPLUNPath+" ntap-01", pathOnly, want)
	if l := pathOnly.LUNs[0]; l.SVM == "" || strings.Contains(l.Name, "/") {
		t.Errorf("path only: %+v", l)
	}
	full := read(FaultONTAPLUNPath, 1)
	if l := full.LUNs[0]; strings.Contains(l.Name, "/") || l.Volume == "" {
		t.Errorf("full path: %+v", l)
	}
	bad := read(FaultONTAPBadLine, 0)
	check(FaultONTAPBadLine, bad, want) // the bad lines are left out, the rest is read
	nan := read(FaultONTAPNaNSize, 0)
	if nan.Read.BadSize != 2 || len(nan.LUNs) != want {
		t.Errorf("%s: %+v, %d LUNs", FaultONTAPNaNSize, nan.Read, len(nan.LUNs))
	}
	q := read(FaultONTAPQtreeDup, 0)
	check(FaultONTAPQtreeDup, q, want+2)
}
