package topology

import "testing"

func TestArrayOfField(t *testing.T) {
	cases := map[string]string{
		"PowerMax 000197901300 SG_WEB_OLD": "powermax/000197901300",
		"NetApp cl01 svm1/vol1":            "ontap/cl01",
		"PowerFlex pf01":                   "powerflex/pf01",
		"VAST v1":                          "",
		"PowerMax":                         "",
		"":                                 "",
	}
	for in, want := range cases {
		if got := arrayOfField(in); got != want {
			t.Errorf("arrayOfField(%q) = %q, want %q", in, got, want)
		}
	}
}
