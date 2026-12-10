package mds

import (
	"context"
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestITLReadQuery(t *testing.T) {
	for _, tc := range []struct {
		proto, side, port string
		rung              int
		want              []string
		not               []string
	}{
		{"scsi", "initiator", "", 0, []string{"from fc-scsi.scsi_initiator_itl_flow limit 20000'", ",lun,", "total_write_io_array_delay_time", "active_io_read_count"}, []string{"where"}},
		{"scsi", "target", "fc1/5", 1, []string{"from fc-scsi.scsi_target_itl_flow where port=fc1/5 limit 20000'", "total_time_metric_based_read_io_count"}, []string{"delay"}},
		{"scsi", "initiator", "", 2, []string{"total_read_io_bytes", "read_io_aborts"}, []string{"time_metric_based", "active_io"}},
		{"scsi", "initiator", "", 3, []string{"total_read_io_initiation_time"}, []string{"bytes", "aborts"}},
		{"nvme", "target", "", 1, []string{"from fc-nvme.nvme_target_itn_flow", ",namespace_id,"}, []string{",lun,"}},
		{"scsi", "initiator", "", 9, []string{"total_read_io_initiation_time"}, []string{"bytes"}}, // out of range: the smallest set
	} {
		q := ITLReadQuery(tc.proto, tc.side, tc.rung, tc.port, flowLimit)
		if !config.SafeShow(q) {
			t.Errorf("%q is not a safe show command", q)
		}
		for _, w := range tc.want {
			if !strings.Contains(q, w) {
				t.Errorf("%q: missing %q", q, w)
			}
		}
		for _, w := range tc.not {
			if strings.Contains(q, w) {
				t.Errorf("%q: has %q", q, w)
			}
		}
		if strings.Contains(q, "clear") || strings.Contains(q, "differential") {
			t.Errorf("%q resets counters", q)
		}
	}
}

func TestITLStartRung(t *testing.T) {
	for ver, want := range map[string]int{"9.4(2a)": 0, "9.2(2)": 0, "9.2(1)": 1, "8.4(2c)": 1, "8.3(2)": 1, "8.3(1)": 2, "": 1, "garbage": 2} {
		if got := itlStartRung(ver); got != want {
			t.Errorf("%q: rung %d, want %d", ver, got, want)
		}
	}
}

func TestParseITL(t *testing.T) {
	rows, err := ParseITL(readFixture(t, "itl_read_full.txt"), "scsi", "initiator")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3", len(rows))
	}
	r := rows[1]
	if r.LUN != "1" || r.Target != "0x010200" || r.Port != "fc1/1" || r.VSAN != 10 {
		t.Errorf("row 2 keys: %+v", r)
	}
	if !r.Has.Bytes || !r.Has.Errors || !r.Has.Active || !r.Has.Delay {
		t.Errorf("row 2 has %+v, want all", r.Has)
	}
	if r.Aborts != 5 || r.Failures != 2 || r.Active != 18 || r.HostDelayUs != 18e6 {
		t.Errorf("row 2 errors/active/delay: %+v", r)
	}
	if rows[2].LUN != "2" {
		t.Errorf("hex LUN %q, want 2", rows[2].LUN)
	}

	old, err := ParseITL(readFixture(t, "itl_read_831.txt"), "scsi", "target")
	if err != nil || len(old) != 1 {
		t.Fatalf("8.3(1) rows %v, %v", old, err)
	}
	if o := old[0]; o.ReadTimed != 1000 || o.Has.Active || o.Has.Delay || !o.Has.Bytes || o.LUN != "5" || o.VSAN != 20 {
		t.Errorf("8.3(1) row: %+v", o)
	}

	nv, err := ParseITL(readFixture(t, "itn_read_nvme.txt"), "nvme", "initiator")
	if err != nil || len(nv) != 1 || nv[0].LUN != "ns12" || nv[0].Has.Bytes {
		t.Fatalf("NVMe rows %+v, %v", nv, err)
	}

	if _, err := ParseITL(`{"values":{"1":{"port":"fc1/1","vsan":"10","initiator_id":"0x1","target_id":"0x2","lun":"1"}}}`, "scsi", "initiator"); err == nil {
		t.Error("rows without time totals parsed as 0 ms")
	}
	if rows, err := ParseITL("Table is empty", "scsi", "initiator"); err != nil || len(rows) != 0 {
		t.Errorf("empty answer: %v, %v", rows, err)
	}
}

func TestDiffITL(t *testing.T) {
	prev := ITLStat{ReadIOs: 100, WriteIOs: 50, ReadTimed: 100, WriteTimed: 50, ReadECTUs: 100000, WriteECTUs: 100000, Aborts: 2}
	cur := ITLStat{ReadIOs: 700, WriteIOs: 50, ReadTimed: 700, WriteTimed: 50, ReadECTUs: 700000, WriteECTUs: 100000, Aborts: 2, Active: 4}
	d := diffITL(prev, cur, 600)
	if d.IOs != 600 || d.Timed != 600 || d.ReadECT != 600000 || d.Aborts != 0 || d.Active != 4 {
		t.Errorf("delta %+v", d)
	}
	if e := d.ECTMs(); e == nil || math.Abs(*e-1) > 1e-9 {
		t.Errorf("ECT %v, want 1 ms", e)
	}
	// The flow aged out and came back: its new totals are the difference.
	reset := ITLStat{ReadIOs: 10, ReadTimed: 10, ReadECTUs: 50000}
	d = diffITL(cur, reset, 600)
	if d.IOs != 10 || d.ReadECT != 50000 {
		t.Errorf("after reset %+v", d)
	}
	if e := (itlDelta{}).ECTMs(); e != nil {
		t.Errorf("no I/O: ECT %v, want nil", *e)
	}
}

func row(init, tgt, lun string, ect float64, ios float64) itlRow {
	s := ITLStat{Proto: "scsi", Side: "initiator", Port: "fc1/1", VSAN: 10, Initiator: init, Target: tgt, LUN: lun}
	return itlRow{s, itlDelta{IOs: ios, Timed: ios, ReadECT: ect * 1000 * ios, ReadTimed: ios, Secs: 600}}
}

func TestPickITLs(t *testing.T) {
	rows := []itlRow{
		row("0x1", "0xa", "1", 1.0, 6000),
		row("0x1", "0xb", "1", 9.0, 6000), // much slower than its sibling: a path problem
		row("0x2", "0xa", "7", 30, 6000),  // slowest, but alone
		row("0x3", "0xa", "4", 50, 60),    // 0.1 IOPS: not ranked
		row("0x4", "0xa", "2", 1.1, 6000),
		row("0x4", "0xb", "2", 1.3, 6000), // siblings close: no imbalance
	}
	got := PickITLs(rows, 2)
	want := []string{rows[2].s.Key(), rows[1].s.Key(), rows[0].s.Key()}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("picked %v\nwant %v", got, want)
	}
	if got := PickITLs(rows, 10); len(got) != 5 {
		t.Errorf("top 10: %d picks, want 5 (the idle one left out)", len(got))
	}
	for _, tc := range []struct {
		ect, med float64
		want     bool
	}{{9, 1, true}, {3, 1, true}, {2.5, 1, false}, {0.8, 0.3, false}, {40, 19, true}, {30, 16, false}} {
		if Imbalanced(tc.ect, tc.med) != tc.want {
			t.Errorf("Imbalanced(%v, %v) != %v", tc.ect, tc.med, tc.want)
		}
	}
}

func TestReleaseAtLeast(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want bool
	}{{"9.2(2)", true}, {"9.3(1)", true}, {"10.1(1)", true}, {"9.2(1)", false}, {"8.4(2f)", false}, {"", false}} {
		if releaseAtLeast(tc.v, 9, 2, 2) != tc.want {
			t.Errorf("%q >= 9.2(2): want %v", tc.v, tc.want)
		}
	}
}

func TestAnalyticsNVMe(t *testing.T) {
	if AnalyticsNVMe("interface fc1/1\n  analytics type fc-scsi\n") {
		t.Error("fc-scsi read as NVMe")
	}
	if !AnalyticsNVMe("interface fc1/1\n  analytics type fc-all\n") || !AnalyticsNVMe("interface fc1/2\n  analytics type fc-nvme\n") {
		t.Error("fc-all / fc-nvme not seen")
	}
}

// Two rounds against a fake switch: the second one's differences reach
// the path counters; the degraded path's ECT is 15 ms, its sibling's 0.9 ms.
func TestReadITLTwoRounds(t *testing.T) {
	first := readFixture(t, "itl_read_full.txt")
	q := ITLReadQuery("scsi", "initiator", 0, "", flowLimit)
	fs := &fakeSwitch{t: t, overrideRaw: map[string]string{}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, err := New(testSource(t, srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, "")
	col.inv = &Inventory{Version: "9.4(2a)", AnalyticsPorts: []string{"fc1/1"}}
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	if _, err := col.readITL(ctx, now); err != nil {
		t.Fatalf("round 1: %v", err)
	}
	if fs.asked["cli_show_ascii "+q] != 1 {
		t.Fatalf("asked %v, want the full field set once", fs.asked)
	}
	// Round 2: every total doubled (the same rates again).
	doubled := doubleTotals(t, first)
	os.WriteFile("testdata/zz_itl_round2.txt", []byte(doubled), 0o644)
	t.Cleanup(func() { os.Remove("testdata/zz_itl_round2.txt") })
	fs.override = map[string]string{q: "zz_itl_round2.txt"}
	ss, err := col.readITL(ctx, now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("round 2: %v", err)
	}
	vals := map[string]float64{}
	for _, s := range ss {
		vals[s.Key()] = s.Value
	}
	ect := func(tgt string) float64 {
		var us, n float64
		for k, v := range vals {
			if strings.HasPrefix(k, "sanset_mds_path_") && strings.Contains(k, `target="`+tgt+`"`) {
				switch {
				case strings.HasPrefix(k, "sanset_mds_path_ect_us_total"):
					us += v
				case strings.HasPrefix(k, "sanset_mds_path_timed_ios_total"):
					n += v
				}
			}
		}
		return us / n / 1000
	}
	if e := ect("0x010100"); math.Abs(e-0.895) > 0.01 {
		t.Errorf("healthy path ECT %.3f ms, want ~0.9", e)
	}
	if e := ect("0x010200"); math.Abs(e-11.25) > 0.01 {
		t.Errorf("degraded path ECT %.3f ms, want 11.25", e)
	}
	itl := 0
	for k := range vals {
		if strings.HasPrefix(k, "sanset_mds_itl_ect_us_total") {
			itl++
		}
	}
	if itl == 0 {
		t.Error("no per-ITL series for the slow LUN")
	}
	if col.itl.Rows != 3 {
		t.Errorf("rows %d, want 3", col.itl.Rows)
	}
}

// doubleTotals doubles every running total of a fixture (gauges stay).
func doubleTotals(t *testing.T, text string) string {
	rows, err := parseQuery(text)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"values":{`)
	for i, r := range rows {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"` + itoa(i+1) + `":{`)
		first := true
		for k, v := range r {
			if !first {
				b.WriteString(",")
			}
			first = false
			if strings.HasPrefix(k, "total_") || strings.HasSuffix(k, "_aborts") || strings.HasSuffix(k, "_failures") {
				var f float64
				for _, c := range v {
					f = f*10 + float64(c-'0')
				}
				v = itoa(int(2 * f))
			}
			b.WriteString(`"` + k + `":"` + v + `"`)
		}
		b.WriteString("}")
	}
	b.WriteString("}}")
	return b.String()
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}
