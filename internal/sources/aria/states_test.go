package aria

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Resource states, VMs without numbers and stat keys the site's Aria
// answers differently from our fake (docs/simulation.md: aria-not-existing,
// aria-powered-off, aria-unknown-key).

func TestResourceGone(t *testing.T) {
	tests := []struct {
		name   string
		states string
		gone   bool
	}{
		{"no states (older answers)", ``, false},
		{"started", `[{"resourceState":"STARTED","resourceStatus":"DATA_RECEIVING"}]`, false},
		{"not existing", `[{"resourceState":"NOT_EXISTING","resourceStatus":"NO_DATA_RECEIVING"}]`, true},
		{"lower case, spaces", `[{"resourceState":" not_existing "}]`, true},
		{"status says it", `[{"resourceState":"STOPPED","resourceStatus":"NOT_EXISTING"}]`, true},
		{"moved: gone under one adapter, live under another", `[{"resourceState":"NOT_EXISTING"},{"resourceState":"STARTED"}]`, false},
		{"gone under both", `[{"resourceState":"NOT_EXISTING"},{"resourceState":"NOT_EXISTING"}]`, true},
		{"stopped adapter is not deleted", `[{"resourceState":"STOPPED","resourceStatus":"NO_DATA_RECEIVING"}]`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"identifier":"vm-1","resourceKey":{"name":"a"}`
			if tc.states != "" {
				raw += `,"resourceStatusStates":` + tc.states
			}
			var lr listResource
			if err := json.Unmarshal([]byte(raw+"}"), &lr); err != nil {
				t.Fatal(err)
			}
			if got := lr.resource().Gone; got != tc.gone {
				t.Errorf("gone %v, want %v", got, tc.gone)
			}
		})
	}
}

// siteAria lists vms (name -> resourceState) and answers stats for each asked
// VM not in silent, for each asked key in keys (all keys when keys is nil).
type siteAria struct {
	mu     sync.Mutex
	vms    []string
	states map[string]string
	silent map[string]bool
	keys   map[string]bool
	asked  []string // every resource id asked for stats
	calls  int
}

func (s *siteAria) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.URL.Path {
		case pathAcquire:
			w.Write([]byte(`{"token":"t0k"}`))
		case pathRelease:
		case pathList:
			if r.URL.Query().Get("resourceKind") == AdapterKind || r.URL.Query().Get("page") != "0" {
				w.Write([]byte(`{"pageInfo":{"totalCount":0},"resourceList":[]}`))
				return
			}
			var items []string
			for _, id := range s.vms {
				st := s.states[id]
				if st == "" {
					st = "STARTED"
				}
				items = append(items, fmt.Sprintf(`{"identifier":%q,"resourceKey":{"name":%q},"resourceStatusStates":[{"resourceState":%q}]}`, id, id, st))
			}
			fmt.Fprintf(w, `{"pageInfo":{"totalCount":%d},"resourceList":[%s]}`, len(items), strings.Join(items, ","))
		case pathQuery:
			s.calls++
			var q statsQuery
			json.NewDecoder(r.Body).Decode(&q)
			s.asked = append(s.asked, q.ResourceID...)
			var vals []string
			for _, id := range q.ResourceID {
				if s.silent[id] {
					continue
				}
				var stats []string
				for _, k := range q.StatKey {
					if s.keys != nil && !s.keys[k] {
						continue
					}
					stats = append(stats, fmt.Sprintf(`{"timestamps":[%d],"statKey":{"key":%q},"data":[1]}`, q.End-60000, k))
				}
				vals = append(vals, fmt.Sprintf(`{"resourceId":%q,"stat-list":{"stat":[%s]}}`, id, strings.Join(stats, ",")))
			}
			w.Write([]byte(`{"values":[` + strings.Join(vals, ",") + `]}`))
		}
	}))
}

func stateValue(r Result, name string, label ...string) (float64, bool) {
	for _, s := range r.State {
		if s.Name != name {
			continue
		}
		ok := true
		for i := 0; i+1 < len(label); i += 2 {
			if !hasLabel(s.Labels, label[i], label[i+1]) {
				ok = false
			}
		}
		if ok {
			return s.Value, true
		}
	}
	return 0, false
}

func hasLabel(ls []metrics.Label, k, v string) bool {
	for _, l := range ls {
		if l.Name == k && l.Value == v {
			return true
		}
	}
	return false
}

// Aria keeps VMs deleted in vCenter listed as NOT_EXISTING for days. They
// have no numbers: they were asked every cycle, counted missing, and
// re-fetched every cycle. Now they are left out of the cycle and counted.
func TestCollectorNotExisting(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	s := &siteAria{vms: []string{"vm-1", "vm-2", "vm-del"}, states: map[string]string{"vm-del": "NOT_EXISTING"}, silent: map[string]bool{"vm-del": true}}
	srv := s.server(t)
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.BatchSize = 10
	col := NewCollector(mustNew(t, src))
	r, err := cycleCommit(col, time.UnixMilli(1765087560000))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range s.asked {
		if id == "vm-del" {
			t.Errorf("the NOT_EXISTING VM was asked for stats (%d calls)", s.calls)
		}
	}
	if s.calls != 1 {
		t.Errorf("%d stats calls, want 1 (no re-fetch for a deleted VM)", s.calls)
	}
	if v, _ := stateValue(r, "sanset_pull_missing_objects"); v != 0 {
		t.Errorf("missing %v, want 0", v)
	}
	if v, _ := stateValue(r, "sanset_aria_resources"); v != 2 {
		t.Errorf("resources %v, want 2", v)
	}
	if v, ok := stateValue(r, "sanset_aria_resources_not_existing"); !ok || v != 1 {
		t.Errorf("not existing %v (%v), want 1", v, ok)
	}
	// A partial list that now says vm-2 is NOT_EXISTING drops it.
	col.res = append(col.res, Resource{ID: "vm-x"})
	merged, _ := liveOnly(mergeResources(col.res, []Resource{{ID: "vm-2", Gone: true}}))
	if len(merged) != 2 || merged[0].ID != "vm-1" || merged[1].ID != "vm-x" {
		t.Errorf("merged %v", merged)
	}
}

// A powered-off VM (or a template, or a VM of a stopped adapter) answers
// nothing every cycle. It is re-fetched once (no-gap rule 4), but not again
// every cycle: that was a second query per such VM, every 5 minutes.
func TestCollectorEmptyVMNotRefetchedEveryCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	s := &siteAria{vms: []string{"vm-1", "vm-off"}, silent: map[string]bool{"vm-off": true}}
	srv := s.server(t)
	defer srv.Close()
	src := testSource(srv.URL)
	src.Aria.BatchSize = 10
	col := NewCollector(mustNew(t, src))
	now := time.UnixMilli(1765087560000)
	var calls []int
	for i := range 3 {
		s.calls = 0
		r, err := cycleCommit(col, now.Add(time.Duration(i)*5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := stateValue(r, "sanset_pull_missing_objects"); v != 1 {
			t.Errorf("cycle %d: missing %v, want 1 (still counted)", i, v)
		}
		calls = append(calls, s.calls)
	}
	if fmt.Sprint(calls) != "[2 1 1]" {
		t.Errorf("stats calls per cycle %v, want [2 1 1]", calls)
	}
	// It powers on: its numbers come in its batch; a later miss is re-fetched again.
	delete(s.silent, "vm-off")
	cycleCommit(col, now.Add(15*time.Minute))
	s.silent["vm-off"] = true
	s.calls = 0
	cycleCommit(col, now.Add(20*time.Minute))
	if s.calls != 2 {
		t.Errorf("a VM that had numbers last cycle: %d calls, want 2 (re-fetched once)", s.calls)
	}
}

// A stat key this Aria does not collect (a version without it, another
// name) gave no values for any VM, and nothing said so: the probe had a
// count in a note, the collector nothing. Now: a problem once, a gauge.
func TestCollectorEmptyStatKey(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	keys := map[string]bool{}
	for _, k := range testSource("").Aria.StatKeys {
		keys[k] = k != "virtualDisk|vDiskOIO"
	}
	s := &siteAria{vms: []string{"vm-1", "vm-2"}, keys: keys}
	srv := s.server(t)
	defer srv.Close()
	src := testSource(srv.URL)
	col := NewCollector(mustNew(t, src))
	now := time.UnixMilli(1765087560000)
	r, err := cycleCommit(col, now)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := stateValue(r, "sanset_aria_stat_key_samples", "key", "virtualDisk|vDiskOIO"); !ok || v != 0 {
		t.Errorf("vDiskOIO samples %v (%v), want a 0 gauge", v, ok)
	}
	if v, _ := stateValue(r, "sanset_aria_stat_key_samples", "key", "cpu|readyPct"); v != 2 {
		t.Errorf("readyPct samples %v, want 2", v)
	}
	if !col.emptyKeys["virtualDisk|vDiskOIO"] || len(col.emptyKeys) != 1 {
		t.Errorf("empty keys %v", col.emptyKeys)
	}
	// The probe says it in a plain line.
	rep := mustNew(t, src).Probe(context.Background(), now)
	found := false
	for _, ch := range rep.Checks {
		if strings.Contains(ch.Detail, `stat key virtualDisk|vDiskOIO: no samples on this Aria (may not exist on this version)`) {
			found = true
		}
	}
	if !found {
		t.Errorf("probe checks %+v", rep.Checks)
	}
	// The key comes back: forgotten, reported again if it goes again.
	keys["virtualDisk|vDiskOIO"] = true
	cycleCommit(col, now.Add(5*time.Minute))
	if len(col.emptyKeys) != 0 {
		t.Errorf("empty keys %v after the key came back", col.emptyKeys)
	}
}

// An AD user without auth_source is refused like a wrong password; the
// error says what to set.
func TestLoginDirectoryUserHint(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		if b["authSource"] != "CORP-AD" {
			http.Error(w, `{"message":"Invalid username or password"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"token":"t0k"}`))
	}))
	defer srv.Close()
	for _, tc := range []struct {
		user, authSource string
		hint, ok         bool
	}{
		{`svc-sanset@corp.local`, "", true, false},
		{`CORP\svc-sanset`, "", true, false},
		{`svc-sanset`, "", false, false},
		{`svc-sanset`, "CORP-AD", false, true},
	} {
		src := testSource(srv.URL)
		src.Username, src.AuthSource = tc.user, tc.authSource
		src.Budget.Retries = new(int)
		err := mustNew(t, src).Login(context.Background())
		if (err == nil) != tc.ok || (err != nil && strings.Contains(err.Error(), "auth_source") != tc.hint) {
			t.Errorf("%s: %v", tc.user, err)
		}
	}
}

func mustNew(t *testing.T, src config.Source) *Client {
	t.Helper()
	c, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
