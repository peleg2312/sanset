package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// The release modes change what the fake Harvest exporter serves on ntap-01.
func TestHarvestReleaseModes(t *testing.T) {
	clean := New(Small, 1)
	if clean.Scale.ONTAPClusters < 2 {
		t.Skip("needs two ONTAP clusters")
	}
	cb := harvestBody(t, clean, 0)
	if !strings.Contains(cb, "serial_hex=") || !strings.Contains(cb, "lun_total_ops{") || strings.Contains(cb, "lun_serial_labels") {
		t.Fatal("clean exporter is not Harvest 26.11's shape")
	}
	for _, c := range []struct {
		mode      string
		want, not []string
	}{
		{FaultHarvestOld, []string{"lun_labels{cluster=\"ntap-01\"", "lun_read_ops{"}, []string{"lun_total_ops{cluster=\"ntap-01\"", "lun_serial_labels"}},
		{FaultHarvestOldTemplate, []string{`lun_serial_labels{serial_number="`, "lun_read_ops{"}, []string{"lun_total_ops{cluster=\"ntap-01\""}},
	} {
		t.Run(c.mode, func(t *testing.T) {
			e := New(Small, 1)
			if err := e.SetFaults(c.mode); err != nil {
				t.Fatal(err)
			}
			body := harvestBody(t, e, 0)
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
			for _, l := range strings.Split(body, "\n") {
				if strings.HasPrefix(l, "lun_labels{") && strings.Contains(l, "serial_hex") {
					t.Fatalf("serial_hex left: %s", l)
				}
			}
			if !strings.Contains(harvestBody(t, e, 1), "serial_hex=") {
				t.Error("ntap-02 changed too")
			}
		})
	}
	if HarvestRelease("v22.08.0") != 2208 || HarvestRelease("24.05.1") != 2405 || HarvestRelease("") != 0 || HarvestRelease("x") != 0 {
		t.Error("HarvestRelease")
	}
	e := New(Small, 1)
	e.HarvestVersion = "22.08"
	b := harvestBody(t, e, 1)
	if !strings.Contains(b, "lun_average_write_latency{") || strings.Contains(b, "lun_avg_write_latency{") {
		t.Error("22.08 latency names")
	}
}

// bodyVM answers the inventory reads from one exporter body, by metric
// name, as VictoriaMetrics would after a scrape: enough for FromHarvest.
type bodyVM struct{ by map[string][]metrics.Series }

func newBodyVM(t *testing.T, body string) *bodyVM {
	ss, err := metrics.ParseExposition(strings.NewReader(body), time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	v := &bodyVM{by: map[string][]metrics.Series{}}
	for _, s := range ss {
		l := map[string]string{}
		for _, x := range s.Labels {
			if x.Name != "datacenter" && x.Name != "state" {
				l[x.Name] = x.Value
			}
		}
		v.by[s.Name] = append(v.by[s.Name], metrics.Series{Labels: l, Points: [][2]float64{{0, s.Value}}})
	}
	return v
}

func (v *bodyVM) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]metrics.Series, error) {
	var out []metrics.Series
	for name, ss := range v.by {
		if strings.Contains(q, "("+name+"[") || strings.Contains(q, `"`+name+`|`) || strings.Contains(q, `|`+name+`"`) {
			out = append(out, ss...)
		}
	}
	return out, nil
}

// End to end: an older Harvest (24.05) gives no LUN serial, so the read says
// so plainly; with SANset's sanset_lun_serial.yaml the NAAs come back.
func TestHarvestOldSerialEndToEnd(t *testing.T) {
	read := func(mode string) *ontap.Inventory {
		e := New(Small, 1)
		if err := e.SetFaults(mode); err != nil {
			t.Fatal(err)
		}
		inv, err := ontap.FromHarvest(context.Background(), newBodyVM(t, harvestBody(t, e, 0)), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	naa := func(inv *ontap.Inventory) (n int) {
		for _, l := range inv.LUNs {
			if l.NAA() != "" {
				n++
			}
		}
		return n
	}
	clean := read("")
	if len(clean.LUNs) == 0 || naa(clean) != len(clean.LUNs) || clean.Read.NoSerial != 0 {
		t.Fatalf("clean: %d LUNs, %d NAAs, %d no serial", len(clean.LUNs), naa(clean), clean.Read.NoSerial)
	}
	old := read(FaultHarvestOld)
	if naa(old) != 0 || old.Read.NoSerial != len(old.LUNs) {
		t.Fatalf("old: %d NAAs, %d no serial of %d", naa(old), old.Read.NoSerial, len(old.LUNs))
	}
	if !strings.Contains(strings.Join(old.Read.Lines(), "\n"), "only from 26.02") {
		t.Errorf("no plain reason: %v", old.Read.Lines())
	}
	tm := read(FaultHarvestOldTemplate)
	if len(tm.LUNs) != len(clean.LUNs) || naa(tm) != len(clean.LUNs) || tm.Read.NoSerial != 0 {
		t.Fatalf("template: %d LUNs (want %d), %d NAAs, %d no serial", len(tm.LUNs), len(clean.LUNs), naa(tm), tm.Read.NoSerial)
	}
	for i := range tm.LUNs {
		if tm.LUNs[i].NAA() != clean.LUNs[i].NAA() {
			t.Fatalf("NAA %d: %s, want %s", i, tm.LUNs[i].NAA(), clean.LUNs[i].NAA())
		}
	}
}

// harvest-vserver renames the svm label on every Harvest series, all clusters.
func TestHarvestVserverMode(t *testing.T) {
	clean := New(Small, 1)
	e := New(Small, 1)
	if err := e.SetFaults(FaultHarvestVserver); err != nil {
		t.Fatal(err)
	}
	for idx := 0; idx < e.Scale.ONTAPClusters; idx++ {
		if b := harvestBody(t, clean, idx); !strings.Contains(b, `,svm="`) || strings.Contains(b, `,vserver="`) {
			t.Fatalf("cluster %d: clean exporter should name svm only", idx)
		}
		b := harvestBody(t, e, idx)
		if strings.Contains(b, `,svm="`) || strings.Contains(b, `{svm="`) || !strings.Contains(b, `lun_total_ops{`) || !strings.Contains(b, `,vserver="svm_san1"`) {
			t.Errorf("cluster %d: svm not renamed to vserver", idx)
		}
	}
}
