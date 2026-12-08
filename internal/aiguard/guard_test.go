package aiguard

import (
	"strings"
	"testing"
)

const diag = `{"VM":{"Name":"ora-prod-db71","WriteNow":12.34,"WriteNormal":3.1,"Iops":4210},
"Verdict":{"Case":"pmax-fe-director","Title":"Array front end saturated"},
"Hops":[{"Key":"array","Items":[{"Name":"000197900123","Busy":0.87}]},{"Key":"group","Items":[{"Name":"SG_ORA_RAC"}]}],
"Pool":{"UsedBytes":1649267441664,"TotalBytes":2199023255552},"Since":"2026-12-08T06:05:00Z",
"Hosts":["esx-r07-15","esx-r07-16","esx-r07-17"],"Port":"mds-a-01 fc1/3","WWPN":"10:00:00:90:fa:12:34:56","NAA":"naa.60000970000197900123533030304142"}`

func TestCheck(t *testing.T) {
	ev := []string{"Why is ora-prod-db71 slow?", diag}
	cases := []struct {
		name, answer string
		bad          []string // Text of each unsupported item
	}{
		{"exact", "ora-prod-db71 writes take 12.34 ms against a normal of 3.1 ms.", nil},
		{"rounded", "Writes take 12.3 ms (normal 3 ms) at 4,210 IOPS.", nil},
		{"rounded more", "Writes take about 12 ms.", nil},
		{"invented latency", "Writes take 14.2 ms on SG_ORA_RAC.", []string{"14.2 ms"}},
		{"ratio derived", "That is 4x its normal.", nil},
		{"ratio in sentence", "Writes take 12.3 ms, 3.98x the normal 3.1 ms.", nil},
		{"percent from ratio", "The front end is 87% busy.", nil},
		{"percent of two numbers", "The pool is 75% used.", nil},
		{"bytes as TiB", "The pool holds 1.5 TiB of 2 TiB.", nil},
		{"bytes as GiB", "The pool holds 1536 GiB.", nil},
		{"wrong size", "The pool holds 3.2 TiB.", []string{"3.2 TiB"}},
		{"count from array", "3 hosts see it: esx-r07-15, esx-r07-16 and esx-r07-17.", nil},
		{"invented host", "It also runs on esx-r09-02.", []string{"esx-r09-02"}},
		{"names", "Port mds-a-01 fc1/3, WWPN 10:00:00:90:fa:12:34:56, LUN naa.60000970000197900123533030304142 on 000197900123.", nil},
		{"invented naa", "LUN naa.60000970000197900123533030309999 is affected.", []string{"naa.60000970000197900123533030309999"}},
		{"time", "It started at 06:05 UTC on 2026-12-08.", nil},
		{"wrong time", "It started at 09:40.", []string{"09:40"}},
		{"month date", "It started Dec 8 at 06:05.", nil},
		{"wrong month date", "It started Dec 3.", []string{"Dec 3"}},
		{"list numbering", "1. Check SG_ORA_RAC\n2. Check the director", nil},
		{"prose words", "A read-only, back-end check: no I/O limit, SRDF/A fine, NX-OS ok.", nil},
		{"ago skipped", "It started 3 hours ago.", nil},
		{"markdown link target", "See [the VM](/vms/vc-01/ora-prod-db71).", nil},
		{"multiplier", "36k VMs share nothing.", []string{"36k"}},
		{"ms is not mega", "5 ms", []string{"5 ms"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Check(c.answer, ev)
			var texts []string
			for _, u := range got {
				texts = append(texts, u.Text)
				if u.Sentence == "" || u.Why == "" {
					t.Errorf("no sentence or why: %+v", u)
				}
			}
			if strings.Join(texts, "|") != strings.Join(c.bad, "|") {
				t.Errorf("%q: unsupported %q, want %q", c.answer, texts, c.bad)
			}
		})
	}
}

func TestKnown(t *testing.T) {
	known := func(n string) bool { return n == "esx-r09-02" }
	r := CheckWith("esx-r09-02 and esx-zz-99 are slow.", []string{diag}, Options{Known: known})
	if len(r.Unsupported) != 2 || r.Unsupported[0].Why != "not found in the data" || r.Unsupported[1].Why != "not a known object" {
		t.Fatalf("%+v", r)
	}
	if r.Checked != 2 || r.OK() {
		t.Fatalf("checked %d", r.Checked)
	}
}

func TestSentences(t *testing.T) {
	got := sentences("Writes take 12.3 ms. Reads 1.2 ms!\nnaa.6000 fine")
	if len(got) != 3 || !strings.Contains(got[0], "12.3") {
		t.Fatalf("%q", got)
	}
}
