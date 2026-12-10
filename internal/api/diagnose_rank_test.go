package api

import (
	"strings"
	"testing"
)

// TestRankCombos: every rule that fires is weighed; the upstream is the
// cause, its downstream a side effect, unless it rose first; a second cause
// with a real share is a contributor (diagnose_rank.go).
func TestRankCombos(t *testing.T) {
	k := deepArr + "/SG_APP"
	xcopy := func(p *pmaxDeep, g, fe, srp *DiagItem) {
		p.xc[k] = 760
		fe.Checks[1] = Check{Label: "Queue depth used", Unit: "%", Now: df(92), State: "bad"}
	}
	for _, tc := range []struct {
		name, top, first string
		timing           map[string]candTiming
		roles            map[string]string // case -> role ("" = not a hypothesis)
		detail           string
	}{
		{"XCOPY fills the FE queues: the queue is a side effect", "pmax-xcopy", "pmax-fe-queue", nil,
			map[string]string{"pmax-xcopy": "cause", "pmax-fe-queue": "side-effect", "pmax-group": ""}, "but that follows from this"},
		{"the queue rose 10 min before the XCOPY: not its side effect", "pmax-fe-queue", "pmax-fe-queue",
			map[string]candTiming{"vm": {Rose: true, AtMin: 60}, "pmax-fe-queue": {Rose: true, AtMin: 50}, "pmax-xcopy": {Rose: true, AtMin: 60}},
			map[string]string{"pmax-fe-queue": "cause", "pmax-xcopy": "contributor"}, ""},
		{"the queue rose 8 min after the XCOPY: side effect, high", "pmax-xcopy", "pmax-fe-queue",
			map[string]candTiming{"vm": {Rose: true, AtMin: 60}, "pmax-fe-queue": {Rose: true, AtMin: 68}, "pmax-xcopy": {Rose: true, AtMin: 60}},
			map[string]string{"pmax-xcopy": "cause", "pmax-fe-queue": "side-effect"}, "rose 8 min after it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, v := deepCase(t, false, xcopy)
			if tc.timing != nil {
				d.timing = tc.timing
				v = diagVerdict(d)
			}
			if v.Case != tc.top {
				t.Fatalf("top %s, want %s (%s)", v.Case, tc.top, v.Detail)
			}
			if d.cands[0].code != tc.first {
				t.Errorf("first rule %s, want %s", d.cands[0].code, tc.first)
			}
			got := map[string]Hypothesis{}
			for _, h := range v.Hypotheses {
				got[h.Case] = h
			}
			for c, role := range tc.roles {
				if got[c].Role != role {
					t.Errorf("%s: role %q, want %q (%+v)", c, got[c].Role, role, v.Hypotheses)
				}
			}
			if h := got["pmax-fe-queue"]; h.Role == "side-effect" && h.Of != "pmax-xcopy" {
				t.Errorf("side effect of %q", h.Of)
			}
			if tc.detail != "" && !strings.Contains(v.Detail+got["pmax-fe-queue"].Timing, tc.detail) {
				t.Errorf("detail %q, timing %q: want %q", v.Detail, got["pmax-fe-queue"].Timing, tc.detail)
			}
			if v.Confidence == "" || v.Hypotheses[0].Case != v.Case {
				t.Errorf("confidence %q, first hypothesis %s", v.Confidence, v.Hypotheses[0].Case)
			}
		})
	}
}

// rankHops: a slow VM (10 ms) with an array part of arr ms and the given extra hops.
func rankCase(arr float64, cands []cand, hops ...DiagHop) (*Diagnosis, Verdict) {
	vm := DiagItem{Name: "vm1", Checks: []Check{{Label: "Write latency", Unit: "ms", Now: df(10)}, {Label: "Read latency"}, {Label: "IOPS"},
		{Label: "VM minus array (guest, ESXi queue, fabric)", Unit: "ms", Now: df(10 - arr), State: "ok"}}}
	g := DiagItem{Name: "SG", Checks: []Check{{Label: "Write response time", Unit: "ms", Now: df(arr), Normal: df(0.5), State: "bad"}}}
	var rest []DiagHop
	for _, h := range hops { // group and vm checks join the VM's own items
		switch h.Key {
		case "group":
			g.Checks = append(g.Checks, h.Items[0].Checks...)
		case "vm":
			vm.Checks = append(vm.Checks, h.Items[0].Checks...)
		default:
			rest = append(rest, h)
		}
	}
	d := &Diagnosis{VM: DiagVM{WriteNow: df(10), WriteNormal: df(1), Slow: true},
		Hops: append([]DiagHop{{Key: "vm", Layer: "VM", Items: []DiagItem{vm}}, {Key: "group", Layer: "PowerMax storage group", Items: []DiagItem{g}}}, rest...)}
	for i := range cands {
		cands[i].order = i
		cands[i].title = cands[i].code
	}
	d.cands = cands
	v := Verdict{State: "cause", Layer: cands[0].key, Case: cands[0].code, Title: cands[0].code}
	rankVerdict(d, &v, d.VM.WriteNow)
	for i := range d.Hops {
		d.Hops[i].Status = "ok"
	}
	finishRigor(d, &v)
	return d, v
}

func hop(key string, cs ...Check) DiagHop {
	return DiagHop{Key: key, Layer: key, Items: []DiagItem{{Name: key + "1", Checks: cs}}}
}

func TestRankShareRoleConfidence(t *testing.T) {
	bad := func(l string, now float64) Check {
		return Check{Label: l, Unit: "%", Now: df(now), State: "bad", Bad: 50}
	}
	limit := hop("group", Check{Label: "Time over its host I/O limit", Unit: "%", Now: df(60), State: "bad"})
	drain := hop("host-port", bad("TxWait", 12))
	for _, tc := range []struct {
		name  string
		arr   float64
		cands []cand
		hops  []DiagHop
		want  map[string][2]string // case -> role, confidence ("" role: ruled out)
		top   string
		conf  string
	}{
		{"one cause carrying most: high", 8, []cand{{key: "group", code: "pmax-io-limit"}}, []DiagHop{limit},
			map[string][2]string{"pmax-io-limit": {"cause", "high"}}, "pmax-io-limit", "high"},
		{"limit 6 ms and slow drain 4 ms: cause and contributor", 6, []cand{{key: "group", code: "pmax-io-limit"}, {key: "host-port", code: "fab-slow-drain-host"}}, []DiagHop{limit, drain},
			map[string][2]string{"pmax-io-limit": {"cause", "high"}, "fab-slow-drain-host": {"contributor", "medium"}}, "pmax-io-limit", "high"},
		{"slow drain carries 8 of 10 ms: it is the top though the limit fired first", 2, []cand{{key: "group", code: "pmax-io-limit"}, {key: "host-port", code: "fab-slow-drain-host"}}, []DiagHop{limit, drain},
			map[string][2]string{"fab-slow-drain-host": {"cause", "high"}, "pmax-io-limit": {"contributor", "medium"}}, "fab-slow-drain-host", "high"},
		{"two causes of the same share: rule order, low", 5, []cand{{key: "group", code: "pmax-io-limit"}, {key: "host-port", code: "fab-slow-drain-host"}}, []DiagHop{limit, drain},
			map[string][2]string{"pmax-io-limit": {"cause", "low"}, "fab-slow-drain-host": {"contributor", "medium"}}, "pmax-io-limit", "low"},
		{"catch-all: low, says what is missing", 8, []cand{{key: "group", code: "pmax-group"}}, nil,
			map[string][2]string{"pmax-group": {"cause", "low"}}, "pmax-group", "low"},
		{"catch-all folded into the precise finding", 8, []cand{{key: "group", code: "pmax-group"}, {key: "group", code: "pmax-io-limit"}}, []DiagHop{limit},
			map[string][2]string{"pmax-group": {"", ""}, "pmax-io-limit": {"cause", "high"}}, "pmax-io-limit", "high"},
		{"no own check past its limit: dropped", 8, []cand{{key: "group", code: "pmax-io-limit"}, {key: "fe", code: "pmax-fe-director"}}, []DiagHop{limit, hop("fe", Check{Label: "Busy", Now: df(30), State: "ok"})},
			map[string][2]string{"pmax-io-limit": {"cause", "high"}, "pmax-fe-director": {"", ""}}, "pmax-io-limit", "high"},
		{"as busy at normal times: ruled out beside a fresh cause", 8, []cand{{key: "fe", code: "pmax-fe-director"}, {key: "group", code: "pmax-io-limit"}},
			[]DiagHop{limit, hop("fe", Check{Label: "Busy", Unit: "%", Now: df(90), Normal: df(88), State: "bad"})},
			map[string][2]string{"pmax-io-limit": {"cause", "high"}, "pmax-fe-director": {"", ""}}, "pmax-io-limit", "high"},
		{"as busy at normal times and alone: kept, low", 8, []cand{{key: "fe", code: "pmax-fe-director"}},
			[]DiagHop{hop("fe", Check{Label: "Busy", Unit: "%", Now: df(90), Normal: df(88), State: "bad"})},
			map[string][2]string{"pmax-fe-director": {"cause", "low"}}, "pmax-fe-director", "low"},
		{"array slow: the host queue is its side effect", 8, []cand{{key: "vm", code: "host-queue"}, {key: "group", code: "pmax-io-limit"}},
			[]DiagHop{limit, hop("vm", Check{Label: "Outstanding I/O", Now: df(96), State: "bad"})},
			map[string][2]string{"pmax-io-limit": {"cause", "high"}, "host-queue": {"side-effect", "medium"}}, "pmax-io-limit", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, v := rankCase(tc.arr, tc.cands, tc.hops...)
			if v.Case != tc.top || v.Confidence != tc.conf {
				t.Fatalf("top %s %s, want %s %s: %+v %v", v.Case, v.Confidence, tc.top, tc.conf, v.Hypotheses, v.RuledOut)
			}
			got := map[string]Hypothesis{}
			for _, h := range v.Hypotheses {
				got[h.Case] = h
			}
			for c, w := range tc.want {
				if h := got[c]; h.Role != w[0] || h.Confidence != w[1] {
					t.Errorf("%s: %s %s, want %s %s (%+v)", c, h.Role, h.Confidence, w[0], w[1], v.Hypotheses)
				}
				if w[0] == "" && !strings.Contains(strings.Join(v.RuledOut, "\n"), c) {
					t.Errorf("%s not in RuledOut: %v", c, v.RuledOut)
				}
			}
			if tc.top == "pmax-group" && len(v.Missing) == 0 {
				t.Errorf("catch-all without Missing")
			}
			if tc.top != tc.cands[0].code && !strings.HasPrefix(v.Detail, tc.cands[0].code+" too, but") && !strings.HasPrefix(v.Detail, tc.cands[0].code+", but") {
				t.Errorf("top changed without saying why: %q", v.Detail)
			}
		})
	}
}

func TestShareOf(t *testing.T) {
	noSplit := []TimeSlice{{Where: whereHost, Ms: 4}, {Where: whereArray, Ms: 6}}
	ontap := []TimeSlice{{Where: whereHost, Ms: 2}, {Where: whereFabric, Ms: 1}, {Part: "NetApp: disk", Where: whereBack, Ms: 5}, {Part: "NetApp: CPU", Where: whereCPU, Ms: 2}}
	pmax := []TimeSlice{{Where: whereHost, Ms: 1}, {Part: "PowerMax: local", Where: whereArray, Ms: 3}, {Part: "PowerMax: host I/O limit delay", Where: whereLimit, Ms: 6}}
	for _, tc := range []struct {
		parts []TimeSlice
		code  string
		want  float64
	}{
		{noSplit, "host-cpu", 4},
		{noSplit, "fab-slow-drain-host", 4}, // the host part holds the fabric without SAN Analytics
		{noSplit, "pmax-fe-director", 6},
		{ontap, "fab-crc", 3},         // fabric + the HBA/FI part in the host share
		{ontap, "na-disk", 5},         // a delay center: its own part
		{ontap, "na-slow-disk", 7},    // a deep finding: the LUN's whole latency
		{ontap, "port-one-of-n", 7},   // not ONTAP's own split
		{ontap, "host-lun-one", 8},    // below the host
		{pmax, "pmax-io-limit", 6},    // Unisphere's QoS delay
		{pmax, "pmax-fe-director", 3}, // the local part
		{pmax, "na-throttle", 3},      // another array's code: the unsplit part
		{nil, "pmax-io-limit", 0},
	} {
		if got := shareOf(tc.parts, tc.code, whereOf(tc.code)); got != tc.want {
			t.Errorf("%s: %.1f, want %.1f", tc.code, got, tc.want)
		}
	}
}

// TestCaseDepsKnown: every code in the dependency and fold tables is a known cause code.
func TestCaseDepsKnown(t *testing.T) {
	known := func(p string) bool {
		if p == "@array" || p == "@fabric" {
			return true
		}
		if strings.HasSuffix(p, "*") {
			return true
		}
		return whereOf(p) != ""
	}
	for _, d := range caseDeps {
		for _, c := range append(append([]string{}, d.up...), d.down...) {
			if !known(c) {
				t.Errorf("caseDeps: unknown code %s", c)
			}
		}
		for _, u := range d.up {
			for _, w := range d.down {
				if u == w {
					t.Errorf("caseDeps: %s is its own downstream", u)
				}
			}
		}
	}
	for c, fs := range caseCoarse {
		for _, f := range append([]string{c}, fs...) {
			if !known(f) {
				t.Errorf("caseCoarse: unknown code %s", f)
			}
		}
	}
}
