package api

import (
	"strings"
	"testing"
)

func TestTimeoutDropCheck(t *testing.T) {
	for _, c := range []struct {
		name  string
		v     float64
		host  bool
		state string
		note  string
	}{
		{"none", 0, true, "ok", ""},
		{"one on the host side", 1, true, "warn", "FI-A ucs-03"},
		{"many on the array side", 80, false, "bad", "array port 1D:4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			what := "FI-A ucs-03"
			if !c.host {
				what = "array port 1D:4"
			}
			got := timeoutDropCheck(c.v, c.host, what)
			if got.State != c.state || !strings.Contains(got.Note, c.note) {
				t.Errorf("state %s note %q, want %s with %q", got.State, got.Note, c.state, c.note)
			}
		})
	}
}

func TestPathAbortCheck(t *testing.T) {
	clean := &pathNums{}
	dirty := &pathNums{errs: 0.02}
	for _, c := range []struct {
		name   string
		p      pathNums
		others []*pathNums
		state  string
		note   string
	}{
		{"clean", pathNums{}, []*pathNums{clean}, "ok", ""},
		{"a few", pathNums{errs: 2.0 / 900}, []*pathNums{clean}, "warn", "clean"},
		{"one path aborts", pathNums{errs: 12.0 / 900}, []*pathNums{clean, clean, clean}, "bad", "other 3 paths are clean"},
		{"every path aborts", pathNums{errs: 12.0 / 900}, []*pathNums{dirty}, "bad", "1 of the VM's other 1 paths"},
		{"single path", pathNums{errs: 1}, nil, "bad", "abort"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := pathAbortCheck(c.p, c.others)
			if got.State != c.state || !strings.Contains(got.Note, c.note) {
				t.Errorf("state %s note %q, want %s with %q", got.State, got.Note, c.state, c.note)
			}
		})
	}
}

func TestWriteHostDelayCheck(t *testing.T) {
	// Per second: 100 write sequences, 100 timed writes.
	nums := func(hostMs, arrMs, ectMs float64) pathNums {
		return pathNums{timedW: 100, ectW: 100 * ectMs * 1000, hostDelay: 100 * hostMs * 1000, arrDelay: 100 * arrMs * 1000, seqs: 100, hasDelay: true}
	}
	for _, c := range []struct {
		name  string
		p     pathNums
		ok    bool
		state string
	}{
		{"not reported (before 9.2(2))", pathNums{timedW: 100, ectW: 1e5}, false, ""},
		{"normal", nums(0.05, 0.3, 1.2), true, "ok"},
		{"host slow to send", nums(3.1, 0.2, 4.8), true, "bad"},
		{"host part small against a slow array", nums(1.5, 6, 9), true, "ok"},
		{"under 1 ms", nums(0.8, 0.1, 1.1), true, "ok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, ok := writeHostDelayCheck(c.p, "FI-A ucs-03")
			if ok != c.ok {
				t.Fatalf("ok %v, want %v", ok, c.ok)
			}
			if !ok {
				return
			}
			if cs[0].State != c.state {
				t.Errorf("state %s (%s), want %s", cs[0].State, cs[0].Note, c.state)
			}
			if c.state == "bad" && !strings.Contains(cs[0].Note, "via FI-A ucs-03") {
				t.Errorf("note %q", cs[0].Note)
			}
		})
	}
}

func TestFabPathVerdict(t *testing.T) {
	hops := []DiagHop{
		{Key: "host-port", Items: []DiagItem{{Name: "mds-a2 fc1/7", Sub: "to the host (FI uplink)", Checks: []Check{
			{Label: "Timeout discards, last hour", Unit: "count", Now: f64(37), State: "warn", Note: "frames toward FI-A ucs-03 waited past the drop timeout"}}}}},
		{Key: "flows", Items: []DiagItem{{Name: "HBA …00:01 to 1D:4", Sub: "seen on mds-a1 fc3/14", Checks: []Check{
			{Label: "Aborted or failed I/Os (per 15 min)", Unit: "count", Now: f64(12), State: "bad", Note: "the VM's other 1 path is clean"},
			{Label: "Write data wait on the host side (after XFER_RDY)", Unit: "ms", Now: f64(3.1), State: "bad", Note: "the host takes 3.1 ms; via FI-A ucs-03"}}}}},
	}
	find := func(k, label string, states ...string) (*DiagItem, *Check) {
		for i := range hops {
			if hops[i].Key != k {
				continue
			}
			for j := range hops[i].Items {
				it := &hops[i].Items[j]
				for x := range it.Checks {
					if strings.HasPrefix(it.Checks[x].Label, label) && in(it.Checks[x].State, states...) {
						return it, &it.Checks[x]
					}
				}
			}
		}
		return nil, nil
	}
	var got []string
	titles := map[string]string{}
	set := func(key, code, title, detail string, next ...string) {
		got = append(got, code)
		titles[code] = title
		if title == "" || detail == "" || len(next) == 0 || whereOf(code) == "" || candLabels[code] == nil {
			t.Errorf("%s: title %q detail %q next %v where %q", code, title, detail, next, whereOf(code))
		}
	}
	fabPathVerdict(&Diagnosis{}, false, find, set)
	if len(got) > 0 {
		t.Fatalf("not slow: %v", got)
	}
	fabPathVerdict(&Diagnosis{}, true, find, set)
	want := []string{"fab-timeout-drops", "fab-path-aborts", "fab-write-host-delay"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
	for code, w := range map[string]string{"fab-timeout-drops": "mds-a2 fc1/7", "fab-path-aborts": "HBA …00:01 → mds-a1 fc3/14 → 1D:4", "fab-write-host-delay": "FI-A ucs-03"} {
		if !strings.Contains(titles[code], w) {
			t.Errorf("%s title %q, want %q in it", code, titles[code], w)
		}
	}
	// Slow on reads only: write data delay is not why.
	got = nil
	d := &Diagnosis{}
	d.VM.SlowRead = true
	fabPathVerdict(d, true, find, set)
	if strings.Contains(strings.Join(got, ","), "fab-write-host-delay") {
		t.Errorf("read-slow VM got %v", got)
	}
	// Side effects of a congested port.
	if depOf("fab-slow-drain-host", "fab-timeout-drops") == "" || depOf("fab-crc", "fab-path-aborts") == "" || depOf("fab-timeout-drops", "fab-path-aborts") == "" {
		t.Error("caseDeps: drops and aborts follow from a congested or erroring port")
	}
}
