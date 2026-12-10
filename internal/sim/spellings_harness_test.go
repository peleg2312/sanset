package sim

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// siteRun is what a whole estate gives after every real reader and the
// topology build: every number a join bug would move.
type siteRun struct {
	Stats   topology.Stats
	Tables  map[string]int
	Issues  map[string]int
	Verdict map[string]int // removal verdict -> LUNs
	Impact  map[string]string
	Matched map[string]int  // by source
	Series  map[string]bool // metric series the collectors produced: name{labels}
}

func (r *siteRun) addSeries(src string, ss ...[]metrics.Sample) {
	for _, list := range ss {
		for _, s := range list {
			var ls []string
			for _, l := range s.Labels {
				ls = append(ls, l.Name+"="+l.Value)
			}
			sort.Strings(ls)
			r.Series[src+" "+s.Name+"{"+strings.Join(ls, ",")+"}"] = true
		}
	}
}

func (r *siteRun) seriesLines() []string {
	var out []string
	for k := range r.Series {
		out = append(out, "series "+k)
	}
	sort.Strings(out)
	return out
}

func (r *siteRun) lines() []string {
	st := r.Stats
	st.Duration, st.ChangesTook, st.SHA256 = 0, 0, ""
	out := []string{fmt.Sprintf("stats %+v", st)}
	out = append(out, r.seriesLines()...)
	for _, m := range []map[string]int{r.Tables, r.Issues, r.Verdict, r.Matched} {
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			out = append(out, fmt.Sprintf("%s=%d", k, m[k]))
		}
	}
	var ks []string
	for k := range r.Impact {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		out = append(out, "impact "+k+": "+r.Impact[k])
	}
	return out
}

// runSite reads every source of e with its real reader and builds the
// topology. ontapVM, when set, is a VictoriaMetrics URL that Harvest's
// exporters were pushed into.
func runSite(t *testing.T, e *Estate, ontapVM string) *siteRun {
	t.Helper()
	s := e.Scale
	ctx := context.Background()
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	t.Setenv("SIM_PW", "x")
	parse := func(yaml, url string) config.Source {
		cfg, err := config.Parse([]byte("sources:\n  - " + yaml + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		src := cfg.Sources[0]
		src.URL = url
		src.Budget.MaxCallsPerSecond = 1000
		return src
	}
	var in topology.Inputs
	series := &siteRun{Series: map[string]bool{}}
	invDir := t.TempDir()
	for i := 0; i < s.Switches; i++ {
		srv := httptest.NewServer(e.MDS(i))
		name, fab := e.SwitchName(i)
		resetMDSLogins(t)
		c, err := mds.New(parse(fmt.Sprintf("{name: %s, type: mds, url: https://x.example, username: ro, password_file: %s, mds: {fabric: %s}}", name, pw, fab), srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		col := mds.NewCollector(c, invDir)
		now := time.Now()
		for k := 0; k < 2; k++ {
			res, err := col.Cycle(ctx, now.Add(time.Duration(k)*5*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			series.addSeries("mds", res.Samples, res.State)
		}
		srv.Close()
	}
	if in.Fabric, err = mds.LoadDir(invDir); err != nil || len(in.Fabric) != s.Switches {
		t.Fatalf("fabric %d %v", len(in.Fabric), err)
	}
	pmDir := t.TempDir()
	for i := 0; i < s.Unispheres; i++ {
		srv := httptest.NewServer(e.Unisphere(i))
		c, err := unisphere.New(parse(fmt.Sprintf("{name: unisphere-%d, type: unisphere, url: https://x.example, username: ro, password_file: %s}", i+1, pw), srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		col := unisphere.NewCollector(c)
		col.Dir = pmDir
		res, err := col.Cycle(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		series.addSeries("uni", res.Samples, res.State)
		srv.Close()
	}
	if in.PowerMax, err = unisphere.LoadDir(pmDir); err != nil {
		t.Fatal(err)
	}
	src := func(typ, url string, i int) config.Source {
		c := config.Source{Name: fmt.Sprintf("%s-%d", typ, i), Type: typ, URL: url, Username: "ro", PasswordEnv: "SIM_PW"}
		c.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		return c
	}
	for i := 0; i < s.PowerFlex; i++ {
		srv := httptest.NewServer(e.PowerFlex(i))
		c, err := powerflex.New(src(config.TypePowerFlex, srv.URL, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(ctx, time.Now())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		in.PowerFlex = append(in.PowerFlex, inv)
	}
	for i := 0; i < s.OCPClusters; i++ {
		srv := httptest.NewServer(e.OpenShift(i))
		c, err := ocp.New(src(config.TypeOCP, srv.URL, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(ctx, time.Now())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		inv.Cluster = fmt.Sprintf("ocp%d", i+1)
		in.OpenShift = append(in.OpenShift, inv)
	}
	{
		srv := httptest.NewServer(e.UCSCentral())
		cfgsrc := parse(fmt.Sprintf("{name: central, type: ucs, url: https://central, username: ro, password_file: %s, ucs: {mode: central}}", pw), srv.URL)
		c, err := ucs.New(cfgsrc, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := ucs.NewCollector(c, t.TempDir()).Cycle(ctx, time.Now())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		series.addSeries("ucs", res.State)
		in.UCS = res.Changed
	}
	if ontapVM != "" {
		vq := &metrics.VMClient{URL: ontapVM}
		inv, err := ontap.FromHarvest(ctx, vq, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		in.ONTAP = inv
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	st, err := topology.Build(ctx, path, ex, in)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	r := &siteRun{Stats: st, Tables: map[string]int{}, Verdict: map[string]int{}, Impact: map[string]string{}, Matched: map[string]int{}, Series: series.Series}
	if r.Issues, err = snap.IssueCounts(ctx); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE '%fts%' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'change%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		var c int
		if err := db.QueryRow("SELECT count(*) FROM " + n).Scan(&c); err == nil {
			r.Tables[n] = c
		}
	}
	// Aria: every sample's (vCenter, VM) must be a VM of the topology.
	{
		var vcs []string
		vr, err := db.Query(`SELECT name FROM vcenters`)
		if err != nil {
			t.Fatal(err)
		}
		for vr.Next() {
			var n string
			vr.Scan(&n)
			vcs = append(vcs, n)
		}
		vr.Close()
		known := map[string]bool{}
		mr, err := db.Query(`SELECT c.name, v.name FROM vms v JOIN vcenters c ON c.id = v.vc_id`)
		if err != nil {
			t.Fatal(err)
		}
		for mr.Next() {
			var a, b string
			mr.Scan(&a, &b)
			known[a+"/"+b] = true
		}
		mr.Close()
		for i := 0; i < s.Arias; i++ {
			srv := httptest.NewServer(e.Aria(i))
			asrc := config.Source{Name: fmt.Sprintf("aria-%d", i), Type: config.TypeAria, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
			asrc.Interval.Duration = 5 * time.Minute
			asrc.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
			asrc.Aria = config.AriaOptions{BatchSize: 200, PageSize: 150, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
			ac, err := aria.New(asrc, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := aria.NewCollector(ac)
			col.VCNames = func() []string { return vcs }
			res, err := col.Cycle(ctx, time.Now())
			srv.Close()
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, sm := range res.Samples {
				var vc, vm string
				for _, l := range sm.Labels {
					switch l.Name {
					case "vc":
						vc = l.Value
					case "vm":
						vm = l.Value
					}
				}
				if vm != "" && !seen[vc+"/"+vm] {
					seen[vc+"/"+vm] = true
					if known[vc+"/"+vm] {
						r.Matched["aria_vms_matched"]++
					} else {
						r.Matched["aria_vms_unmatched"]++
					}
				}
			}
		}
	}
	nrows, err := db.Query(`SELECT naa FROM luns`)
	if err != nil {
		t.Fatal(err)
	}
	var naas []string
	for nrows.Next() {
		var n string
		nrows.Scan(&n)
		naas = append(naas, n)
	}
	nrows.Close()
	for _, n := range naas {
		d, err := snap.LUN(ctx, n)
		if err != nil {
			continue
		}
		r.Verdict[d.Delete.Verdict]++
	}
	// Lookups a person or a link makes, every spelling of the same id.
	for i, n := range naas {
		if i%10 != 0 {
			continue
		}
		h := strings.TrimPrefix(n, "naa.")
		if strings.HasPrefix(n, "eui.") {
			h = strings.TrimPrefix(n, "eui.")
		}
		for style, id := range map[string]string{"exact": n, "upper": strings.ToUpper(n), "bare": h, "bareU": strings.ToUpper(h), "0x": "0x" + h, "NAA.": "NAA." + strings.ToUpper(h)} {
			if _, err := snap.LUN(ctx, id); err == nil {
				r.Matched["lookup_lun_"+style]++
			}
		}
	}
	hr, err := db.Query(`SELECT h.name, b.wwpn FROM hosts h JOIN hbas b ON b.host_id = h.id`)
	if err != nil {
		t.Fatal(err)
	}
	type hw struct{ host, wwpn string }
	var hws []hw
	for hr.Next() {
		var x hw
		hr.Scan(&x.host, &x.wwpn)
		hws = append(hws, x)
	}
	hr.Close()
	for i, x := range hws {
		if i%8 != 0 {
			continue
		}
		bare := strings.ReplaceAll(x.wwpn, ":", "")
		for style, q := range map[string]string{"colon": x.wwpn, "upper": strings.ToUpper(x.wwpn), "bare": bare, "0x": "0x" + bare, "dash": strings.ReplaceAll(x.wwpn, ":", "-")} {
			hits, _ := snap.Search(ctx, q, 10)
			for _, h := range hits {
				if h.Kind == "host" && strings.EqualFold(h.Name, x.host) {
					r.Matched["search_wwpn_"+style]++
					break
				}
			}
		}
		short := strings.SplitN(x.host, ".", 2)[0]
		for style, q := range map[string]string{"short": short, "upper": strings.ToUpper(x.host), "shortU": strings.ToUpper(short)} {
			hits, _ := snap.Search(ctx, q, 10)
			for _, h := range hits {
				if h.Kind == "host" && strings.EqualFold(h.Name, x.host) {
					r.Matched["search_host_"+style]++
					break
				}
			}
		}
	}
	// What each join matched, by source (the Stats already carry them; the
	// UCS vHBAs and the logins live in tables).
	r.Matched["pf_matched"] = st.PFMatched
	r.Matched["pvs_matched"] = st.PVsMatched
	r.Matched["vhbas"] = st.VHBAs
	r.Matched["logins"] = st.Logins
	r.Matched["paths"] = st.Paths
	els := []topology.Element{
		{Kind: "array", Value: ArrayID(0)},
		{Kind: "director", Value: ArrayID(0) + "/1D"},
		{Kind: "arrayport", Value: ArrayID(0) + "/FA-1D:4"},
		{Kind: "array", Value: ArrayID(1)},
		{Kind: "director", Value: ArrayID(1) + "/1D"},
		{Kind: "arrayport", Value: ArrayID(1) + "/FA-1D:4"},
		{Kind: "arrayport", Value: ArrayID(1) + "/FA-2D:5"},
		{Kind: "port", Value: "mds-a01/fc1/40"},
		{Kind: "port", Value: "mds-a01/fc1/1"},
		{Kind: "sds", Value: "pflex-01/sds-01-03"},
		{Kind: "fi", Value: "ucs-01/A"},
		{Kind: "fabric", Value: "A"},
	}
	for i := 0; i < s.Switches; i++ {
		name, _ := e.SwitchName(i)
		els = append(els, topology.Element{Kind: "switch", Value: name})
	}
	if len(e.Hosts) > 0 {
		els = append(els, topology.Element{Kind: "host", Value: e.Hosts[0].VC + "/" + e.Hosts[0].Name})
	}
	for _, el := range els {
		im, err := snap.Impact(ctx, el.Kind, el.Value)
		if err != nil {
			r.Impact[el.Kind+":"+el.Value] = "error " + err.Error()
			continue
		}
		r.Impact[el.Kind+":"+el.Value] = fmt.Sprintf("lanes %d access %d redundancy %d unknown %d byzoning %d", im.Lanes, len(im.LoseAccess), len(im.LoseRedundancy), im.Unknown, im.ByZoning)
	}
	return r
}

// compareRuns reports every line that differs (series: three per metric).
func compareRuns(t *testing.T, normal, spelled *siteRun) {
	t.Helper()
	a, b := normal.lines(), spelled.lines()
	diff := func(x, y []string, what string) {
		in := map[string]bool{}
		for _, l := range y {
			in[l] = true
		}
		shown := map[string]int{}
		n := map[string]int{}
		for _, l := range x {
			if in[l] {
				continue
			}
			k := l
			if strings.HasPrefix(l, "series ") {
				k = l[:strings.IndexByte(l, '{')]
			}
			n[k]++
			if shown[k] < 3 {
				shown[k]++
				t.Errorf("%s: %s", what, l)
			}
		}
		for k, c := range n {
			if c > 3 {
				t.Errorf("%s: ... %d lines of %s", what, c, k)
			}
		}
	}
	diff(a, b, "normal only")
	diff(b, a, "spelled only")
}

var _ = http.StatusOK
var _ = strings.ToUpper

// harvestVM starts VictoriaMetrics and pushes every ONTAP cluster's
// Harvest exporter into it; it returns the URL ("" when there is no binary).
func harvestVM(t *testing.T, e *Estate, port int) string {
	bin := os.Getenv("SANSET_VM_BIN")
	if bin == "" {
		bin = os.Getenv("HOME") + "/.cache/sanset-fullscale/bin/victoria-metrics-v1.158.0"
	}
	if _, err := os.Stat(bin); err != nil {
		return ""
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command(bin, "-storageDataPath="+t.TempDir(), "-httpListenAddr="+addr, "-retentionPeriod=1d", "-search.latencyOffset=0s", "-loggerLevel=ERROR")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	up := false
	for i := 0; i < 100 && !up; i++ {
		if r, err := http.Get("http://" + addr + "/health"); err == nil {
			r.Body.Close()
			up = true
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !up {
		t.Fatal("VictoriaMetrics did not start")
	}
	vm := "http://" + addr
	for i := 0; i < e.Scale.ONTAPClusters; i++ {
		srv := httptest.NewServer(e.Harvest(i))
		r, err := http.Get(srv.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		srv.Close()
		resp, err := http.Post(vm+"/api/v1/import/prometheus", "text/plain", strings.NewReader(string(body)))
		if err != nil || resp.StatusCode/100 != 2 {
			t.Fatalf("push: %v %v", err, resp)
		}
		resp.Body.Close()
	}
	if _, err := http.Post(vm+"/internal/force_flush", "text/plain", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	return vm
}
