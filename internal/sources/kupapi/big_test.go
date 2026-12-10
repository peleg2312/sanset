package kupapi

import (
	"bufio"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// bigEstate is the shape of a generated kuparashit API at a given size, in
// the real layout ({<vc>: {<name>: {...}}}). Bodies are written as they are
// generated, so the test's own memory stays flat.
type bigEstate struct {
	VCs, Hosts, LUNsPerHost, VMs, RDMsPerVM, DS int
}

// siteWorst is the site's worst case: 14 vCenters, 2,540 hosts each listing
// 2,048 NAAs (twice ESXi's 1,024 LUNs per host), 36,180 VMs each with 60
// RDMs, 8,000 datastores. About 300 MB of JSON.
var siteWorst = bigEstate{VCs: 14, Hosts: 2540, LUNsPerHost: 2048, VMs: 36180, RDMsPerVM: 60, DS: 8000}

func naa(i int) string { return fmt.Sprintf("naa.600009700001979%017x", i) }

func (e bigEstate) write(kind string, w io.Writer) {
	bw := bufio.NewWriterSize(w, 256<<10)
	defer bw.Flush()
	bw.WriteString("{")
	for v := 0; v < e.VCs; v++ {
		if v > 0 {
			bw.WriteString(",")
		}
		vc := fmt.Sprintf("vc%02d.corp.local", v+1)
		fmt.Fprintf(bw, "%q:{", vc)
		first := true
		sep := func() {
			if !first {
				bw.WriteString(",")
			}
			first = false
		}
		switch kind {
		case kuparashit.KindESX:
			for h := v; h < e.Hosts; h += e.VCs {
				sep()
				fmt.Fprintf(bw, `"esx%05d.corp.local":{"pwwns":["10:00:00:00:c9:%02x:%02x:01","10:00:00:00:c9:%02x:%02x:02"],"url":"https://%s/ui/host-%d","vc":%q,"cluster":"cl%03d","fi":"fi%02d","luns":[`, h, h>>8, h&255, h>>8, h&255, vc, h, vc, h/16, h%8)
				base := (h / 16) * 1000 // hosts of one cluster see mostly the same LUNs
				for l := 0; l < e.LUNsPerHost; l++ {
					if l > 0 {
						bw.WriteString(",")
					}
					bw.WriteString(`"` + naa(base+l) + `"`)
				}
				bw.WriteString("]}")
			}
		case kuparashit.KindVM:
			for m := v; m < e.VMs; m += e.VCs {
				sep()
				h := m % e.Hosts
				fmt.Fprintf(bw, `"vm-%06d":{"hostname":"esx%05d.corp.local","datastore":"ds%05d","url":"https://%s/ui/vm-%d","naas":[`, m, h, m%e.DS, vc, m)
				for r := 0; r < e.RDMsPerVM; r++ {
					if r > 0 {
						bw.WriteString(",")
					}
					bw.WriteString(`"` + naa((h/16)*1000+r) + `"`)
				}
				bw.WriteString("]}")
			}
		case kuparashit.KindDS:
			for d := v; d < e.DS; d += e.VCs {
				sep()
				fmt.Fprintf(bw, `"ds%05d":{"naa":%q,"url":"https://%s/ui/ds-%d","cluster":"dsc%03d","size":%d}`, d, naa(d), vc, d, d/32, int64(4)<<40)
			}
		}
		bw.WriteString("}")
	}
	bw.WriteString("}")
}

// bigServer serves the three downloads; gzip when asked and gz is set.
func bigServer(e bigEstate, gz bool) *httptest.Server {
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind := strings.TrimPrefix(r.URL.Path, "/")
		w.Header().Set("Content-Type", "application/json")
		var out io.Writer = w
		if gz && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
			defer zw.Close()
			out = zw
		}
		e.write(kind, out)
	}))
}

// heapPeak samples the live heap until stop; it returns the highest value
// above the heap at start.
func heapPeak() (stop func() uint64) {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base := ms.HeapAlloc
	var peak atomic.Uint64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(20 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > base && m.HeapAlloc-base > peak.Load() {
					peak.Store(m.HeapAlloc - base)
				}
			}
		}
	}()
	return func() uint64 { close(done); wg.Wait(); return peak.Load() }
}

func liveHeap() uint64 {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// TestSiteScaleDownload: the site's worst case end to end (API -> files ->
// Loader). Set SANSET_BIG=1 (about 300 MB of JSON, a minute); scale with
// SANSET_BIG=<divisor>. Reports the peak heap of each step.
func TestSiteScaleDownload(t *testing.T) {
	v := os.Getenv("SANSET_BIG")
	if v == "" {
		t.Skip("set SANSET_BIG=1 to run the site-size download")
	}
	div, _ := strconv.Atoi(v)
	e := siteWorst
	if div > 1 {
		e.Hosts, e.VMs, e.DS = e.Hosts/div, e.VMs/div, e.DS/div
	}
	srv := bigServer(e, os.Getenv("SANSET_BIG_GZIP") != "")
	defer srv.Close()
	cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "kup")
	col := NewCollector(cl, dir)
	base := liveHeap()
	stop := heapPeak()
	t0 := time.Now()
	r, err := col.Cycle(context.Background(), time.Now())
	peak := stop()
	if err != nil {
		t.Fatal(err)
	}
	took, wire, objects := time.Since(t0), r.Pull.Bytes, r.Pull.Objects
	r = Result{}
	held := liveHeap() - min(base, liveHeap())
	t.Logf("fetch+write: %s, %d MB over the wire, %d objects, peak heap +%d MB, held after +%d MB",
		took.Round(time.Millisecond), wire>>20, objects, peak>>20, held>>20)

	base = liveHeap()
	stop = heapPeak()
	t0 = time.Now()
	ex, err := (&kuparashit.Loader{}).Load(dir)
	peak = stop()
	if err != nil {
		t.Fatal(err)
	}
	hosts, vms := 0, 0
	for _, x := range ex {
		hosts += len(x.ESX)
		vms += len(x.VMs)
	}
	t.Logf("load: %s, %d vCenters, %d hosts, %d VMs, peak heap +%d MB, held +%d MB",
		time.Since(t0).Round(time.Millisecond), len(ex), hosts, vms, peak>>20, (liveHeap()-min(base, liveHeap()))>>20)
	if hosts != e.Hosts || vms != e.VMs {
		t.Fatalf("hosts %d of %d, VMs %d of %d", hosts, e.Hosts, vms, e.VMs)
	}
	if os.Getenv("SANSET_BIG_TOPO") != "" {
		base = liveHeap()
		stop = heapPeak()
		t0 = time.Now()
		st, err := topology.Build(context.Background(), filepath.Join(t.TempDir(), "topology.db"), ex, topology.Inputs{})
		peak = stop()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("topology build: %s, %d VMs, %d LUNs, peak heap +%d MB", time.Since(t0).Round(time.Millisecond), st.VMs, st.LUNs, peak>>20)
	}
	t.Logf("process peak RSS (VmHWM): %s", vmHWM())
	runtime.KeepAlive(ex)
	runtime.KeepAlive(col)
}

// vmHWM is the process's peak resident memory (Linux), or "".
func vmHWM() string {
	b, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "VmHWM:") {
			return strings.TrimSpace(strings.TrimPrefix(l, "VmHWM:"))
		}
	}
	return ""
}

// TestDownloadHoldsNoItems: after a cycle nothing of the downloads is kept
// in memory (at site size they are hundreds of MB); gzip is used when the
// server offers it.
func TestDownloadHoldsNoItems(t *testing.T) {
	e := siteWorst
	e.Hosts, e.LUNsPerHost, e.VMs, e.DS = 254, 512, 3618, 800 // about 8 MB of JSON
	for _, gz := range []bool{false, true} {
		srv := bigServer(e, gz)
		cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		col := NewCollector(cl, filepath.Join(t.TempDir(), "kup"))
		base := liveHeap()
		r, err := col.Cycle(context.Background(), time.Now())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		wire, objects, states := r.Pull.Bytes, r.Pull.Objects, len(r.State)
		r = Result{}
		held := int64(liveHeap()) - int64(base)
		t.Logf("gzip %v: %d KB over the wire, held after the cycle %d KB", gz, wire>>10, held>>10)
		if objects != e.Hosts+e.VMs+e.DS || states != 4*e.VCs { // 3 object counts + the stale flag per vCenter
			t.Fatalf("objects %d states %d", objects, states)
		}
		if held > 2<<20 {
			t.Errorf("gzip %v: %d KB held after the cycle; the downloads must not be kept", gz, held>>10)
		}
		if gz && wire > 4<<20 {
			t.Errorf("gzip offered but %d KB came over the wire", wire>>10)
		}
		runtime.KeepAlive(col)
	}
}

// TestValidatorsOnlyAfterWrite: a 304 never stands for data that was
// fetched but not written. esx changes (new ETag) in a cycle whose vm
// download fails; the next cycle must still write the new esx data even
// though the server would answer 304 to the new ETag.
func TestValidatorsOnlyAfterWrite(t *testing.T) {
	var mu sync.Mutex
	bodies := map[string]string{
		"esx": `{"vc-1":{"esx-1":{"cluster":"c1"}}}`,
		"vm":  `{"vc-1":{"vm-1":{"hostname":"esx-1"}}}`,
		"ds":  `{"vc-1":{"ds-1":{"naa":"naa.1"}}}`,
	}
	failVM := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		kind := strings.TrimPrefix(r.URL.Path, "/")
		if kind == "vm" && failVM {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		tag := fmt.Sprintf(`"%x"`, len(bodies[kind])*31+int(bodies[kind][len(bodies[kind])/2]))
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		io.WriteString(w, bodies[kind])
	}))
	defer srv.Close()
	cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "kup")
	col := NewCollector(cl, dir)
	if _, err := col.Cycle(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	bodies["esx"] = `{"vc-1":{"esx-1":{"cluster":"c2"},"esx-2":{"cluster":"c2"}}}`
	failVM = true
	mu.Unlock()
	if _, err := col.Cycle(context.Background(), time.Now()); err == nil {
		t.Fatal("vm failed but the cycle did not")
	}
	mu.Lock()
	failVM = false
	mu.Unlock()
	r, err := col.Cycle(context.Background(), time.Now())
	if err != nil || !r.Changed {
		t.Fatalf("third cycle: %v changed %v", err, r.Changed)
	}
	ex, _ := (&kuparashit.Loader{}).Load(dir)
	if len(ex) != 1 || len(ex[0].ESX) != 2 || len(ex[0].VMs) != 1 || len(ex[0].DS) != 1 {
		t.Fatalf("files: %+v", ex)
	}
	// And now all three are unchanged: 304s, nothing written.
	n := cl.NotModified.Load()
	r, err = col.Cycle(context.Background(), time.Now())
	if err != nil || r.Changed || !r.Sync.Unchanged || cl.NotModified.Load() != n+3 || r.Pull.Objects != 4 {
		t.Fatalf("fourth cycle: %v changed %v unchanged %v 304s %d objects %d", err, r.Changed, r.Sync.Unchanged, cl.NotModified.Load()-n, r.Pull.Objects)
	}
}

// BenchmarkParseDownload: one esx download of 64 hosts x 2,048 NAAs.
func BenchmarkParseDownload(b *testing.B) {
	e := bigEstate{VCs: 2, Hosts: 64, LUNsPerHost: 2048, VMs: 1, DS: 1}
	var buf strings.Builder
	e.write(kuparashit.KindESX, &buf)
	body := buf.String()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kuparashit.ParseDownload(kuparashit.KindESX, strings.NewReader(body)); err != nil {
			b.Fatal(err)
		}
	}
}
