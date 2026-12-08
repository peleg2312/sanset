package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIOMix(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		name     string
		src      mixSrc
		v        [4]map[string]float64
		kb, read *float64
	}{
		{"PowerMax: 200 MB/s over 1,600 IOPS, 1,200 reads", pmaxMix,
			[4]map[string]float64{{"g": 1600}, {"g": 200}, {"g": 1200}, {"g": 400}}, f(128), f(75)},
		{"NetApp: bytes per second", naMix,
			[4]map[string]float64{{"l": 1000}, {"l": 8 << 20}, {"l": 0}, {"l": 1000}}, f(8192.0 / 1000), f(0)},
		{"no I/O: nothing to say", pfMix,
			[4]map[string]float64{{"v": 0}, {"v": 0}, {"v": 0}, {"v": 0}}, nil, nil},
		{"read split not reported", pmaxMix,
			[4]map[string]float64{{"g": 100}, {"g": 1}, nil, nil}, f(10.24), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			var k string
			for k = range c.v[0] {
			}
			m := c.src.mix(c.v, k)
			if !eqp(m.IOKB, c.kb) || !eqp(m.ReadPct, c.read) {
				t.Errorf("got %v KB %v%% reads, want %v %v", mixVal(m.IOKB), mixVal(m.ReadPct), mixVal(c.kb), mixVal(c.read))
			}
		})
	}
}

func eqp(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	d := *a - *b
	return d < 1e-9 && d > -1e-9
}

func mixVal(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// Large I/O warns only while the object is slow, and the verdict says so in one line.
func TestIOSizeCheck(t *testing.T) {
	kb, rd := 256.0, 20.0
	m := IOMix{IOKB: &kb, ReadPct: &rd}
	if c := ioSizeCheck(m, "ok"); c.State != "ok" || c.Note != "20% reads" {
		t.Errorf("not slow: %+v", c)
	}
	c := ioSizeCheck(m, "bad")
	if c.State != "warn" || !strings.Contains(c.Note, "large I/O") {
		t.Errorf("slow: %+v", c)
	}
	if s := largeIOText(&c); s != " Its I/O is large (256 KB on average): latency per I/O is higher." {
		t.Errorf("text %q", s)
	}
	small := 8.0
	if c := ioSizeCheck(IOMix{IOKB: &small}, "bad"); c.State != "ok" || largeIOText(&c) != "" {
		t.Errorf("small I/O: %+v", c)
	}
	if c := ioSizeCheck(IOMix{}, "bad"); c.State != "nodata" {
		t.Errorf("no data: %+v", c)
	}
}

// The reads go to the store by name and object: two NetApp clusters with the
// same LUN names keep their own numbers.
func TestIOMixLoad(t *testing.T) {
	lun := func(cl string) map[string]string {
		return map[string]string{"cluster": cl, "svm": "s", "volume": "v", "lun": "l"}
	}
	vm := httptest.NewServer(promFake{
		{"lun_read_ops", lun("a"), 300}, {"lun_write_ops", lun("a"), 100},
		{"lun_read_data", lun("a"), 300 * 4096}, {"lun_write_data", lun("a"), 100 * 4096},
		{"lun_read_ops", lun("b"), 10}, {"lun_write_ops", lun("b"), 90},
		{"lun_read_data", lun("b"), 10 * 512 << 10}, {"lun_write_data", lun("b"), 90 * 512 << 10},
	})
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		m, err := s.instant(context.Background(), q, key)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	key := func(l map[string]string) string { return l["cluster"] }
	got := naMix.load(try, "cluster, svm, volume, lun", `{cluster=~"a|b",svm="s",volume="v",lun="l"}`, key)
	if a := got("a"); !eqp(a.IOKB, ptrF(4)) || !eqp(a.ReadPct, ptrF(75)) {
		t.Errorf("a: %v KB %v%%", mixVal(a.IOKB), mixVal(a.ReadPct))
	}
	if b := got("b"); !eqp(b.IOKB, ptrF(512)) || !eqp(b.ReadPct, ptrF(10)) {
		t.Errorf("b: %v KB %v%%", mixVal(b.IOKB), mixVal(b.ReadPct))
	}
}

func ptrF(v float64) *float64 { return &v }
