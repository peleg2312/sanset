package vcenter

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

const sizeFault = `<?xml version="1.0" encoding="UTF-8"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" ` +
	`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body><soapenv:Fault><faultcode>ServerFaultCode</faultcode>` +
	`<faultstring>A specified parameter was not correct: querySpec.size</faultstring><detail><InvalidArgumentFault xmlns="urn:vim25" ` +
	`xsi:type="InvalidArgument"><invalidProperty>querySpec.size</invalidProperty></InvalidArgumentFault></detail></soapenv:Fault></soapenv:Body></soapenv:Envelope>`

// A vCenter that does apply vpxd.stats.maxQueryMetrics (256 on the fake
// vc01) to real-time queries: the first refused batch drops the batch size
// to that limit, every VM still gets its numbers, and the next cycle asks
// at the lower size straight away (no refusal again).
func TestRealtimeLimitFallback(t *testing.T) {
	e := sim.New(sim.Small, 1)
	fake := e.VCenter(0)
	refused := 0
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		if soapMethod(b) == "QueryPerf" && bytes.Count(b, []byte("<metricId>")) > 256 {
			refused++
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, sizeFault)
			return
		}
		fake.ServeHTTP(w, r)
	})
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	ctx := context.Background()
	defer col.Close(ctx)
	now := time.Now()
	r, err := col.Cycle(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if refused == 0 {
		t.Fatal("the fake never refused: the test asks nothing big")
	}
	if col.limit != 256 {
		t.Errorf("limit after a refusal %d, want vCenter's 256", col.limit)
	}
	if n := len(byName(r.Samples, "sanset_vm_read_latency_ms")); n == 0 || strings.Contains(r.Pull.Warn, "failed") {
		t.Errorf("%d VM samples, warn %q", n, r.Pull.Warn)
	}
	before := refused
	if _, err := col.Cycle(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if refused != before {
		t.Errorf("%d more refusals in the next cycle", refused-before)
	}
}

// The weekly full read asks the same collectors from the empty version:
// everything again, no new view, collector or filter.
func TestWeeklyFullReadReusesCollectors(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	ctx := context.Background()
	defer col.Close(ctx)
	now := time.Now()
	if _, err := col.Cycle(ctx, now); err != nil {
		t.Fatal(err)
	}
	first := col.Inventory()
	pcs := cl.rt.MethodCalls("CreatePropertyCollector")
	views := cl.rt.MethodCalls("CreateContainerView")
	if _, err := col.Cycle(ctx, now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	inv := col.Inventory()
	if inv == first || !inv.FullAt.Equal(now.Add(8*24*time.Hour)) {
		t.Fatalf("no full read after a week (full at %v)", inv.FullAt)
	}
	if len(inv.VMs) != len(first.VMs) || len(inv.Hosts) != len(first.Hosts) || len(inv.DS) != len(first.DS) {
		t.Errorf("full read: %d VMs %d hosts %d DS, before %d %d %d", len(inv.VMs), len(inv.Hosts), len(inv.DS), len(first.VMs), len(first.Hosts), len(first.DS))
	}
	for _, h := range inv.Hosts {
		if !h.storageRead || len(h.MP) == 0 {
			t.Errorf("host %s: storage not read again", h.Name)
			break
		}
	}
	if cl.rt.MethodCalls("CreatePropertyCollector") != pcs || cl.rt.MethodCalls("CreateContainerView") != views {
		t.Error("the daily full read built new collectors")
	}
}

// Answers come gzip-compressed when vCenter compresses them: the client
// asks for gzip, decodes it, and counts the wire bytes.
func TestGzipAnswers(t *testing.T) {
	e := sim.New(sim.Small, 1)
	fake := e.VCenter(0)
	var plain, gz int
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			gz++
		} else {
			plain++
		}
		fake.ServeHTTP(w, r)
	})
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	ctx := context.Background()
	defer col.Close(ctx)
	r, err := col.Cycle(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if plain != 0 || gz == 0 {
		t.Errorf("%d calls without gzip, %d with", plain, gz)
	}
	if len(col.Inventory().Hosts) == 0 || len(r.Samples) == 0 {
		t.Fatal("gzip answers not decoded")
	}
	// Wire bytes: the multipath tables alone are megabytes of XML.
	if b := cl.Stats().Bytes; b <= 0 || b > 8<<20 {
		t.Errorf("%d wire bytes for the first cycle of a small vCenter", b)
	}
	t.Logf("first cycle: %d calls, %d KB on the wire", r.Pull.Calls, cl.Stats().Bytes>>10)
}

const systemFault = `<?xml version="1.0" encoding="UTF-8"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" ` +
	`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body><soapenv:Fault><faultcode>ServerFaultCode</faultcode>` +
	`<faultstring>A general system error occurred: internal error</faultstring><detail><SystemErrorFault xmlns="urn:vim25" ` +
	`xsi:type="SystemError"><reason>internal error</reason></SystemErrorFault></detail></soapenv:Fault></soapenv:Body></soapenv:Envelope>`

// A vCenter that cannot take big real-time calls but says nothing useful
// (a plain server fault): the failed batch is split and asked again in the
// same cycle, every VM gets its numbers, and the next cycle asks smaller
// calls at once (no failure again). A vCenter failing every call is not
// asked more than a few extra calls.
func TestBigQueryFailureSplits(t *testing.T) {
	e := sim.New(sim.Small, 1)
	fake := e.VCenter(0)
	const most = 600 // metric ids this vCenter takes in one QueryPerf (a host with its datastore devices asks a few hundred)
	failed, perf := 0, 0
	always := false
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		if soapMethod(b) == "QueryPerf" {
			perf++
			if always || bytes.Count(b, []byte("<metricId>")) > most {
				failed++
				w.Header().Set("Content-Type", "text/xml; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, systemFault)
				return
			}
		}
		fake.ServeHTTP(w, r)
	})
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	ctx := context.Background()
	defer col.Close(ctx)
	now := time.Now()
	r, err := col.Cycle(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if failed == 0 {
		t.Fatal("the fake never failed: the test asks nothing big")
	}
	if col.missedVMs != 0 || len(byName(r.Samples, "sanset_vm_read_latency_ms")) == 0 {
		t.Errorf("%d VMs without numbers after the split, warn %q", col.missedVMs, r.Pull.Warn)
	}
	before, p1 := failed, perf
	r, err = col.Cycle(ctx, now.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if failed != before {
		t.Errorf("%d more failures in the next cycle: the batch was not kept smaller", failed-before)
	}
	// Every call fails: the cycle asks its batches and at most 8 of them
	// split (16 more calls); nothing is re-asked when every VM is missing.
	steady := perf - p1
	always = true
	p0 := perf
	col.Cycle(ctx, now.Add(10*time.Minute))
	if n := perf - p0; n > steady+16 {
		t.Errorf("%d QueryPerf calls in a cycle where vCenter fails every call (steady %d)", n, steady)
	}
}
