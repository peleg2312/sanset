package sim

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/ucs"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
	"net/http/httptest"
)

// sweepAnswers are the answers a person acts on: the removal verdict of
// every LUN, the Reclaim candidates, and "what breaks" for a sample of
// elements.
type sweepAnswers struct {
	Verdict map[string]string // naa -> delete-check verdict
	Reclaim map[string]bool   // kind|name|where -> Safe
	Impact  map[string]sweepImpact
}

type sweepImpact struct {
	Affected int  // VMs that lose access or redundancy
	Lanes    int  // lanes cut or weakened
	Caution  bool // Unknown lanes, CheckFirst or stale note: the answer says "check first"
}

// sweepInputs are the readers' output, per source type, so a source that
// fails under a fault can keep its last good read (as the collectors do).
type sweepInputs struct {
	ex []*kuparashit.Export
	in topology.Inputs
	ok map[string]bool
}

func sweepRead(t *testing.T, e *Estate, last *sweepInputs) *sweepInputs {
	t.Helper()
	s := e.Scale
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := &sweepInputs{ok: map[string]bool{}}
	// The configured sources: one with no inventory is unknown, not absent.
	served := 0
	for i := 0; i < s.Switches; i++ {
		if !e.SwitchServed(i) { // the B twin of a switch that carries both fabrics
			continue
		}
		served++
		name, _ := e.SwitchName(i)
		out.in.MDSExpected = append(out.in.MDSExpected, name)
	}
	for i := 0; i < s.Unispheres; i++ {
		out.in.PowerMaxExpected = append(out.in.PowerMaxExpected, fmt.Sprintf("unisphere-%d", i+1))
	}
	for i := 0; i < s.PowerFlex; i++ {
		out.in.PowerFlexExpected = append(out.in.PowerFlexExpected, fmt.Sprintf("%s-%d", config.TypePowerFlex, i))
	}
	for i := 0; i < s.OCPClusters; i++ {
		out.in.OCPExpected = append(out.in.OCPExpected, fmt.Sprintf("ocp%d", i+1))
	}
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	t.Setenv("SIM_PW", "x")
	parse := func(yaml, url string) (config.Source, error) {
		cfg, err := config.Parse([]byte("sources:\n  - " + yaml + "\n"))
		if err != nil {
			return config.Source{}, err
		}
		src := cfg.Sources[0]
		src.URL = url
		src.Budget.MaxCallsPerSecond = 1000
		return src, nil
	}
	src := func(typ, url string, i int) config.Source {
		c := config.Source{Name: fmt.Sprintf("%s-%d", typ, i), Type: typ, URL: url, Username: "ro", PasswordEnv: "SIM_PW"}
		c.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		return c
	}
	// kuparashit
	func() {
		dir := t.TempDir()
		if err := e.WriteExports(dir); err != nil {
			return
		}
		if ex, err := kuparashit.LoadDir(dir); err == nil {
			out.ex, out.ok["kup"] = ex, true
		}
	}()
	// MDS
	func() {
		invDir := t.TempDir()
		for i := 0; i < s.Switches; i++ {
			if !e.SwitchServed(i) {
				continue
			}
			srv := httptest.NewServer(e.MDS(i))
			defer srv.Close()
			name, fab := e.SwitchName(i)
			resetMDSLogins(t)
			mo := ", mds: {fabric: " + fab + "}"
			if fab == "" { // both fabrics as VSANs: found per VSAN
				mo = ""
			}
			cs, err := parse(fmt.Sprintf("{name: %s, type: mds, url: https://x.example, username: ro, password_file: %s%s}", name, pw, mo), srv.URL)
			if err != nil {
				return
			}
			c, err := mds.New(cs, nil)
			if err != nil {
				return
			}
			col := mds.NewCollector(c, invDir)
			for k := 0; k < 2; k++ {
				if _, err := col.Cycle(ctx, time.Now().Add(time.Duration(k)*5*time.Minute)); err != nil {
					return
				}
			}
		}
		if f, err := mds.LoadDir(invDir); err == nil && len(f) == served {
			out.in.Fabric, out.ok["mds"] = f, true
		}
	}()
	// Unisphere
	func() {
		pmDir := t.TempDir()
		for i := 0; i < s.Unispheres; i++ {
			srv := httptest.NewServer(e.Unisphere(i))
			defer srv.Close()
			cs, err := parse(fmt.Sprintf("{name: unisphere-%d, type: unisphere, url: https://x.example, username: ro, password_file: %s}", i+1, pw), srv.URL)
			if err != nil {
				return
			}
			c, err := unisphere.New(cs, nil)
			if err != nil {
				return
			}
			col := unisphere.NewCollector(c)
			col.Dir = pmDir
			if _, err := col.Cycle(ctx, time.Now()); err != nil {
				return
			}
		}
		if p, err := unisphere.LoadDir(pmDir); err == nil {
			out.in.PowerMax, out.ok["uni"] = p, true
		}
	}()
	// PowerFlex
	func() {
		var all []*powerflex.Inventory
		for i := 0; i < s.PowerFlex; i++ {
			srv := httptest.NewServer(e.PowerFlex(i))
			defer srv.Close()
			c, err := powerflex.New(src(config.TypePowerFlex, srv.URL, i), nil)
			if err != nil {
				return
			}
			inv, err := c.ReadInventory(ctx, time.Now())
			if err != nil {
				return
			}
			all = append(all, inv)
		}
		out.in.PowerFlex, out.ok["pflex"] = all, true
	}()
	// OpenShift
	func() {
		var all []*ocp.Inventory
		for i := 0; i < s.OCPClusters; i++ {
			srv := httptest.NewServer(e.OpenShift(i))
			defer srv.Close()
			c, err := ocp.New(src(config.TypeOCP, srv.URL, i), nil)
			if err != nil {
				return
			}
			inv, err := c.ReadInventory(ctx, time.Now())
			if err != nil {
				return
			}
			inv.Cluster = fmt.Sprintf("ocp%d", i+1)
			all = append(all, inv)
		}
		out.in.OpenShift, out.ok["ocp"] = all, true
	}()
	// UCS Central
	func() {
		srv := httptest.NewServer(e.UCSCentral())
		defer srv.Close()
		cs, err := parse(fmt.Sprintf("{name: central, type: ucs, url: https://central, username: ro, password_file: %s, ucs: {mode: central}}", pw), srv.URL)
		if err != nil {
			return
		}
		c, err := ucs.New(cs, nil)
		if err != nil {
			return
		}
		res, err := ucs.NewCollector(c, t.TempDir()).Cycle(ctx, time.Now())
		if err != nil {
			return
		}
		out.in.UCS, out.ok["ucs"] = res.Changed, true
	}()
	// A source that failed keeps its last good read.
	if last != nil {
		if !out.ok["kup"] {
			out.ex = last.ex
		}
		if !out.ok["mds"] {
			out.in.Fabric = last.in.Fabric
		}
		if !out.ok["uni"] {
			out.in.PowerMax = last.in.PowerMax
		}
		if !out.ok["pflex"] {
			out.in.PowerFlex = last.in.PowerFlex
		}
		if !out.ok["ocp"] {
			out.in.OpenShift = last.in.OpenShift
		}
		if !out.ok["ucs"] {
			out.in.UCS = last.in.UCS
		}
	}
	return out
}

func sweepAnswer(t *testing.T, in *sweepInputs, impacts []topology.Element) (*sweepAnswers, []topology.Element) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, path, in.ex, in.in); err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	col := func(q string) []string {
		rows, err := db.Query(q)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var o []string
		for rows.Next() {
			var a string
			rows.Scan(&a)
			o = append(o, a)
		}
		return o
	}
	a := &sweepAnswers{Verdict: map[string]string{}, Reclaim: map[string]bool{}, Impact: map[string]sweepImpact{}}
	// The answers a person sees come through the API (it adds the unread
	// vCenter, stale inventory and replication holds to the topology's).
	snaps := &api.Snapshots{}
	if err := snaps.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	h := (&api.Server{Snaps: snaps, Sources: []config.Source{
		{Name: "kuparashit", Type: config.TypeKuparashit}, {Name: "mds", Type: config.TypeMDS}, {Name: "uni", Type: config.TypeUnisphere},
		{Name: "pf", Type: config.TypePowerFlex}, {Name: "ocp", Type: config.TypeOCP}, {Name: "ucs", Type: config.TypeUCS},
	}}).Handler()
	get := func(path string, out any) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if out != nil && rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
		}
		return rec.Code
	}
	for _, n := range col(`SELECT naa FROM luns`) {
		var d struct{ Delete struct{ Verdict string } }
		if get("/api/luns/"+n, &d) == http.StatusOK {
			a.Verdict[n] = d.Delete.Verdict
		}
	}
	for off := 0; ; off += 500 {
		var rc struct {
			Rows  []topology.ReclaimItem
			Total int
		}
		if get(fmt.Sprintf("/api/reclaim?limit=500&offset=%d", off), &rc) != http.StatusOK {
			t.Fatal("reclaim page failed")
		}
		for _, it := range rc.Rows {
			a.Reclaim[it.Kind+"|"+it.Name+"|"+it.Where] = it.Safe
		}
		if len(rc.Rows) == 0 || off+len(rc.Rows) >= rc.Total {
			break
		}
	}
	if impacts == nil { // the normal run picks the sample
		hosts := col(`SELECT v.name || '/' || h.name FROM hosts h JOIN vcenters v ON v.id = h.vc_id ORDER BY 1`)
		for i := 0; i < len(hosts); i += 4 {
			impacts = append(impacts, topology.Element{Kind: "host", Value: hosts[i]})
		}
		for _, sw := range col(`SELECT name FROM switches ORDER BY 1`) {
			impacts = append(impacts, topology.Element{Kind: "switch", Value: sw})
		}
		ports := col(`SELECT switch || '/' || port FROM wwpn_hop ORDER BY 1`)
		for i := 0; i < len(ports); i += max(1, len(ports)/14) {
			impacts = append(impacts, topology.Element{Kind: "port", Value: ports[i]})
		}
		for _, ar := range []string{ArrayID(0), ArrayID(1), ArrayID(2)} {
			impacts = append(impacts, topology.Element{Kind: "array", Value: ar},
				topology.Element{Kind: "director", Value: ar + "/1D"},
				topology.Element{Kind: "arrayport", Value: ar + "/FA-1D:4"})
		}
		impacts = append(impacts, topology.Element{Kind: "fabric", Value: "A"}, topology.Element{Kind: "fabric", Value: "B"},
			topology.Element{Kind: "fi", Value: "ucs-01/A"}, topology.Element{Kind: "fi", Value: "ucs-01/B"},
			topology.Element{Kind: "sds", Value: "pflex-01/sds-01-03"})
	}
	for _, el := range impacts {
		im, err := snap.Impact(ctx, el.Kind, el.Value)
		if err != nil {
			continue
		}
		a.Impact[el.Kind+":"+el.Value] = sweepImpact{
			Affected: len(im.LoseAccess) + len(im.LoseRedundancy), Lanes: im.Lanes,
			Caution: im.Unknown > 0 || im.CheckFirst || im.StaleNote != "" || im.PowerFlex != nil && im.PowerFlex.Verdict != "",
		}
	}
	return a, impacts
}

// sweepFaultGroups: every fault mode, grouped by source (at most 12 modes a
// group, all on at once) so the run stays short: most modes change nothing
// in this estate. A group that fails is run again mode by mode, so the
// failure names its mode.
func sweepFaultGroups() [][]string {
	skip := func(m string) bool {
		// Transport hangs wait out their timeouts; the same read paths are
		// covered by net-refused/net-reset/net-503. Slow modes only delay.
		return m == FaultIDSpellings || m == "net-hang" || m == "net-drip" || m == "net-tls-hang" || m == FaultThrottle || strings.Contains(m, "slow")
	}
	byPrefix := map[string][]string{}
	for _, m := range FaultModes {
		if skip(m) {
			continue
		}
		p, _, _ := strings.Cut(m, "-")
		byPrefix[p] = append(byPrefix[p], m)
	}
	var keys []string
	for k := range byPrefix {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var groups [][]string
	for _, k := range keys {
		ms := byPrefix[k]
		sort.Strings(ms)
		for len(ms) > 0 {
			n := min(12, len(ms))
			groups = append(groups, ms[:n])
			ms = ms[n:]
		}
	}
	return groups
}

// TestFaultSweep: under any simulator fault, no answer may get SAFER than
// the normal run's. A LUN in use, a candidate that is not safe, or a switch
// that takes VMs down must never turn into "safe to unmask", "safe" or "no
// VMs affected" because a source answered oddly: data the fault lost must
// give "check first" (or the same answer), never a safer one. LUN and
// Reclaim answers are the API's (they add the unread-vCenter and
// replication holds); impact answers are the topology's. A source that
// fails under a fault keeps its last good read, as the collectors do.
func TestFaultSweep(t *testing.T) {
	if testing.Short() {
		t.Skip("one estate read per fault group")
	}
	e := New(Small, 1)
	normalIn := sweepRead(t, e, nil)
	normal, impacts := sweepAnswer(t, normalIn, nil)
	if len(normal.Verdict) == 0 || len(normal.Impact) == 0 || len(normal.Reclaim) == 0 {
		t.Fatalf("normal run empty: %d verdicts, %d impacts, %d reclaim", len(normal.Verdict), len(normal.Impact), len(normal.Reclaim))
	}
	inUse := 0
	for _, v := range normal.Verdict {
		if v == "in_use" || v == "do_not_delete" {
			inUse++
		}
	}
	t.Logf("normal: %d LUNs (%d in use), %d reclaim items, %d impact answers", len(normal.Verdict), inUse, len(normal.Reclaim), len(normal.Impact))
	run := func(t *testing.T, faults []string) []string {
		fe := New(Small, 1)
		if err := fe.SetFaults(strings.Join(faults, ",")); err != nil {
			t.Fatal(err)
		}
		got, _ := sweepAnswer(t, sweepRead(t, fe, normalIn), impacts)
		return sweepCompare(normal, got)
	}
	for _, g := range sweepFaultGroups() {
		t.Run(g[0]+"..", func(t *testing.T) {
			if bad := run(t, g); len(bad) == 0 {
				return
			}
			for _, m := range g {
				for _, b := range run(t, []string{m}) {
					t.Errorf("fault %s: %s", m, b)
				}
			}
			t.Errorf("group %v failed only together", g)
		})
	}
}

// TestFaultSweepSourceAbsent: a source never read (down on the first build,
// or not configured): the answers it carried must not turn safer. Each
// source in turn is left out of the build.
func TestFaultSweepSourceAbsent(t *testing.T) {
	e := New(Small, 1)
	full := sweepRead(t, e, nil)
	normal, impacts := sweepAnswer(t, full, nil)
	drops := map[string]func(in *sweepInputs){
		"mds":       func(in *sweepInputs) { in.in.Fabric = nil },
		"unisphere": func(in *sweepInputs) { in.in.PowerMax = nil },
		"powerflex": func(in *sweepInputs) { in.in.PowerFlex = nil },
		"openshift": func(in *sweepInputs) { in.in.OpenShift = nil },
		"ucs":       func(in *sweepInputs) { in.in.UCS = nil },
		"one-mds":   func(in *sweepInputs) { in.in.Fabric = in.in.Fabric[1:] },
		"one-unisphere": func(in *sweepInputs) {
			in.in.PowerMax = in.in.PowerMax[1:]
		},
		"one-vcenter-unread": func(in *sweepInputs) {
			ex := *in.ex[0]
			ex.Unread, ex.ESX, ex.VMs, ex.DS = true, nil, nil, nil
			in.ex = append([]*kuparashit.Export{&ex}, in.ex[1:]...)
		},
	}
	names := make([]string, 0, len(drops))
	for n := range drops {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t.Run(n, func(t *testing.T) {
			in := *full
			drops[n](&in)
			got, _ := sweepAnswer(t, &in, impacts)
			for _, b := range sweepCompare(normal, got) {
				t.Error(b)
			}
		})
	}
}

// sweepCompare lists every answer that got safer than the normal one.
func sweepCompare(normal, got *sweepAnswers) (bad []string) {
	n := 0
	for naa, nv := range normal.Verdict {
		fv, ok := got.Verdict[naa]
		if !ok || fv == nv {
			continue
		}
		used := nv == "in_use" || nv == "do_not_delete"
		if fv == "safe_to_unmask" && nv != "safe_to_unmask" || used && (fv == "unmask_first" || fv == "remove_mapping_first") {
			if n++; n <= 5 {
				bad = append(bad, fmt.Sprintf("LUN %s: %s -> %s (%d LUNs in all)", naa, nv, fv, n))
			}
		}
	}
	n = 0
	for k, fs := range got.Reclaim {
		ns, was := normal.Reclaim[k]
		if fs && (!was || !ns) {
			// A new candidate is a LUN the normal run saw as in use.
			if n++; n <= 5 {
				bad = append(bad, fmt.Sprintf("Reclaim %s: safe under the fault, normal run: listed=%v safe=%v", k, was, ns))
			}
		}
	}
	for k, ni := range normal.Impact {
		fi, ok := got.Impact[k]
		if !ok {
			continue
		}
		if ni.Affected > 0 && fi.Affected == 0 && !fi.Caution {
			bad = append(bad, fmt.Sprintf("impact %s: %d VMs affected normally, none under the fault and no caution", k, ni.Affected))
		}
	}
	return bad
}
