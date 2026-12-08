package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestMatchSystem(t *testing.T) {
	sys := map[string]bool{"000120000009": true, "000120000019": true, "000197900123": true, "ntap-03": true, "pflex-04": true}
	for _, c := range []struct{ tok, want string }{
		{"000120000009", "000120000009"}, {"0123", "000197900123"}, {"…0123", "000197900123"},
		{"0009", "000120000009"}, {"09", ""}, // too short
		{"9", ""}, {"NTAP-03", "ntap-03"}, {"pflex-04", "pflex-04"}, {"pflex-4", ""},
		{"19", ""}, {"019", "000120000019"}, {"119", ""}, // two would match "9"? no: only one ends in 019
	} {
		if got := matchSystem(c.tok, sys); got != c.want {
			t.Errorf("matchSystem(%q) = %q, want %q", c.tok, got, c.want)
		}
	}
	// Two arrays end in "0009": no guess.
	if got := matchSystem("0009", map[string]bool{"000120000009": true, "000130000009": true}); got != "" {
		t.Errorf("ambiguous suffix matched %q", got)
	}
}

func TestNameLikeAndWWPN(t *testing.T) {
	for tok, want := range map[string]bool{"ora-prod-db71": true, "vm1284": true, "20ms": false, "90": false, "1TB": false, "slow": false, "24h": false, "SG_X": true} {
		if nameLike(tok) != want {
			t.Errorf("nameLike(%q) != %v", tok, want)
		}
	}
	for tok, want := range map[string]bool{"20:00:00:25:b5:0a:00:14": true, "20000025B50A0014": true, "20:00:00:25:b5:0a:00": false, "esx0021": false} {
		if reWWPN.MatchString(tok) != want {
			t.Errorf("wwpn %q != %v", tok, want)
		}
	}
}

// TestAskQuestions runs operator questions through Ask without a model on
// the demo estate and checks the intent (the tool it ran) and that every
// number and name in the answer is the one the page's API gives.
func TestAskQuestions(t *testing.T) {
	_, h := aiDemo(t)
	type lunRow struct {
		NAA, Kind, DatastoreNames string
		VMs, Hosts                float64
	}
	var dsl struct{ Rows []lunRow }
	if get(t, h, "/api/luns?kind=datastore&limit=5", &dsl); len(dsl.Rows) == 0 {
		t.Fatal("no datastore LUN")
	}
	ds := dsl.Rows[0]
	var dsHits struct{ Hits []vmHit }
	get(t, h, "/api/search?q="+url.QueryEscape(ds.DatastoreNames), &dsHits)
	var hosts struct{ Rows []struct{ VC, Name string } }
	get(t, h, "/api/hosts?limit=1", &hosts)
	host := hosts.Rows[0]
	short := shortName(host.Name)
	var hd struct {
		VMs, LUNs float64
		WWPNs     []string
	}
	get(t, h, "/api/hosts/"+host.VC+"/"+host.Name, &hd)
	var vmsOnHost struct{ Total int }
	get(t, h, "/api/vms?limit=1&host="+url.QueryEscape(host.Name), &vmsOnHost)
	var sum struct{ Summary struct{ VMs float64 } }
	get(t, h, "/api/summary", &sum)
	var est struct{ SlowTotal float64 }
	get(t, h, "/api/estate", &est)
	var capr struct {
		Pools []capPool
	}
	get(t, h, "/api/capacity", &capr)
	if len(capr.Pools) == 0 {
		t.Fatal("no pools")
	}
	pool := capr.Pools[0]
	var vml struct{ Rows []struct{ VC, Name string } }
	get(t, h, "/api/vms?limit=1&sort=name", &vml)
	vm := vml.Rows[0]
	var arrs struct{ Rows []struct{ Array string } }
	get(t, h, "/api/luns?limit=1&q=naa.6000097", &arrs)

	cases := []struct {
		q     string
		tool  string   // a step that must run ("" = none)
		want  []string // in the answer
		table string   // list a table answer must be ("" = no table)
		not   []string
	}{
		{q: "can I remove " + ds.NAA, tool: "lun", want: []string{ds.NAA, "in use"}, not: []string{"not found"}},
		{q: "can i delete LUN " + strings.TrimPrefix(ds.NAA, "naa."), tool: "lun", want: []string{ds.NAA}, not: []string{"not found"}},
		{q: "which VMs use datastore " + ds.DatastoreNames, tool: "lun", want: []string{ds.DatastoreNames, commas(ds.VMs) + " VMs"}},
		{q: "VMs on datastore " + ds.DatastoreNames, tool: "lun", want: []string{ds.DatastoreNames}},
		{q: "which LUNs does " + vm.Name + " use", tool: "vm", want: []string{vm.Name, "datastore"}},
		{q: "Why is no-such-vm-x1 slow?", want: []string{"knows no VM", "no-such-vm-x1"}, not: []string{"objects are slow"}},
		{q: "why vm-typo-99 slow", want: []string{"knows no VM"}},
		{q: "What is slow right now?", tool: "slow_now", want: []string{commas(est.SlowTotal)}},
		{q: "how full is pool " + pool.Name + " on " + pool.Array, tool: "capacity", want: []string{pool.Name, pool.Array, fmt.Sprintf("%.0f%% used", pool.usedPct())}},
		{q: "which pools are almost full", tool: "capacity"},
		{q: "Which pools fill up in the next 90 days?", tool: "capacity"},
		{q: "how much space can I free up", tool: "reclaim", table: "reclaim"},
		{q: "Can I remove LUNs nobody uses?", tool: "reclaim", table: "reclaim"},
		{q: "what changed since yesterday", tool: "recent_changes", want: []string{"24h"}},
		{q: "what changed on " + short, tool: "recent_changes", want: []string{host.Name}},
		{q: short, tool: "host", want: []string{host.Name, commas(hd.VMs) + " VMs", commas(hd.LUNs) + " LUNs"}},
		{q: "whose wwn is " + hd.WWPNs[0], tool: "host", want: []string{hd.WWPNs[0] + " is an HBA of " + host.Name}},
		{q: "VMs on host " + short, table: "vms", want: []string{commas(float64(vmsOnHost.Total)) + " VM"}},
		{q: "VMs on host no-such-host-77", want: []string{"knows no ESXi host"}},
		{q: "how many VMs do we have", tool: "estate_summary", want: []string{commas(sum.Summary.VMs) + " VMs"}},
		{q: "is fabric B ok", tool: "fabric_congestion", want: []string{"Fabric B"}},
		{q: "Show stale RDMs", table: "luns"},
		{q: "which VMs have only one path", table: "vms"},
		{q: "what happened overnight", tool: "morning_brief"},
		{q: "replication lag", tool: "replication_health"},
		{q: "top 10 busiest arrays", tool: "query_metrics"},
		{q: "VMs slower than 20 ms", table: "vms"},
		{q: "blah blah", want: []string{"Without an AI model"}},
	}
	if len(arrs.Rows) > 0 && len(arrs.Rows[0].Array) == 12 {
		a := arrs.Rows[0].Array
		var tot struct{ Total int }
		get(t, h, "/api/luns?limit=1&array="+a, &tot)
		cases = append(cases, struct {
			q, tool string
			want    []string
			table   string
			not     []string
		}{q: "LUNs on array " + a[8:], table: "luns", want: []string{commas(float64(tot.Total)), a}})
	}
	pass := 0
	for _, c := range cases {
		var a askResp
		if code := post(t, h, "/api/ai/ask", askReq{Question: c.q}, &a); code != 200 {
			t.Errorf("%q: HTTP %d", c.q, code)
			continue
		}
		ok := true
		if c.tool != "" {
			ran := false
			for _, s := range a.Steps {
				ran = ran || s.Tool == c.tool && !s.Error
			}
			if !ran {
				t.Errorf("%q: %s did not run: steps %+v, answer %q", c.q, c.tool, a.Steps, a.Answer)
				ok = false
			}
		}
		if (c.table == "") != (a.Table == nil) || a.Table != nil && a.Table.List != c.table {
			t.Errorf("%q: table %+v, want %q (answer %q)", c.q, a.Table, c.table, a.Answer)
			ok = false
		}
		for _, w := range c.want {
			if !strings.Contains(a.Answer, w) {
				t.Errorf("%q: answer lacks %q: %q", c.q, w, a.Answer)
				ok = false
			}
		}
		for _, w := range c.not {
			if strings.Contains(a.Answer, w) {
				t.Errorf("%q: answer has %q: %q", c.q, w, a.Answer)
				ok = false
			}
		}
		if ok {
			pass++
		}
	}
	t.Logf("%d of %d questions answered right", pass, len(cases))
}

// The MCP lun tool takes the NAA as the pages show it (naa. prefix) or bare.
func TestMCPLunNAA(t *testing.T) {
	_, h := aiDemo(t)
	var dsl struct{ Rows []struct{ NAA string } }
	get(t, h, "/api/luns?kind=datastore&limit=1", &dsl)
	naa := dsl.Rows[0].NAA
	const tok = "0123456789abcdef0123"
	for _, arg := range []string{naa, strings.TrimPrefix(naa, "naa."), strings.ToUpper(naa)} {
		_, res := rpc(t, h, tok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lun","arguments":{"naa":"`+arg+`"}}}`)
		if txt, isErr := toolText(t, res); isErr || !strings.Contains(txt, `"NAA":"`+naa+`"`) {
			t.Errorf("lun %s: %v %s", arg, isErr, txt[:min(len(txt), 200)])
		}
	}
}

// The example question names a VM the site has.
func TestAskExampleVMExists(t *testing.T) {
	_, h := aiDemo(t)
	var st struct{ Examples []string }
	get(t, h, "/api/ai", &st)
	for _, e := range st.Examples {
		if name, ok := strings.CutPrefix(e, "Why is "); ok {
			name = strings.TrimSuffix(name, " slow?")
			var hits struct{ Hits []vmHit }
			get(t, h, "/api/search?q="+url.QueryEscape(name), &hits)
			found := false
			for _, x := range hits.Hits {
				found = found || x.Kind == "vm" && x.Name == name
			}
			if !found {
				t.Errorf("example %q names no VM", e)
			}
		}
	}
}

// A tool answer over 48 KB stays JSON: the longest lists are shortened and
// the counts kept (slow_now at full scale was cut mid-string, so Ask read
// "no VM is slow" and the brain got text it could not parse).
func TestShrinkJSON(t *testing.T) {
	type row struct{ Name, Pad string }
	big := map[string]any{"SlowTotal": 500, "Slow": []row{}, "Causes": []row{}}
	var slow, causes []row
	for i := 0; i < 400; i++ {
		slow = append(slow, row{fmt.Sprintf("vm%03d", i), strings.Repeat("x", 100)})
		causes = append(causes, row{fmt.Sprintf("c%03d", i), strings.Repeat("y", 60)})
	}
	big["Slow"], big["Causes"] = slow, causes
	b, _ := json.Marshal(big)
	out := shrinkJSON(b, maxToolBytes)
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil || len(out) > maxToolBytes {
		t.Fatalf("not JSON or too big (%d): %v", len(out), err)
	}
	if m["SlowTotal"] != float64(500) || !strings.Contains(fmt.Sprint(m["Cut"]), "Slow: first rows of 400") {
		t.Errorf("counts or note lost: %v %v", m["SlowTotal"], m["Cut"])
	}
	if s, _ := m["Slow"].([]any); len(s) == 0 || s[0].(map[string]any)["Name"] != "vm000" {
		t.Errorf("first rows not kept: %v", s[:min(len(s), 1)])
	}
}

// Charts of a name several systems have, and PowerFlex IOPS (reads plus
// writes), are queries the catalogue check accepts.
func TestAskChartQueries(t *testing.T) {
	for _, q := range []string{
		pfVolQuery("IOPS", `{system="pflex-03",volume="app-shared-01"}`),
		func() string {
			_, q := allOwnersChart(searchHit{Kind: "pfvol", Name: "app-shared-01"}, "IOPS", 2)
			return q
		}(),
		func() string {
			_, q := allOwnersChart(searchHit{Kind: "sg", Name: "SG_SHARED_APP"}, "write latency", 2)
			return q
		}(),
		func() string {
			_, q := allOwnersChart(searchHit{Kind: "ontap_volume", Name: "vol1"}, "read latency", 2)
			return q
		}(),
	} {
		if _, err := checkQuery(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
	if q := pfVolQuery("IOPS", `{volume="v"}`); !strings.Contains(q, "read_iops") || !strings.Contains(q, "write_iops") {
		t.Errorf("IOPS not reads plus writes: %s", q)
	}
}

// Ask without a model calls tools with Go ints; they are read, not dropped.
func TestArgsInt(t *testing.T) {
	a := args{"limit": 500, "days": 90}
	if a.num("limit", 30, 500) != 500 || a.str("days") != "90" || a.float("days") != 90 {
		t.Errorf("ints dropped: %d %q %v", a.num("limit", 30, 500), a.str("days"), a.float("days"))
	}
}

// A VM whose Aria data stopped is said so, as the VM page says, not "no latency yet".
func TestExplainPlainNoData(t *testing.T) {
	d := &Diagnosis{}
	d.Verdict.State = "nodata"
	d.Verdict.Title = "Aria has sent nothing for this VM for over 15 min"
	d.Verdict.Also = []string{"PowerMax storage group: SG_X: Write response time 14 ms"}
	got := explainPlain(d)
	if !strings.Contains(got, "Aria has sent nothing") || !strings.Contains(got, "SG_X") || strings.Contains(got, "yet") {
		t.Errorf("%q", got)
	}
	d.Verdict.Title, d.Verdict.Also = "", nil
	if got := explainPlain(d); !strings.Contains(got, "no latency for this VM yet") {
		t.Errorf("%q", got)
	}
}
