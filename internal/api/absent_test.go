package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// Whole kinds of source absent (Gilad: "no sources, no PowerFlex, no
// OpenShift and so on"). Each case builds the demo estate without some kinds
// (no inventory in the topology, no source in the config, no series in the
// metrics store) and asks every page's first answer, Ask, the diagnosis, the
// impact and change checks, the device page and the delete checks. Nothing
// may fail, and nothing may call a kind the site does not have healthy, or a
// LUN safe because the source that would prove use is missing.

// absentKinds are the demo's source kinds, as config types (netapp: Harvest).
var absentKinds = []string{"kuparashit", "aria", "unisphere", "powerflex", "netapp", "mds", "ucs", "openshift"}

// absentFamily: the metric names each kind writes.
var absentFamily = map[string]*regexp.Regexp{
	"aria":      regexp.MustCompile(`\bsanset_vm_`),
	"unisphere": regexp.MustCompile(`\bsanset_powermax_`),
	"powerflex": regexp.MustCompile(`\bsanset_powerflex_`),
	"mds":       regexp.MustCompile(`\bsanset_mds_`),
	"ucs":       regexp.MustCompile(`\bsanset_ucs_`),
	"openshift": regexp.MustCompile(`\bsanset_(ocp|pvc)_`),
	"netapp":    regexp.MustCompile(`(^|[^a-z_])(lun|volume|aggr|fcp|snapmirror|namespace|nvme|lif|node|svm|qtree|disk|shelf|nic|iscsi|nvmf|ems)_[a-z_]+`),
}

// baseline kinds (sanset_baseline_*{kind=}) per source kind.
var absentBaseKind = map[string][]string{"aria": {"vm"}, "unisphere": {"sg", "fe", "srp"}, "powerflex": {"pflex"}, "netapp": {"ontap", "aggr"}}

type absentCase struct {
	name string
	keep []string // kinds present
}

func without(drop ...string) []string {
	return slices.DeleteFunc(slices.Clone(absentKinds), func(k string) bool { return slices.Contains(drop, k) })
}

var absentCases = []absentCase{
	{"none", nil},
	{"no-powerflex", without("powerflex")},
	{"no-openshift", without("openshift")},
	{"no-netapp", without("netapp")},
	{"no-mds", without("mds")},
	{"no-ucs", without("ucs")},
	{"no-aria", without("aria")},
	{"no-unisphere", without("unisphere")},
	{"no-kuparashit", without("kuparashit")},
	{"no-fabric", without("mds", "ucs")},
	{"kuparashit-unisphere", []string{"kuparashit", "unisphere"}},
	{"aria-only", []string{"aria"}},
	{"powermax-only", []string{"unisphere"}},
}

// absentMetrics answers like the demo's VictoriaMetrics, without the series of absent kinds.
type absentMetrics struct {
	m    *demo.Metrics
	drop []string
}

func (a *absentMetrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.FormValue("query")
	for _, k := range a.drop {
		if re := absentFamily[k]; re != nil && re.MatchString(q) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
			return
		}
	}
	rec := httptest.NewRecorder()
	a.m.ServeHTTP(rec, r)
	var body struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
		return
	}
	res := body.Data.Result[:0]
	for _, x := range body.Data.Result {
		gone := false
		for _, k := range a.drop {
			if x.Metric["source"] == k || slices.Contains(absentBaseKind[k], x.Metric["kind"]) {
				gone = true
			}
		}
		if !gone {
			res = append(res, x)
		}
	}
	body.Data.Result = res
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

// absentEstate is one built case: its API handler and what it holds.
type absentEstate struct {
	h    http.Handler
	srv  *Server
	keep map[string]bool
}

// absentBase is small; in -short runs (CI, under -race) smaller still.
var absentBase = sync.OnceValue(func() *demo.Estate {
	if testing.Short() {
		return demo.Build(demo.Scale{VCenters: 2, Hosts: 16, VMs: 120})
	}
	return demo.Build(demo.Scale{VCenters: 2, Hosts: 60, VMs: 600})
})

func newAbsent(t *testing.T, c absentCase) *absentEstate {
	t.Helper()
	keep := map[string]bool{}
	for _, k := range c.keep {
		keep[k] = true
	}
	e := absentBase()
	in := e.Inputs
	ex := e.Exports
	if !keep["kuparashit"] {
		ex = nil
	}
	if !keep["mds"] {
		in.Fabric = nil
		in.Configs = nil
	}
	if !keep["ucs"] {
		in.UCS = nil
	}
	if !keep["powerflex"] {
		in.PowerFlex = nil
	}
	if !keep["openshift"] {
		in.OpenShift, in.OCPExpected = nil, nil
	}
	if !keep["unisphere"] {
		in.PowerMax = nil
	}
	if !keep["netapp"] {
		in.ONTAP = nil
		in.EMS = nil
	}
	if absentNoSites[c.name] {
		in.Sites = nil
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, in); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	var srcs []config.Source
	var ds []demo.Source
	add := func(typ, name string) {
		if !keep[typ] {
			return
		}
		s := config.Source{Name: name, Type: typ}
		s.Interval.Duration = 5 * time.Minute
		srcs = append(srcs, s)
		ds = append(ds, demo.Source{Type: typ, Name: name})
	}
	add("kuparashit", "kuparashit")
	add("aria", "aria-01")
	add("unisphere", "unis01")
	for _, sw := range e.MDS {
		add("mds", sw)
	}
	add("ucs", "ucs-central")
	for _, n := range demo.PFSystems {
		add("powerflex", n)
	}
	for _, n := range demo.OCPClusters {
		add("openshift", n)
	}
	var drop []string
	for _, k := range absentKinds {
		if !keep[k] {
			drop = append(drop, k)
		}
	}
	dm := &demo.Metrics{E: e, Sources: ds}
	vm := httptest.NewServer(&absentMetrics{m: dm, drop: drop})
	t.Cleanup(vm.Close)
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	t.Cleanup(col.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, CollectorURL: col.URL, Sources: SourceList(srcs)}
	return &absentEstate{h: srv.Handler(), srv: srv, keep: keep}
}

func (a *absentEstate) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, rd)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { a.h.ServeHTTP(w, r); close(done) }()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		t.Fatalf("%s %s: no answer in 90 s", method, path)
	}
	return w.Code, w.Body.Bytes()
}

// absentShort are the cases -short runs (CI runs the suite under -race): the
// whole-kind gaps that broke things; the full list runs without -short.
var absentShort = []string{"none", "no-aria", "no-mds", "no-kuparashit", "aria-only", "powermax-only"}

func TestAbsentSources(t *testing.T) {
	for _, c := range absentCases {
		if testing.Short() && !slices.Contains(absentShort, c.name) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			a := newAbsent(t, c)
			checkAbsent(t, a)
		})
	}
}

// absentAllowed: answers that may be 4xx/503 for a site without some kinds.
func absentOK(code int) bool { return code < 500 }

func checkAbsent(t *testing.T, a *absentEstate) {
	k := a.keep
	want := Present{VMware: k["kuparashit"], Aria: k["aria"], PowerMax: k["unisphere"], PowerFlex: k["powerflex"],
		NetApp: k["netapp"], MDS: k["mds"], UCS: k["ucs"], OpenShift: k["openshift"]}

	// The UI's one switch: which kinds the site has.
	var sum struct{ Present Present }
	code, body := a.do(t, "GET", "/api/summary", nil)
	if code != 200 {
		t.Fatalf("summary: %d %s", code, body)
	}
	json.Unmarshal(body, &sum)
	if sum.Present != want {
		t.Errorf("Present = %+v, want %+v", sum.Present, want)
	}

	// Headline counts: unread kinds say so, read ones equal their lists (counts_test.go).
	checkAbsentCounts(t, a)

	// Every page's first answer (the warm list) and the other reads the pages make.
	paths := slices.Clone(warmPaths)
	paths = append(paths, "/api/ai", "/api/brief?hours=12", "/api/capacity/owners", "/api/capacity/groups",
		"/api/pflexstats", "/api/ontapstats", "/api/ontap/volumes", "/api/flows/luns", "/api/settings", "/api/version",
		"/api/impact?kind=fabric&name=A", "/api/report?format=md", "/api/health/scores/powermax/x")
	// One VM, host, LUN and switch of what is there.
	var vms struct{ Rows []topology.VMRow }
	if code, b := a.do(t, "GET", "/api/vms?limit=1", nil); code == 200 {
		json.Unmarshal(b, &vms)
	}
	if len(vms.Rows) > 0 {
		v := vms.Rows[0]
		p := "/api/vms/" + url.PathEscape(v.VC) + "/" + url.PathEscape(v.Name)
		paths = append(paths, p, p+"/latency?range=6h", p+"/hops", p+"/diagnosis")
	}
	var luns struct{ Rows []topology.LUNRow }
	if code, b := a.do(t, "GET", "/api/luns?limit=60", nil); code == 200 {
		json.Unmarshal(b, &luns)
	}
	for i, l := range luns.Rows {
		if i >= 3 {
			break
		}
		paths = append(paths, "/api/luns/"+l.NAA, "/api/luns/"+l.NAA+"/health", "/api/luns/"+l.NAA+"/device-latency")
	}
	t.Logf("%d paths, %d VMs, %d LUNs", len(paths), len(vms.Rows), len(luns.Rows))
	for _, p := range paths {
		code, b := a.do(t, "GET", p, nil)
		if !absentOK(code) {
			t.Errorf("GET %s: %d %.300s", p, code, b)
		}
	}

	if len(vms.Rows) > 0 {
		v := vms.Rows[0]
		_, b := a.do(t, "GET", "/api/vms/"+url.PathEscape(v.VC)+"/"+url.PathEscape(v.Name)+"/diagnosis", nil)
		var d struct{ Verdict Verdict }
		json.Unmarshal(b, &d)
		t.Logf("diagnosis %s: %+v", v.Name, d.Verdict)
		// The demo's first VM lives on PowerMax: without it (or without switches) the SAN is not cleared.
		if !want.PowerMax && strings.Contains(d.Verdict.Title, "not on the SAN") {
			t.Errorf("diagnosis clears the SAN with no array read: %+v", d.Verdict)
		}
		if !want.MDS && strings.Contains(d.Verdict.Detail, "every port on its paths") {
			t.Errorf("diagnosis clears switch ports with no switch read: %+v", d.Verdict)
		}
	}
	// Ask: built-in answers to every example and the usual questions.
	for _, q := range append(slices.Clone(askExamples), "What is off normal right now?", "Is the fabric OK?", "What can I reclaim?") {
		code, b := a.do(t, "POST", "/api/ai/ask", map[string]any{"Question": q})
		t.Logf("ask %q: %.400s", q, b)
		if !absentOK(code) {
			t.Errorf("ask %q: %d %.300s", q, code, b)
		}
	}
	var ai struct{ Examples []string }
	_, b := a.do(t, "GET", "/api/ai", nil)
	json.Unmarshal(b, &ai)
	if !want.Any() && len(ai.Examples) > 0 {
		t.Errorf("no source at all, Ask offers %v", ai.Examples)
	}
	if !(want.VMware && want.Aria) && slices.Contains(ai.Examples, "Why is ora-prod-db71 slow?") {
		t.Errorf("no VM latency, Ask offers a slow-VM example")
	}

	// Change plan check: a host and a switch.
	for _, txt := range []string{"reboot fabric A switches", "patch esx host " + firstHost(t, a)} {
		if code, b := a.do(t, "POST", "/api/plan/check", map[string]any{"Text": txt}); !absentOK(code) {
			t.Errorf("plan %q: %d %.300s", txt, code, b)
		}
	}

	// The morning brief never sends null lists (the UI slices them).
	var brief map[string]any
	_, b = a.do(t, "GET", "/api/brief?hours=12", nil)
	json.Unmarshal(b, &brief)
	for _, f := range []string{"Broke", "Changes", "Runway", "Checks", "Stale", "Todo"} {
		if v, ok := brief[f]; !ok || v == nil {
			t.Errorf("brief %s is null", f)
		}
	}
	if nr, _ := brief["NoRunway"].(bool); nr != !want.Storage() {
		t.Errorf("brief NoRunway %v with storage %v", nr, want.Storage())
	}

	// The daily report has no section or count for a kind the site does not have.
	var rep Report
	code, b = a.do(t, "GET", "/api/report", nil)
	if code != 200 {
		t.Fatalf("report: %d %s", code, b)
	}
	json.Unmarshal(b, &rep)
	for _, sec := range rep.Sections {
		for _, c := range sec.Counts {
			for _, n := range reportNeeds {
				if strings.HasPrefix(c.Label, n.prefix) && !n.ok(want) {
					t.Errorf("report %s: %q for a kind the site does not have", sec.ID, c.Label)
				}
			}
		}
		if ok := sectionNeeds[sec.ID]; ok != nil && !ok(want) {
			t.Errorf("report has section %s", sec.ID)
		}
		for _, tb := range sec.Tables {
			if !want.VMware && slices.Contains(tb.Cols, "VMs on it") {
				t.Errorf("report %s: VMs column without a vCenter", tb.Title)
			}
		}
	}

	// No LUN is safe to remove on the word of a source that is not there.
	if !want.VMware {
		for i, l := range luns.Rows {
			if i >= 50 || testing.Short() && i >= 10 {
				break
			}
			var d topology.LUNDetail
			if code, b := a.do(t, "GET", "/api/luns/"+l.NAA, nil); code == 200 {
				json.Unmarshal(b, &d)
				if d.Delete.Verdict == "safe_to_unmask" {
					t.Errorf("LUN %s safe to remove with no vCenter read: %+v", l.NAA, d.Delete)
				}
				if slices.ContainsFunc(d.Delete.Checked, func(s string) bool { return strings.Contains(s, "kuparashit") }) {
					t.Errorf("LUN %s: checked %v with no vCenter", l.NAA, d.Delete.Checked)
				}
			}
		}
	}
	// Replication page: "all in sync" only where replication is read.
	var repl struct {
		SRDF, SnapMirror struct{ Total int }
	}
	if code, b := a.do(t, "GET", "/api/replication?offset=0&limit=100", nil); code == 200 {
		json.Unmarshal(b, &repl)
		if !want.PowerMax && repl.SRDF.Total > 0 || !want.NetApp && repl.SnapMirror.Total > 0 {
			t.Errorf("replication counts for an absent kind: %+v", repl)
		}
	}
	// Warm pass: completes, no 5xx (warmPath logs them).
	a.srv.inner = a.h
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a.srv.warmOnce(ctx)
	if ctx.Err() != nil {
		t.Error("warm pass did not finish in 2 min")
	}
}

func firstHost(t *testing.T, a *absentEstate) string {
	var hs struct{ Rows []struct{ Name string } }
	if code, b := a.do(t, "GET", "/api/hosts?limit=1", nil); code == 200 {
		json.Unmarshal(b, &hs)
	}
	if len(hs.Rows) == 0 {
		return "esx01"
	}
	return hs.Rows[0].Name
}
