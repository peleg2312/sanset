package aria

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// siteAria is a small configurable Aria: n VMs (vm-0..), one adapter, and
// knobs for the round-2 site faults. Counters say what SANset asked.
type siteAria struct {
	srv *httptest.Server
	// acquire answers the sign-in: nil = token "tok" when the password is "pw".
	acquire func(w http.ResponseWriter, body map[string]string)
	// stats answers a query for ids; nil = one point per stat at newest.
	stats func(w http.ResponseWriter, ids []string)
	// vm returns extra fields of VM i (resourceStatusStates).
	vm      func(i int) map[string]any
	adapter map[string]any // extra fields of the adapter

	n                int
	newest           time.Time
	logins, queries  atomic.Int64
	asked            atomic.Pointer[[]string] // every resource id asked, in order
	tokenOK          atomic.Bool              // false: every call but the sign-in gets 401
	reloginRefuses   bool                     // a second sign-in is refused (password changed meanwhile)
	loginsSinceStart atomic.Int64
}

func newSiteAria(t *testing.T, n int, newest time.Time) *siteAria {
	t.Helper()
	a := &siteAria{n: n, newest: newest}
	a.tokenOK.Store(true)
	empty := []string{}
	a.asked.Store(&empty)
	a.srv = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *siteAria) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == pathAcquire:
		a.logins.Add(1)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if a.acquire != nil {
			a.acquire(w, body)
			return
		}
		if body["password"] != "pw" || (a.reloginRefuses && a.loginsSinceStart.Add(1) > 1) {
			http.Error(w, `{"message":"Invalid username or password"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"token":"tok"}`))
	case r.URL.Path == pathRelease:
	case !a.tokenOK.Load():
		http.Error(w, `{"message":"token expired"}`, http.StatusUnauthorized)
	case r.URL.Path == pathList:
		var list []any
		if r.URL.Query().Get("resourceKind") == AdapterKind {
			ad := map[string]any{"identifier": "ad-1", "resourceKey": map[string]any{"name": "vCenter Adapter - vc01",
				"resourceIdentifiers": []any{
					map[string]any{"identifierType": map[string]any{"name": "VCURL"}, "value": "https://vc01.corp.local/sdk"},
					map[string]any{"identifierType": map[string]any{"name": "VMEntityVCID"}, "value": "vcid-1"}}}}
			for k, v := range a.adapter {
				ad[k] = v
			}
			list = append(list, ad)
		} else if r.URL.Query().Get("page") == "0" {
			for i := range a.n {
				vm := map[string]any{"identifier": fmt.Sprintf("vm-%d", i), "resourceKey": map[string]any{"name": fmt.Sprintf("app%02d", i),
					"resourceIdentifiers": []any{map[string]any{"identifierType": map[string]any{"name": "VMEntityVCID"}, "value": "vcid-1"}}}}
				if a.vm != nil {
					for k, v := range a.vm(i) {
						vm[k] = v
					}
				}
				list = append(list, vm)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pageInfo": map[string]any{"totalCount": len(list)}, "resourceList": list})
	case r.URL.Path == pathQuery:
		a.queries.Add(1)
		var q statsQuery
		_ = json.NewDecoder(r.Body).Decode(&q)
		for {
			old := a.asked.Load()
			nw := append(append([]string{}, *old...), q.ResourceID...)
			if a.asked.CompareAndSwap(old, &nw) {
				break
			}
		}
		if a.stats != nil {
			a.stats(w, q.ResourceID)
			return
		}
		var values []any
		for _, id := range q.ResourceID {
			values = append(values, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": []any{
				map[string]any{"statKey": map[string]any{"key": "virtualDisk|totalReadLatency_average"},
					"timestamps": []int64{a.newest.UnixMilli()}, "data": []float64{1.5}}}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"values": values})
	default:
		http.Error(w, "unexpected", http.StatusTeapot)
	}
}

func siteSource(url, user string) config.Source {
	s := testSource(url)
	s.Username = user
	s.Aria.PageSize = 100
	return s
}

// A wrong password is tried once, not every cycle: AD locks the account
// after a few failed sign-ins. Two Aria instances signing in with the same
// directory account share the hold. A changed password is tried at once.
func TestLoginRefusedIsNotRepeated(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "wrong")
	now := time.Now().Truncate(5 * time.Minute)
	a1, a2 := newSiteAria(t, 2, now), newSiteAria(t, 2, now)
	user := "svc-sanset-" + t.Name()
	var cols []*Collector
	for i, a := range []*siteAria{a1, a2} {
		src := siteSource(a.srv.URL, user)
		src.Name = fmt.Sprintf("aria-%d", i)
		src.AuthSource = "corp"
		c, err := New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		cols = append(cols, NewCollector(c))
	}
	var lastErr error
	for cycle := range 6 { // half an hour of cycles on both instances
		for _, col := range cols {
			_, lastErr = col.Cycle(context.Background(), now.Add(time.Duration(cycle)*5*time.Minute))
			if lastErr == nil {
				t.Fatal("a refused sign-in must fail the cycle")
			}
		}
	}
	if got := a1.logins.Load() + a2.logins.Load(); got != 1 {
		t.Errorf("%d sign-in attempts in 12 cycles over two instances, want 1 (AD lockout)", got)
	}
	if !sources.IsLoginHeld(lastErr) || !strings.Contains(lastErr.Error(), "password changes") {
		t.Errorf("held error %v: must say why it does not sign in", lastErr)
	}
	if why := sources.Explain(lastErr); !strings.Contains(why, "lockout") {
		t.Errorf("Sources page reason %q", why)
	}

	t.Setenv("SANSET_TEST_ARIA_PW", "pw") // the Secret was fixed
	if _, err := cols[1].Cycle(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatalf("after the password changed: %v", err)
	}
	if got := a1.logins.Load() + a2.logins.Load(); got != 2 {
		t.Errorf("%d sign-in attempts, want 2 (the new password at once)", got)
	}
}

// A locked account answered with a 500 is not sent again by the client's
// retries, and the reason says "locked".
func TestLoginLockedNotRetried(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	a := newSiteAria(t, 1, time.Now())
	a.acquire = func(w http.ResponseWriter, _ map[string]string) {
		http.Error(w, `{"message":"User account is locked. Contact your administrator."}`, http.StatusInternalServerError)
	}
	src := siteSource(a.srv.URL, "locked-"+t.Name())
	three := 3
	src.Budget.Retries = &three
	c, _ := New(src, nil)
	err := c.Login(context.Background())
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("err %v, want a plain 'locked'", err)
	}
	if err := c.Login(context.Background()); !sources.IsLoginHeld(err) {
		t.Errorf("second sign-in: %v, want held", err)
	}
	if n := a.logins.Load(); n != 1 {
		t.Errorf("%d sign-in calls, want 1 (a 500 about the account is final)", n)
	}
}

// A 401 mid-cycle whose new sign-in is refused (the password changed in
// AD meanwhile) costs one failed sign-in, not one per batch.
func TestReloginRefusedOncePerCycle(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	now := time.Now().Truncate(5 * time.Minute)
	a := newSiteAria(t, 10, now) // 5 batches of 2
	a.reloginRefuses = true
	c, _ := New(siteSource(a.srv.URL, "relogin-"+t.Name()), nil)
	col := NewCollector(c)
	if err := c.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ListResources(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The token goes away: every batch meets a 401.
	a.tokenOK.Store(false)
	f, err := col.fetch(context.Background(), []string{"vm-0", "vm-1", "vm-2", "vm-3", "vm-4", "vm-5", "vm-6", "vm-7", "vm-8", "vm-9"}, now.Add(-10*time.Minute), now)
	if err == nil {
		t.Fatalf("fetch %+v: want the refused sign-in", f)
	}
	if n := a.logins.Load(); n != 2 {
		t.Errorf("%d sign-ins, want 2 (the cycle's and one re-login)", n)
	}
}

func stateValue(r Result, name string, label ...string) (float64, bool) {
	for _, s := range r.State {
		if s.Name != name {
			continue
		}
		ok := true
		for i := 0; i+1 < len(label); i += 2 {
			found := false
			for _, l := range s.Labels {
				if l.Name == label[i] && l.Value == label[i+1] {
					found = true
				}
			}
			ok = ok && found
		}
		if ok {
			return s.Value, true
		}
	}
	return 0, false
}

// Aria answers 200 to every query but sends no numbers (an adapter or a
// cloud proxy stopped collecting): the cycle fails with a plain reason
// naming the adapter Aria marks, instead of "healthy", and the empty VMs
// are not asked again one by one (that doubled every cycle's calls).
func TestEmptyStatsIsStaleNotHealthy(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	now := time.Now().Truncate(5 * time.Minute)
	a := newSiteAria(t, 6, now)
	a.stats = func(w http.ResponseWriter, ids []string) {
		var values []any
		for _, id := range ids { // the resources, with empty stat lists
			values = append(values, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": []any{}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"values": values})
	}
	a.adapter = map[string]any{"resourceStatusStates": []any{map[string]any{"resourceStatus": "NO_DATA_RECEIVING", "resourceState": "STARTED",
		"statusMessage": "Unable to connect to vCenter: certificate expired"}}}
	c, _ := New(siteSource(a.srv.URL, "empty-"+t.Name()), nil)
	col := NewCollector(c)
	col.VCNames = func() []string { return []string{"vc01"} }
	r, err := col.Cycle(context.Background(), now.Add(time.Minute))
	if err == nil || r.Pull.OK {
		t.Fatalf("err %v ok %v: an Aria with no numbers is not a success", err, r.Pull.OK)
	}
	for _, want := range []string{"no numbers for any of the 6 VMs", "vc01 (NO_DATA_RECEIVING: Unable to connect to vCenter: certificate expired)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q, want %q", err, want)
		}
	}
	if q := a.queries.Load(); q != 3 {
		t.Errorf("%d queries, want 3 batches and no re-fetch", q)
	}
	if v, ok := stateValue(r, "sanset_aria_adapter_collecting", "vc", "vc01"); !ok || v != 0 {
		t.Errorf("adapter collecting %v %v, want 0", v, ok)
	}
}

// Aria answers with numbers, but the newest is two hours old: stale.
func TestOldStatsIsStale(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	now := time.Now().Truncate(5 * time.Minute)
	a := newSiteAria(t, 2, now.Add(-2*time.Hour))
	c, _ := New(siteSource(a.srv.URL, "old-"+t.Name()), nil)
	col := NewCollector(c)
	col.lastEnd = now.Add(-2 * time.Hour) // stored before; Aria repeats it in the overlap
	r, err := col.Cycle(context.Background(), now.Add(time.Minute))
	if err == nil || !strings.Contains(err.Error(), "newest numbers are from") || r.Pull.OK {
		t.Fatalf("err %v ok %v, want stale", err, r.Pull.OK)
	}
	if len(r.Samples) == 0 {
		t.Error("the numbers that came are still written")
	}
}

// VMs Aria lists as NOT_EXISTING (deleted or moved in vCenter, kept by
// Aria until its deletion policy runs) are not asked for numbers; VMs Aria
// says it receives no data for are not re-fetched; both are counted.
func TestGoneAndNotCollectingVMs(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	now := time.Now().Truncate(5 * time.Minute)
	a := newSiteAria(t, 4, now)
	a.vm = func(i int) map[string]any {
		switch i {
		case 0:
			return map[string]any{"resourceStatusStates": []any{map[string]any{"resourceStatus": "NO_DATA_RECEIVING", "resourceState": "NOT_EXISTING"}}}
		case 1:
			return map[string]any{"resourceStatusStates": []any{map[string]any{"resourceStatus": "NO_DATA_RECEIVING", "resourceState": "STARTED"}}}
		}
		return map[string]any{"resourceStatusStates": []any{map[string]any{"resourceStatus": "DATA_RECEIVING", "resourceState": "STARTED"}}}
	}
	a.stats = func(w http.ResponseWriter, ids []string) {
		var values []any
		for _, id := range ids {
			if id == "vm-1" {
				continue // no data, as Aria said
			}
			values = append(values, map[string]any{"resourceId": id, "stat-list": map[string]any{"stat": []any{
				map[string]any{"statKey": map[string]any{"key": "virtualDisk|totalReadLatency_average"}, "timestamps": []int64{now.UnixMilli()}, "data": []float64{2}}}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"values": values})
	}
	c, _ := New(siteSource(a.srv.URL, "gone-"+t.Name()), nil)
	col := NewCollector(c)
	r, err := col.Cycle(context.Background(), now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	asked := map[string]int{}
	for _, id := range *a.asked.Load() {
		asked[id]++
	}
	if asked["vm-0"] != 0 {
		t.Error("a NOT_EXISTING VM was asked for numbers")
	}
	if asked["vm-1"] != 1 {
		t.Errorf("vm-1 asked %d times, want once (not re-fetched: Aria said no data)", asked["vm-1"])
	}
	if v, _ := stateValue(r, "sanset_aria_gone_vms"); v != 1 {
		t.Errorf("gone %v, want 1", v)
	}
	if v, _ := stateValue(r, "sanset_aria_unmapped_vms"); v != 4 {
		t.Errorf("unmapped %v, want 4 (no vCenter names given)", v)
	}
}

// The probe says, in plain lines, what the collector would fail on.
func TestProbeSaysNotCollecting(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	now := time.Now().Truncate(5 * time.Minute)
	a := newSiteAria(t, 2, now)
	a.stats = func(w http.ResponseWriter, ids []string) { _, _ = w.Write([]byte(`{"values":[]}`)) }
	a.adapter = map[string]any{"resourceStatusStates": []any{map[string]any{"resourceStatus": "DOWN", "resourceState": "STARTED", "statusMessage": "collector down"}}}
	c, _ := New(siteSource(a.srv.URL, "probe-"+t.Name()), nil)
	r := c.Probe(context.Background(), now.Add(time.Minute))
	var lines []string
	for _, ch := range r.Checks {
		lines = append(lines, ch.Name+": "+ch.Detail)
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{"vc01.corp.local (DOWN STARTED: collector down)", "no numbers for any of the 2 VMs"} {
		if !strings.Contains(all, want) {
			t.Errorf("probe checks\n%s\nwant %q", all, want)
		}
	}
}

// A clean cycle after a failed one clears the Sources page's reason.
func TestPullErrorInfo(t *testing.T) {
	metrics.RecordPull(metrics.PullResult{Source: "aria", Instance: "why-test", Error: "HTTP 401: credentials or token refused"})
	var b strings.Builder
	metrics.WritePrometheus(&b)
	if !strings.Contains(b.String(), `sanset_source_error_info{source="aria",instance="why-test",reason="HTTP 401: credentials or token refused"}`) {
		t.Error("no error info series")
	}
	metrics.RecordPull(metrics.PullResult{Source: "aria", Instance: "why-test", OK: true})
	b.Reset()
	metrics.WritePrometheus(&b)
	if strings.Contains(b.String(), `sanset_source_error_info{source="aria",instance="why-test"`) {
		t.Error("error info kept after a clean cycle")
	}
}

// TLS and connection failures say what to fix, in the probe and the cycle.
func TestConnectionFailuresExplained(t *testing.T) {
	t.Setenv("SANSET_TEST_ARIA_PW", "pw")
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer tlsSrv.Close()
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html><body>Sign in to VMware Aria Operations</body></html>"))
	}))
	defer html.Close()
	zero := 0
	for _, tc := range []struct{ url, want string }{
		{tlsSrv.URL, "ca_file"},
		{closedURL, "connection refused"},
		{html.URL, "HTML page"},
	} {
		src := siteSource(tc.url, "conn-"+t.Name())
		src.Budget.Retries = &zero
		c, _ := New(src, nil)
		r := c.Probe(context.Background(), time.Now())
		if !strings.Contains(r.Err, tc.want) {
			t.Errorf("%s: probe error %q, want %q", tc.url, r.Err, tc.want)
		}
		_, err := NewCollector(c).Cycle(context.Background(), time.Now())
		if why := sources.Explain(err); !strings.Contains(why, tc.want) {
			t.Errorf("%s: Sources page reason %q, want %q", tc.url, why, tc.want)
		}
	}
}
