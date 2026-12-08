package api

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

// fakeUpgrade is the demo's upgrade agent: a history, and an upload or
// rollback that runs the real step list over about 20 seconds. The state is
// worked out from the clock on each read, so no goroutine runs (the browser
// demo's WebAssembly has one thread).
type fakeUpgrade struct {
	mu   sync.Mutex
	now  func() time.Time
	st   upgradeStatus
	plan []fakeStep
	t0   time.Time
	back bool // the run is a rollback
}

type fakeStep struct {
	name    string
	d       time.Duration // 0: skipped
	running []string      // detail while running, by share of the step done
	done    string
}

var fakeNodes = []string{"node-1", "node-2", "node-3"}

const fakeK3s = "v1.36.7+k3s1"

func newFakeUpgrade(now func() time.Time) *fakeUpgrade {
	t := now().UTC()
	at := func(d time.Duration) string { return t.Add(-d).Format(time.RFC3339) }
	day := 24 * time.Hour
	f := &fakeUpgrade{now: now}
	f.st = upgradeStatus{Installed: "v1.0.0", Previous: "v0.9.0", State: "done", Target: "v1.0.0", By: "admin", Leader: "node-1",
		Started: at(18*day + 24*time.Minute), Finished: at(18*day + 3*time.Minute),
		History: []upgradeRun{
			{From: "v0.8.0", To: "v0.8.1", Result: "done", At: at(97 * day), By: "admin"},
			{From: "v0.8.1", To: "v0.9.0", Result: "rolled_back", At: at(55*day + 2*time.Hour), By: "storage-ops"},
			{From: "v0.8.1", To: "v0.9.0", Result: "done", At: at(53 * day), By: "storage-ops"},
			{From: "v0.9.0", To: "v1.0.0", Result: "done", At: at(18*day + 3*time.Minute), By: "admin"},
		}}
	f.plan = upgradePlan("v0.9.0", "v1.0.0")
	start := t.Add(-18*day - 24*time.Minute)
	for _, p := range f.plan {
		s := upgradeStep{Name: p.name, State: "skipped", Detail: p.done}
		if p.d > 0 {
			s.State, s.Started = "done", start.Format(time.RFC3339)
			start = start.Add(p.d * 60) // the real run took minutes, not seconds
			s.Finished = start.Format(time.RFC3339)
		}
		f.st.Steps = append(f.st.Steps, s)
	}
	for _, n := range fakeNodes {
		f.st.Nodes = append(f.st.Nodes, upgradeNode{Name: n, Agent: "v1.0.0", K3s: fakeK3s, Staged: []string{"v0.9.0", "v1.0.0"}, Seen: t.Format(time.RFC3339)})
	}
	return f
}

// upgradePlan: the agent's steps for from -> to, about 20 seconds in all.
func upgradePlan(from, to string) []fakeStep {
	return []fakeStep{
		{"verify", 2 * time.Second, []string{"Checking the signature and the checksum of every file"}, "Signed by release key 1a2b3c4d; all 214 files match"},
		{"preflight", 3 * time.Second, []string{"Checking nodes, pods, free disk and etcd", "Checking that " + to + " can read the current settings"},
			"3 nodes ready, 14 pods ready, 61 GB free on each node, settings readable by " + to},
		{"stage", 5 * time.Second, []string{"Copying to node-1 and loading its images", "Copying to node-2 and loading its images", "Copying to node-3 and loading its images"},
			"Images of " + to + " loaded on node-1, node-2 and node-3"},
		{"backup", 2 * time.Second, []string{"Saving an etcd snapshot, the Helm values and the settings"}, "etcd snapshot, Helm revision 7 and settings saved on node-1"},
		{"k3s", 0, nil, "Not needed: k3s " + fakeK3s + " is already on every node"},
		{"apply", 6 * time.Second, []string{"Rolling the api pod on node-1", "Rolling the api pod on node-2", "Rolling the api pod on node-3", "Rolling the collector and VictoriaMetrics"},
			"Helm revision 8: pods replaced one at a time, 2 api pods always serving"},
		{"health", 2 * time.Second, []string{"Waiting for every pod to be ready with a " + to + " topology snapshot"}, "All pods on " + to + ", snapshots loaded, /healthz answers"},
	}
}

func rollbackPlan(from, to string) []fakeStep {
	return []fakeStep{
		{"verify", 0, nil, "Not needed: " + to + " was checked when it was installed"},
		{"preflight", 2 * time.Second, []string{"Checking nodes and pods"}, "3 nodes ready; the images of " + to + " are still on every node"},
		{"stage", 0, nil, "Not needed: the images of " + to + " are still on every node"},
		{"backup", 2 * time.Second, []string{"Saving an etcd snapshot, the Helm values and the settings"}, "etcd snapshot and settings saved on node-1"},
		{"k3s", 0, nil, "Not needed: k3s stays " + fakeK3s},
		{"apply", 6 * time.Second, []string{"Rolling the api pod on node-1", "Rolling the api pod on node-2", "Rolling the api pod on node-3"},
			"Helm rollback to the " + to + " revision: pods replaced one at a time"},
		{"health", 2 * time.Second, []string{"Waiting for every pod to be ready on " + to}, "All pods on " + to + ", /healthz answers"},
	}
}

type fakeErr struct {
	code int
	err  error
}

var semverRe = regexp.MustCompile(`v?(\d+)\.(\d+)\.(\d+)`)

func parseVer(v string) (out [3]int, ok bool) {
	m := semverRe.FindStringSubmatch(v)
	if m == nil {
		return out, false
	}
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

func cmpVer(a, b string) int {
	x, _ := parseVer(a)
	y, _ := parseVer(b)
	for i := range x {
		if x[i] != y[i] {
			if x[i] < y[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// upload starts an upgrade to the version in the file name, or the next minor.
func (f *fakeUpgrade) upload(name, by string) *fakeErr {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.advance()
	if f.st.State == "running" {
		return &fakeErr{http.StatusConflict, errors.New("an upgrade is already running")}
	}
	cur := f.st.Installed
	target := ""
	if v, ok := parseVer(name); ok {
		target = fmt.Sprintf("v%d.%d.%d", v[0], v[1], v[2])
	} else {
		v, _ := parseVer(cur)
		target = fmt.Sprintf("v%d.%d.0", v[0], v[1]+1)
	}
	if cmpVer(target, cur) < 0 {
		return &fakeErr{http.StatusBadRequest, fmt.Errorf("%s is older than the installed %s; use Roll back instead", target, cur)}
	}
	f.start(target, by, upgradePlan(cur, target), false)
	return nil
}

func (f *fakeUpgrade) rollback(by string) *fakeErr {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.advance()
	if f.st.State == "running" {
		return &fakeErr{http.StatusConflict, errors.New("an upgrade is running; wait for it to end")}
	}
	if f.st.Previous == "" {
		return &fakeErr{http.StatusBadRequest, errors.New("there is no previous version to go back to")}
	}
	f.start(f.st.Previous, by, rollbackPlan(f.st.Installed, f.st.Previous), true)
	return nil
}

func (f *fakeUpgrade) start(target, by string, plan []fakeStep, back bool) {
	f.t0, f.plan, f.back = f.now(), plan, back
	f.st.State, f.st.Target, f.st.By, f.st.Error = "running", target, by, ""
	f.st.Started, f.st.Finished = f.t0.UTC().Format(time.RFC3339), ""
	f.st.Steps = make([]upgradeStep, len(plan))
	for i, p := range plan {
		f.st.Steps[i] = upgradeStep{Name: p.name, State: "pending"}
	}
	f.advance()
}

func (f *fakeUpgrade) status() upgradeStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.advance()
	st := f.st
	st.Steps = append([]upgradeStep(nil), f.st.Steps...)
	st.History = append([]upgradeRun(nil), f.st.History...)
	st.Nodes = make([]upgradeNode, len(f.st.Nodes))
	now := f.now().UTC().Format(time.RFC3339)
	for i, n := range f.st.Nodes {
		n.Staged = append([]string(nil), n.Staged...)
		n.Seen = now
		st.Nodes[i] = n
	}
	return st
}

// advance moves the running steps on to where the clock says they are.
func (f *fakeUpgrade) advance() {
	if f.st.State != "running" {
		return
	}
	el := f.now().Sub(f.t0)
	ts := func(d time.Duration) string { return f.t0.Add(d).UTC().Format(time.RFC3339) }
	var at time.Duration
	for i, p := range f.plan {
		s := &f.st.Steps[i]
		begin := at
		at += p.d
		switch {
		case el < begin || (el == begin && p.d > 0):
			s.State, s.Detail, s.Started, s.Finished = "pending", "", "", ""
		case p.d == 0:
			s.State, s.Detail = "skipped", p.done
		case el >= at:
			s.State, s.Detail, s.Started, s.Finished = "done", p.done, ts(begin), ts(at)
		default:
			k := min(int(float64(len(p.running))*float64(el-begin)/float64(p.d)), len(p.running)-1)
			s.State, s.Detail, s.Started, s.Finished = "running", p.running[k], ts(begin), ""
		}
		f.nodesFor(p.name, s.State, el-begin, p.d)
	}
	if el < at {
		return
	}
	from := f.st.Installed
	f.st.Previous, f.st.Installed = from, f.st.Target
	f.st.State, f.st.Finished = "done", ts(at)
	result := "done"
	if f.back {
		f.st.State, result = "rolled_back", "rolled_back"
	}
	for i := range f.st.Nodes {
		f.st.Nodes[i].Agent = f.st.Installed
	}
	f.st.History = append(f.st.History, upgradeRun{From: from, To: f.st.Target, Result: result, At: f.st.Finished, By: f.st.By})
	if n := len(f.st.History); n > 30 {
		f.st.History = f.st.History[n-30:]
	}
}

// nodesFor: the agents update themselves after verify; each node holds the
// new version once its share of stage is done (the last 2 versions kept).
func (f *fakeUpgrade) nodesFor(step, state string, into, d time.Duration) {
	if f.back {
		return
	}
	switch {
	case step == "verify" && state == "done":
		for i := range f.st.Nodes {
			f.st.Nodes[i].Agent = f.st.Target
		}
	case step == "stage" && (state == "running" || state == "done"):
		for i := range f.st.Nodes {
			if state == "running" && into < d*time.Duration(i+1)/time.Duration(len(f.st.Nodes)) {
				continue
			}
			n := &f.st.Nodes[i]
			if !slices.Contains(n.Staged, f.st.Target) {
				n.Staged = append(n.Staged, f.st.Target)
				if len(n.Staged) > 2 {
					n.Staged = n.Staged[len(n.Staged)-2:]
				}
			}
		}
	}
}
