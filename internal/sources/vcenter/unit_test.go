package vcenter

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/probe"
	"github.com/vmware/govmomi/vim25/types"
)

func TestBatches(t *testing.T) {
	spec := func(n int) querySpec { return querySpec{ids: make([]types.PerfMetricId, n)} }
	specs := func(k, n int) []querySpec {
		var out []querySpec
		for range k {
			out = append(out, spec(n))
		}
		return out
	}
	for _, tc := range []struct {
		name          string
		specs         []querySpec
		limit, maxEnt int
		want          []int // entities per batch
	}{
		{"14 ids per VM under 256", specs(40, 14), 256, 64, []int{18, 18, 4}},
		{"entity cap first", specs(100, 1), 1024, 64, []int{64, 36}},
		{"one entity over the limit still goes alone", specs(2, 300), 256, 64, []int{1, 1}},
		{"none", nil, 256, 64, nil},
	} {
		var got []int
		for _, b := range batches(tc.specs, tc.limit, tc.maxEnt) {
			got = append(got, len(b))
		}
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSmallHelpers(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`<soapenv:Envelope><soapenv:Body><QueryPerf xmlns="urn:vim25"><_this>`, "QueryPerf"},
		{`<Envelope><Body><vim:Login>`, "Login"},
		{`<Envelope><Header/></Envelope>`, ""},
	} {
		if got := soapMethod([]byte(tc.in)); got != tc.want {
			t.Errorf("soapMethod(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct{ pathState, state, want string }{
		{"active", "active", "active"}, {"", "standby", "standby"}, {"disabled", "", "off"},
		{"unknown", "", "dead"}, {"Dead", "", "dead"},
	} {
		if got := pathState(tc.pathState, tc.state); got != tc.want {
			t.Errorf("pathState(%q, %q) = %q, want %q", tc.pathState, tc.state, got, tc.want)
		}
	}
	if got := WWN(0x2100001b32a1b2c3); got != "21:00:00:1b:32:a1:b2:c3" {
		t.Errorf("WWN %q", got)
	}
	if got := WWN(-0x5fffffe4cd5e4d3d); got != "a0:00:00:1b:32:a1:b2:c3" {
		t.Errorf("WWN of a negative int64 (top bit set) %q", got)
	}
	ts := parseSampleInfo("20,2026-12-10T10:00:20Z,20,bad,20,2026-12-10T10:00:40Z")
	if len(ts) != 3 || !ts[1].IsZero() || ts[2].Sub(ts[0]) != 20*time.Second {
		t.Errorf("parseSampleInfo %v", ts)
	}
	b := time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC)
	if bucketEnd(b, Step) != b || bucketEnd(b.Add(-20*time.Second), Step) != b || bucketEnd(b.Add(20*time.Second), Step) != b.Add(Step) {
		t.Error("bucketEnd: a sample at the boundary closes that bucket")
	}
	for _, tc := range []struct{ api, level string }{{"6.7.3", probe.OK}, {"8.0.3.0", probe.OK}, {"9.0.0.0", probe.OK}, {"6.5", probe.Warn}, {"x", probe.Info}} {
		if l, _, _ := versionCheck(tc.api); l != tc.level {
			t.Errorf("versionCheck(%q) = %s, want %s", tc.api, l, tc.level)
		}
	}
	if !tooBig(errors.New("ServerFaultCode: A specified parameter was not correct: querySpec.size")) || tooBig(errors.New("timeout")) {
		t.Error("tooBig")
	}
}

// Two disks, three 20-s samples in one 5-minute bucket: latency is the
// IOPS-weighted average, the peak is the worst sample, IOPS add up.
func TestVMSamples(t *testing.T) {
	ps := &perfSetup{ids: map[string]int32{}}
	for i, n := range AllCounters {
		ps.ids[n] = int32(i + 1)
	}
	end := time.Date(2026, 12, 10, 10, 5, 0, 0, time.UTC)
	ts := []time.Time{end.Add(-40 * time.Second), end.Add(-20 * time.Second), end}
	d := entityData{}
	put := func(c, inst string, v ...float64) { d[metricKey{ps.ids[c], inst}] = &series{ts: ts, v: v} }
	put(cDiskRL, "scsi0:0", 2, 2, 2)
	put(cDiskRI, "scsi0:0", 100, 100, 100)
	put(cDiskRL, "scsi0:1", 20, 50, math.NaN())
	put(cDiskRI, "scsi0:1", 100, 100, 0)
	put(cCPUReady, "", 400, 800, 1200) // 2 vCPUs: 1%, 2%, 3%
	vm := &VM{MOID: "vm-1", Name: "app01", NumCPU: 2}
	ss, fine := vmSamples(d, ps, vm, "vc01", "vc-a", end.Add(-Step), end, true, true)
	// The 20 s store gets each sample as it is, at its own time.
	fineAt := map[string]float64{}
	for _, s := range fine {
		if len(s.Labels) != 4 || s.Labels[0].Name != "instance" || s.Labels[3].Value != "app01" {
			t.Errorf("fine labels %v", s.Labels)
		}
		fineAt[s.Name+"@"+s.Time.Format("15:04:05")] = s.Value
	}
	for k, want := range map[string]float64{
		"sanset_vm20s_read_latency_ms@10:04:20": 11, "sanset_vm20s_read_latency_ms@10:04:40": 26, "sanset_vm20s_read_latency_ms@10:05:00": 2,
		"sanset_vm20s_read_iops@10:05:00": 100, "sanset_vm20s_cpu_ready_pct@10:04:40": 2,
	} {
		if v, ok := fineAt[k]; !ok || v != want {
			t.Errorf("%s = %v (present %v), want %v", k, v, ok, want)
		}
	}
	// 3 times x (read latency, read and write IOPS, read and write KB/s, CPU
	// ready): no write latency (none measured), no CPU used (not asked).
	if len(fine) != 3*6 {
		t.Errorf("fine samples: %d, want 18", len(fine))
	}
	if _, off := vmSamples(d, ps, vm, "vc01", "vc-a", end.Add(-Step), end, true, false); off != nil {
		t.Error("fine samples without Fine")
	}
	got := map[string]float64{}
	for _, s := range ss {
		k := s.Name
		for _, l := range s.Labels {
			if l.Name == "disk" {
				k += "/" + l.Value
			}
		}
		if !s.Time.Equal(end) {
			t.Errorf("%s at %v, want the bucket end", k, s.Time)
		}
		got[k] = s.Value
	}
	for _, tc := range []struct {
		name string
		want float64
	}{
		// samples: (2*100+20*100)/200=11, (2*100+50*100)/200=26, 2 (second disk idle) -> avg 13, peak 26
		{"sanset_vm_read_latency_ms", 13},
		{"sanset_vm_read_latency_peak_ms", 26},
		{"sanset_vm_read_iops", round2(500.0 / 3)},
		{"sanset_vm_read_iops_peak", 200},
		{"sanset_vm_disk_read_latency_ms/scsi0:1", 35},
		{"sanset_vm_cpu_ready_pct", 2},
	} {
		if v, ok := got[tc.name]; !ok || v != tc.want {
			t.Errorf("%s = %v (present %v), want %v", tc.name, v, ok, tc.want)
		}
	}
}

// CPU ready is a percent of the interval vCenter answered, not of 20 s.
func TestReadyPctUsesAnsweredInterval(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		info string
		sum  float64
		cpus float64
		want float64
	}{
		{"20 s", "20,2026-12-12T10:00:00Z", 2000, 2, 5},
		{"300 s", "300,2026-12-12T10:00:00Z", 30000, 2, 5},
		{"no interval field", "x,2026-12-12T10:00:00Z", 2000, 2, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &series{ts: []time.Time{t0}, v: []float64{tt.sum}, iv: sampleInterval(tt.info)}
			if got := s.readyPct(t0, tt.cpus); math.Abs(got-tt.want) > 1e-9 {
				t.Errorf("got %v want %v", got, tt.want)
			}
		})
	}
}
