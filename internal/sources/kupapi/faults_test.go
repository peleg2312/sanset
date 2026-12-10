package kupapi

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// kupRun fetches the fake API once with the given fault modes on and loads
// the folder it wrote.
type kupRun struct {
	exports            []*kuparashit.Export
	vms, hosts, noHost int
	noDS               int
	luns               map[string]bool // every host LUN and RDM
	problems           []string
	err                error
	dir                string
	srvClose           func()
	col                *Collector
	e                  *sim.Estate
	held               []string
	changed            bool
	lag                time.Duration
}

func runKup(t *testing.T, e *sim.Estate, shape, faults, dir string) kupRun {
	t.Helper()
	if err := e.SetFaults(faults); err != nil {
		t.Fatal(err)
	}
	h, err := e.KuparashitAPI(shape, "good")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	r := kupRun{dir: dir, luns: map[string]bool{}}
	res, err := NewCollector(cl, dir).Cycle(context.Background(), time.Now())
	r.err = err
	r.held, r.changed, r.lag = res.Sync.Held, res.Changed, res.Pull.Lag
	for _, d := range res.Sync.Downloads {
		r.problems = append(r.problems, d.Problems...)
	}
	r.exports, _ = (&kuparashit.Loader{}).Load(dir)
	for _, x := range r.exports {
		if x.Unread {
			t.Errorf("%s unread: %v", x.VC, x.Problems)
		}
		r.problems = append(r.problems, x.Problems...)
		r.hosts += len(x.ESX)
		for _, h := range x.ESX {
			for _, n := range h.LUNs {
				r.luns[n] = true
			}
		}
		for _, v := range x.VMs {
			r.vms++
			if _, ok := x.ESX[v.Hostname]; !ok {
				r.noHost++
			}
			for _, d := range v.AllDatastores() {
				if _, ok := x.DS[d]; !ok {
					r.noDS++
				}
			}
			for _, n := range v.NAAs {
				r.luns[n] = true
			}
		}
	}
	return r
}

// TestKupFaultModes: each messy answer of the real export is read whole: no
// vCenter is lost, no VM loses its host or datastore, no fake LUN appears.
// Before the fix, kup-odd-types failed the vCenters it touched (or the whole
// vm download in shape b), kup-placeholders made "naa.n/a" and local mpx.*
// disks LUNs, kup-name-drift left VMs without a host, and kup-gzip-raw failed
// the vm download.
func TestKupFaultModes(t *testing.T) {
	for _, shape := range sim.KupShapes {
		e := sim.New(sim.Small, 1)
		base := runKup(t, e, shape, "", t.TempDir())
		if base.err != nil || base.vms == 0 {
			t.Fatalf("shape %s baseline: %v, %d VMs", shape, base.err, base.vms)
		}
		for _, mode := range []string{sim.FaultKupOddTypes, sim.FaultKupPlaceholders, sim.FaultKupNameDrift, sim.FaultKupGzipRaw} {
			t.Run(shape+"/"+mode, func(t *testing.T) {
				r := runKup(t, e, shape, mode, t.TempDir())
				if r.err != nil {
					t.Fatalf("cycle: %v", r.err)
				}
				if len(r.exports) != len(base.exports) || r.vms != base.vms || r.hosts != base.hosts {
					t.Fatalf("vCenters %d/%d, VMs %d/%d, hosts %d/%d (problems %v)", len(r.exports), len(base.exports), r.vms, base.vms, r.hosts, base.hosts, r.problems)
				}
				if r.noHost > base.noHost || r.noDS > base.noDS {
					t.Errorf("VMs without host %d (base %d), datastores not found %d (base %d)", r.noHost, base.noHost, r.noDS, base.noDS)
				}
				for n := range r.luns {
					if !base.luns[n] {
						t.Errorf("LUN %q is not in the clean estate", n)
					}
				}
				if mode == sim.FaultKupPlaceholders && !strings.Contains(strings.Join(r.problems, "\n"), "not SAN devices") {
					t.Errorf("placeholders not reported: %v", r.problems)
				}
			})
		}
	}
}

// TestKupHTMLKeepsFiles: a proxy's HTML page sent with 200 fails the cycle
// with an error that says so, and the files of the last good cycle stay.
func TestKupHTMLKeepsFiles(t *testing.T) {
	e := sim.New(sim.Small, 1)
	dir := t.TempDir()
	if r := runKup(t, e, "a", "", dir); r.err != nil {
		t.Fatal(r.err)
	}
	before := map[string]string{}
	m, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range m {
		b, _ := os.ReadFile(f)
		before[f] = string(b)
	}
	r := runKup(t, e, "a", sim.FaultKupHTML, dir)
	if r.err == nil || !strings.Contains(r.err.Error(), `HTML or XML page titled "Proxy Error"`) {
		t.Fatalf("err %v", r.err)
	}
	for f, b := range before {
		if got, _ := os.ReadFile(f); string(got) != b {
			t.Errorf("%s changed", f)
		}
	}
}

// TestKupProbeNamesLeftOut: sanset probe says, per vCenter, what the
// topology will leave out (one plain line each).
func TestKupProbeNamesLeftOut(t *testing.T) {
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultKupPlaceholders); err != nil {
		t.Fatal(err)
	}
	h, _ := e.KuparashitAPI("a", "good")
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	cl, err := New(source(t, srv.URL, "good"), srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	r := cl.Probe(context.Background(), time.Now())
	found := false
	for _, c := range r.Checks {
		found = found || strings.HasPrefix(c.Name, "vCenter vc") && strings.Contains(c.Detail, "not SAN devices (local mpx.* disks, placeholders): left out")
	}
	if !found {
		t.Errorf("no left-out line in %+v", r.Checks)
	}
}
