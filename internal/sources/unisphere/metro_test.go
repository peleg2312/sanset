package unisphere

import (
	"encoding/json"
	"testing"
)

// TestMetroPairs: Metro pairs from the replication read, judged by their
// state and their group's witness fields; ActiveBias stays healthy for
// replication state.
func TestMetroPairs(t *testing.T) {
	grp := func(n int, body string) RDFGroup {
		var o map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &o); err != nil {
			t.Fatal(err)
		}
		return parseRDFGroup(n, o)
	}
	r := Replication{
		Groups: []RDFGroup{
			grp(10, `{"modes":["Synchronous"],"metro":false,"witness":false}`),
			grp(20, `{"modes":["Active"],"metro":true,"witness":false,"witnessConfigured":true,"witnessEffective":false,"biasEffective":true,"witnessDegraded":true}`),
			grp(30, `{"modes":["Active"],"metro":true,"witness":false,"witnessConfigured":false,"biasEffective":true}`),
			grp(40, `{"modes":["Active"],"metro":true,"witnessConfigured":true,"witnessEffective":true,"biasEffective":false}`),
			grp(50, `{"modes":["Active"],"metro":true}`),
			grp(60, `{"modes":["Active"],"metro":true,"witness":true}`),
		},
		SRDF: []SGRDF{
			{SG: "SG_SYNC", Group: 10, States: []string{"Synchronized"}, State: "Synchronized"},
			{SG: "SG_LOST", Group: 20, States: []string{"ActiveBias"}, State: "ActiveBias"},
			{SG: "SG_BIAS", Group: 30, States: []string{"ActiveActive", "ActiveBias"}, State: "ActiveActive"},
			{SG: "SG_OK", Group: 40, States: []string{"ActiveActive"}, State: "ActiveActive"},
			{SG: "SG_OLD", Group: 50, States: []string{"ActiveBias"}, State: "ActiveBias"},
			{SG: "SG_WIT", Group: 60, States: []string{"ActiveBias"}, State: "ActiveBias"},
		},
	}
	got := map[string]string{}
	for _, m := range metroPairs(r) {
		got[m.SG] = m.Risk
	}
	want := map[string]string{"SG_LOST": "witness-lost", "SG_BIAS": "bias", "SG_OK": "", "SG_OLD": "bias"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, w := range want {
		if g, ok := got[k]; !ok || g != w {
			t.Errorf("%s: %q, want %q", k, g, w)
		}
	}
	if StateRank("ActiveBias") != 0 {
		t.Error("ActiveBias must stay healthy for replication state")
	}
	if grp(70, `{"modes":["Synchronous"]}`).Witness != nil {
		t.Error("no witness fields: nil")
	}
}
