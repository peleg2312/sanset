package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

const deepArr = "000120000001"

func df(v float64) *float64 { return &v }

// deepCase builds a slow VM on one PowerMax group with every deep number
// normal; mod changes the numbers and checks the case needs.
func deepCase(t *testing.T, readSlow bool, mod func(p *pmaxDeep, g *DiagItem, fe *DiagItem, srp *DiagItem)) (*Diagnosis, Verdict) {
	t.Helper()
	k := deepArr + "/SG_APP"
	p := &pmaxDeep{arrays: []string{deepArr}, own: map[string]bool{"naa.own": true},
		hit: map[string]float64{k: 88}, hitNorm: map[string]float64{k: 90}, miss: map[string]float64{k: 0.5}, missNorm: map[string]float64{k: 0.5},
		qos: map[string]float64{}, pace: map[string]float64{}, wp: map[string]float64{k: 900}, wpMax: map[string]float64{k: 50000},
		xc: map[string]float64{k: 1}, xcNorm: map[string]float64{k: 1}, cmp: map[string]float64{k: 60}, snaps: map[string]float64{},
		wpEv: map[string]float64{deepArr: 0}, wpLim: map[string]float64{deepArr: 3e6}, wpCnt: map[string]float64{deepArr: 4e5},
		beBusy: map[string]float64{deepArr + "/DN-1C": 30, deepArr + "/DN-2C": 25}, beBusyPk: map[string]float64{},
		beReq: map[string]float64{deepArr + "/DN-1C": 5000}, beCmp: map[string]float64{deepArr + "/DN-1C": 1000},
		dgRT: map[string]float64{deepArr + "/1": 0.3}, dgNorm: map[string]float64{deepArr + "/1": 0.3}, dgPk: map[string]float64{},
		rdfBusy: map[string]float64{deepArr + "/RF-1E": 20}, rdfSvc: map[string]float64{},
		feKB: map[string]float64{deepArr + "/FA-1D:4": 16}, async: map[string]float64{}, lag: map[string]float64{},
		devW: map[string]float64{deepArr + "/0001": 5, deepArr + "/0002": 5.5, deepArr + "/0003": 4.8},
		devR: map[string]float64{},
		devs: map[topology.GroupKey][]topology.DevSG{{Array: deepArr, Group: "SG_APP"}: {{DevID: "0001", NAA: "naa.own"}, {DevID: "0002"}, {DevID: "0003"}}},
	}
	d := &Diagnosis{VM: DiagVM{WriteNow: df(6.5), WriteNormal: df(1), ReadNow: df(1), ReadNormal: df(0.8), Slow: true}}
	grp := Check{Label: "Write response time", Unit: "ms", Now: df(5.5), Normal: df(0.8), State: "bad"}
	rd := Check{Label: "Read response time", Unit: "ms", Now: df(0.6), Normal: df(0.5), State: "ok"}
	if readSlow {
		d.VM = DiagVM{WriteNow: df(1), WriteNormal: df(1), ReadNow: df(6.5), ReadNormal: df(0.8), Slow: true, SlowRead: true}
		grp = Check{Label: "Write response time", Unit: "ms", Now: df(0.9), Normal: df(0.8), State: "ok"}
		rd = Check{Label: "Read response time", Unit: "ms", Now: df(5.4), Normal: df(0.5), State: "bad"}
	}
	g := DiagItem{Name: "SG_APP", Sub: arrayName(deepArr), Link: "/luns?group=" + k, Checks: []Check{grp,
		{Label: "IOPS", Unit: "iops", Now: df(1000), Normal: df(900), State: "ok"},
		{Label: "Time over its host I/O limit", Unit: "%", State: "nodata"}, rd}}
	fe := DiagItem{Name: "FA-1D", Sub: "director, " + arrayName(deepArr), Checks: []Check{
		{Label: "Busy", Unit: "%", Now: df(30), State: "ok"}, {Label: "Queue depth used", Unit: "%", Now: df(20), State: "ok"}}}
	srp := DiagItem{Name: "SRP", Sub: arrayName(deepArr), Checks: []Check{
		{Label: "Pool response time", Unit: "ms", Now: df(0.6), Normal: df(0.5), State: "ok"},
		{Label: "Cache write pending", Unit: "%", Now: df(20), State: "ok"}}}
	if mod != nil {
		mod(p, &g, &fe, &srp)
	}
	vm := DiagItem{Name: "vm1", Checks: []Check{{Label: "Write latency", Unit: "ms", Now: d.VM.WriteNow}, {Label: "Read latency", Unit: "ms", Now: d.VM.ReadNow},
		{Label: "IOPS"}, {Label: "VM minus array (guest, ESXi queue, fabric)", Unit: "ms", Now: df(1), State: "ok"}}}
	all := []DiagHop{{Key: "vm", Items: []DiagItem{vm}}, {Key: "fe", Items: []DiagItem{fe}},
		{Key: "group", Layer: "PowerMax storage group", Items: []DiagItem{g}}, {Key: "pool", Layer: "PowerMax pool (back end)", Items: []DiagItem{srp}}}
	for i := range all {
		for j := range all[i].Items {
			all[i].Items[j].Status = worst(all[i].Items[j].Checks)
		}
	}
	d.Hops = p.apply(d, all)
	return d, diagVerdict(d)
}

func TestPmaxDeepVerdicts(t *testing.T) {
	k := deepArr + "/SG_APP"
	sync := func(g *DiagItem) {
		g.Checks = append(g.Checks, Check{Label: "SRDF/S write time", Unit: "ms", Now: df(4), Normal: df(0.5), State: "bad"})
	}
	for _, tc := range []struct {
		name, want, where, title string
		read                     bool
		mod                      func(p *pmaxDeep, g, fe, srp *DiagItem)
	}{
		{"all normal: the group alone", "pmax-group", whereArray, "", false, nil},
		{"director queues full, busy fine", "pmax-fe-queue", whereFront, "queues full", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			fe.Checks[1] = Check{Label: "Queue depth used", Unit: "%", Now: df(92), State: "bad"}
		}},
		{"queues full but the director busy too: director first", "pmax-fe-director", whereFront, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			fe.Checks[0] = Check{Label: "Busy", Unit: "%", Now: df(90), State: "bad"}
			fe.Checks[1] = Check{Label: "Queue depth used", Unit: "%", Now: df(92), State: "bad"}
		}},
		{"back-end directors busy", "pmax-be-director", whereBack, "DN-1C at 88%", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.beBusy[deepArr+"/DN-1C"] = 88
		}},
		{"back end busy with compression", "pmax-compression", whereCPU, "compressing", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.beBusy[deepArr+"/DN-1C"], p.beCmp[deepArr+"/DN-1C"] = 88, 4000
		}},
		{"back end before the pool", "pmax-be-director", whereBack, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.beBusy[deepArr+"/DN-2C"] = 80
			srp.Checks[0] = Check{Label: "Pool response time", Unit: "ms", Now: df(4), Normal: df(0.5), State: "bad"}
		}},
		{"drives slow", "pmax-drives", whereBack, "disk group 1", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.dgRT[deepArr+"/1"] = 6.5
		}},
		{"write-pending limit hit in bursts", "pmax-wp-limit", whereCache, "36 times", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.wpEv[deepArr] = 36
		}},
		{"array write pending over its % beats the bursts", "pmax-write-pending", whereCache, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.wpEv[deepArr] = 36
			srp.Checks[1] = Check{Label: "Cache write pending", Unit: "%", Now: df(82), State: "bad"}
		}},
		{"bursts need normal reads", "pmax-group", whereArray, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.wpEv[deepArr] = 36
			g.Checks[3] = Check{Label: "Read response time", Unit: "ms", Now: df(4), Normal: df(0.5), State: "bad"}
		}},
		{"group at its own write-pending limit", "pmax-sg-write-pending", whereCache, "own write-pending limit", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.wp[k] = 48000
		}},
		{"SRDF/S on busy SRDF directors", "pmax-rdf-director", whereRepl, "RF-1E", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			sync(g)
			p.rdfBusy[deepArr+"/RF-1E"] = 91
		}},
		{"SRDF/S, directors fine", "pmax-srdf-sync", whereRepl, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) { sync(g) }},
		{"SRDF/A write pacing", "pmax-srdfa-pacing", whereRepl, "2.9 ms", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.pace[k] = 2.9
			p.async[k+"/21"], p.lag[deepArr+"/21"] = 1, 240
		}},
		{"pacing too small to matter", "pmax-group", whereArray, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) { p.pace[k] = 0.3 }},
		{"XCOPY inside the array", "pmax-xcopy", whereWorkload, "XCOPY", false, func(p *pmaxDeep, g, fe, srp *DiagItem) { p.xc[k] = 760 }},
		{"reads miss the cache", "pmax-read-miss", whereBack, "22% hit", true, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.hit[k], p.miss[k] = 22, 6.4
		}},
		{"read misses give way to a grown workload", "pmax-group-load", whereWorkload, "", true, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.hit[k], p.miss[k] = 22, 6.4
			g.Checks[1] = Check{Label: "IOPS", Unit: "iops", Now: df(3000), Normal: df(900), State: "warn"}
		}},
		{"one hot device, this VM's", "pmax-hot-device", whereArray, "0001 at 22 ms", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			p.devW[deepArr+"/0001"] = 22
		}},
		{"host I/O limit says how much it adds", "pmax-io-limit", whereLimit, "", false, func(p *pmaxDeep, g, fe, srp *DiagItem) {
			g.Checks[2] = Check{Label: "Time over its host I/O limit", Unit: "%", Now: df(40), State: "bad"}
			p.qos[k] = 3.1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, v := deepCase(t, tc.read, tc.mod)
			if v.Case != tc.want {
				t.Fatalf("case %q (%s), want %s", v.Case, v.Title, tc.want)
			}
			if v.Where != tc.where {
				t.Errorf("where %q, want %q", v.Where, tc.where)
			}
			if !strings.Contains(v.Title, tc.title) {
				t.Errorf("title %q, want %q in it", v.Title, tc.title)
			}
			if len(v.Evidence) < 2 {
				t.Errorf("evidence %v", v.Evidence)
			}
			switch tc.want {
			case "pmax-io-limit":
				if !strings.Contains(v.Detail, "adds 3.1 ms to each I/O") {
					t.Errorf("detail %q", v.Detail)
				}
				if !hasPart(v.Budget, whereLimit) {
					t.Errorf("budget %+v", v.Budget)
				}
			case "pmax-srdfa-pacing":
				if !hasPart(v.Budget, whereRepl) || !strings.Contains(strings.Join(v.Also, "|"), "SRDF/A is 4m") {
					t.Errorf("budget %+v also %v", v.Budget, v.Also)
				}
			case "pmax-read-miss":
				if !hasPart(v.Budget, whereBack) || !strings.Contains(v.Detail, "compressed") {
					t.Errorf("budget %+v detail %q", v.Budget, v.Detail)
				}
			case "pmax-hot-device":
				if !strings.Contains(v.Detail, "(this VM's)") {
					t.Errorf("detail %q", v.Detail)
				}
			}
			_ = d
		})
	}
}

func hasPart(b []TimeSlice, where string) bool {
	for _, s := range b {
		if s.Where == where && s.Cause && s.Ms > 0 {
			return true
		}
	}
	return false
}

// Every new code has a place.
func TestPmaxDeepWhere(t *testing.T) {
	for _, c := range []string{"pmax-fe-queue", "pmax-be-director", "pmax-compression", "pmax-drives", "pmax-wp-limit", "pmax-sg-write-pending",
		"pmax-rdf-director", "pmax-srdfa-pacing", "pmax-xcopy", "pmax-read-miss", "pmax-hot-device"} {
		if _, ok := caseWhere[c]; !ok {
			t.Errorf("%s has no place in caseWhere", c)
		}
	}
}
