package probe

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// levels maps check name -> level, and joins details for substring checks.
func levels(cs []Check) (map[string]string, string) {
	m := map[string]string{}
	var all strings.Builder
	for _, c := range cs {
		m[c.Name] = c.Level
		all.WriteString(c.Name + ": " + c.Detail + "\n")
	}
	return m, all.String()
}

func TestUnisphereVersionChecks(t *testing.T) {
	tests := []struct {
		v    map[string]any
		want string
	}{
		{map[string]any{"version": "T10.1.0.468", "api_version": "101", "supported_api_versions": []any{"101", "100"}}, OK},
		{map[string]any{"version": "V10.2.0.1", "api_version": "102"}, OK},
		{map[string]any{"version": "T10.0.1.2", "api_version": "100"}, Warn},
		{map[string]any{"version": "V9.2.3.4", "api_version": "92"}, Warn},
		{map[string]any{"version": "?"}, Warn},
	}
	for _, tt := range tests {
		got, all := levels(UnisphereVersionChecks(tt.v))
		if got["unisphere version"] != tt.want {
			t.Errorf("%v: %s", tt.v, all)
		}
	}
}

func TestUnisphereArrayChecks(t *testing.T) {
	got, all := levels(UnisphereArrayChecks(map[string]map[string]any{
		"000120000001": {"model": "PowerMax_8000", "ucode": "6079.175.0", "local": true},
		"000120000002": {"model": "PowerMax_2000", "ucode": "5978.711.711", "local": false},
	}))
	if got["remote arrays"] != Warn || !strings.Contains(all, "000120000002") || !strings.Contains(all, "PowerMax_8000 6079") {
		t.Error(all)
	}
	got, _ = levels(UnisphereArrayChecks(map[string]map[string]any{"a": {"local": true}}))
	if got["remote arrays"] != OK {
		t.Error(got)
	}
}

func nx(outs ...[3]any) map[string]any {
	var o []any
	for _, x := range outs {
		o = append(o, map[string]any{"input": x[0], "code": x[1], "body": x[2], "msg": "Invalid command"})
	}
	return map[string]any{"ins_api": map[string]any{"outputs": map[string]any{"output": o}}}
}

func TestMDSChecks(t *testing.T) {
	ver := func(v, chassis string) map[string]any {
		return map[string]any{"nxos_ver_str": v, "chassis_id": chassis}
	}
	mod := func(models ...string) map[string]any {
		var rows []any
		for _, m := range models {
			rows = append(rows, map[string]any{"model": m, "modtype": "x"})
		}
		return map[string]any{"TABLE_modinfo": map[string]any{"ROW_modinfo": rows}}
	}
	const aq = "show analytics query 'select port from fc-scsi.logical_port'"
	tests := []struct {
		name  string
		ans   []map[string]any
		sizes int
		want  map[string]string
	}{
		{"64G old release, analytics refused", []map[string]any{
			nx([3]any{"show version", "200", ver("9.2(2)", "MDS 9710 (10 Slot) Chassis")}),
			nx([3]any{"show module", "200", mod("DS-X9748-3072K9", "DS-X9748-3072K9")}),
			nx([3]any{aq, "400", ""}),
		}, 100, map[string]string{"nx-os version": OK, "64G ports": Warn, "SAN Analytics": Warn, "NX-API answer size": OK}},
		{"16G switch", []map[string]any{
			nx([3]any{"show version", "200", ver("8.4(2c)", "MDS 9148S 48X16G FC Chassis")}),
			nx([3]any{aq, "400", ""}),
		}, 900 << 10, map[string]string{"SAN Analytics": Info, "NX-API answer size": Info}},
		{"64G new, analytics on", []map[string]any{
			nx([3]any{"show version", "200", ver("9.4(1a)", "MDS 9148V 48X64G FC Chassis")}),
			nx([3]any{aq, "200", "{\n \"values\": {\n  \"1\": {\n   \"port\": \"fc1/1\"\n  }\n }\n}"}),
		}, 0, map[string]string{"64G ports": OK, "SAN Analytics": OK}},
		{"analytics answers no port (site 2026-12-10)", []map[string]any{
			nx([3]any{"show version", "200", ver("9.4(2a)", "MDS 9710 (10 Slot) Chassis")}),
			nx([3]any{aq, "200", "{ \"values\": {} }"}),
		}, 0, map[string]string{"SAN Analytics": Warn}},
		{"too old", []map[string]any{nx([3]any{"show version", "200", ver("8.1(1)", "MDS 9250i")})}, 0,
			map[string]string{"nx-os version": Warn}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSiteObserver("mds")
			for i, a := range tt.ans {
				size := 10
				if i == 0 {
					size = tt.sizes
				}
				s.observe("/ins", 200, size, a)
			}
			got, all := levels(s.Checks())
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q\n%s", k, got[k], v, all)
				}
			}
		})
	}
}

func TestHandleChecks(t *testing.T) {
	pvs := func(d string, hs ...string) map[string]any {
		var items []any
		for _, h := range hs {
			items = append(items, map[string]any{"spec": map[string]any{"csi": map[string]any{"driver": d, "volumeHandle": h}}})
		}
		return map[string]any{"items": items}
	}
	s := newSiteObserver("openshift")
	s.observe("/api/v1/persistentvolumes?limit=500", 200, 0, pvs("csi-powermax.dellemc.com",
		"csi-k8s-pmax-1a2b3c4d5e-000120000001-00A1F",
		"csi-k8s-pmax-1a2b3c4d5e-000120000001-00A20",
		"csi-k8s-pmax-99aa-000120000001-00A21:000120000002-00B01"))
	s.observe("/api/v1/persistentvolumes", 200, 0, pvs("csi.trident.netapp.io", "pvc-1234"))
	got, all := levels(s.Checks())
	if got["csi csi-powermax.dellemc.com unmapped handles"] != Warn || !strings.Contains(all, "1 of 3") {
		t.Error(all)
	}
	if got["csi csi.trident.netapp.io"] != Info || strings.Contains(all, "1a2b3c") {
		t.Error("names must not show:", all)
	}
}

func TestHandleShape(t *testing.T) {
	for in, want := range map[string]string{
		"csi-k8s-pmax-1a2b3c4d5e-000120000001-00A1F": "a-a9a-a-h-9-h",
		"pvc-1234": "a-9",
		"":         "",
	} {
		if got := HandleShape(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func jwt(claims string) string {
	e := base64.RawURLEncoding.EncodeToString
	return e([]byte(`{"alg":"RS256"}`)) + "." + e([]byte(claims)) + ".sig"
}

func TestTokenChecks(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		tok  string
		want string
	}{
		{jwt(fmt.Sprintf(`{"exp":%d}`, now.Add(10*24*time.Hour).Unix())), Warn},
		{jwt(fmt.Sprintf(`{"exp":%d}`, now.Add(90*24*time.Hour).Unix())), OK},
		{jwt(`{"sub":"system:serviceaccount:x:y"}`), OK},
		{"sha256~opaque", Info},
	}
	for _, tt := range tests {
		got, all := levels(TokenChecks(tt.tok, now))
		if got["token expiry"] != tt.want {
			t.Errorf("%s", all)
		}
	}
}

func TestReportChecks(t *testing.T) {
	tests := []struct {
		r    *Report
		name string
		want string
	}{
		{&Report{Source: "powerflex", Version: "R4_5.2100.0"}, "powerflex version", OK},
		{&Report{Source: "powerflex", Version: "3.6.700.103"}, "powerflex version", OK},
		{&Report{Source: "powerflex", Version: "5.0.0"}, "powerflex version", OK},
		{&Report{Source: "powerflex", Version: "DellEMC PowerFlex Version: R5_1.0.0"}, "powerflex version", OK},
		{&Report{Source: "powerflex", Version: "6.0.0"}, "powerflex version", Warn},
		{&Report{Source: "powerflex", Notes: map[string]string{"generation": "Gen2 (5.x)"}, Steps: []Step{{Name: "statistics", Err: "HTTP 404"}}}, "5.x /dtapi metrics query", Warn},
		{&Report{Source: "powerflex", Notes: map[string]string{"5.x capacity unit": "CHECK: ratio"}}, "5.x capacity unit", Warn},
		{&Report{Source: "powerflex", Notes: map[string]string{"5.x volume metrics": "all 7 names"}}, "5.x volume metrics", OK},
		{&Report{Source: "powerflex", Version: "3.0.1"}, "powerflex version", Warn},
		{&Report{Source: "powerflex", Steps: []Step{{Name: "statistics", Err: "HTTP 400"}}}, "bulk querySelectedStatistics", Warn},
		{&Report{Source: "openshift", Version: "v1.29.5+4577b88"}, "kubernetes version", OK},
		{&Report{Source: "openshift", Version: "v1.31.1"}, "kubernetes version", Warn},
		{&Report{Source: "ucs", Version: "2.1(1a)"}, "ucs version", OK},
		{&Report{Source: "ucs", Notes: map[string]string{"domain d1": "0 vHBAs, 0 FC uplinks", "domain d2": "12 vHBAs, 4 FC uplinks"}}, "domains with no servers", Warn},
	}
	for _, tt := range tests {
		got, all := levels(ReportChecks(tt.r))
		if got[tt.name] != tt.want {
			t.Errorf("%s %s: %s", tt.r.Source, tt.r.Version, all)
		}
	}
}

func TestClock(t *testing.T) {
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		date string
		want string
	}{
		{base.Add(2 * time.Second).Format(http.TimeFormat), OK},
		{base.Add(-45 * time.Second).Format(http.TimeFormat), Warn},
		{base.Add(5 * time.Minute).Format(http.TimeFormat), Warn},
	}
	for _, tt := range tests {
		k := NewClock()
		k.now = func() time.Time { return base }
		k.Observe("aria/a1", tt.date)
		got, all := levels(k.Checks("aria", "a1"))
		if got["clock (HTTP Date)"] != tt.want {
			t.Errorf("%s: %s", tt.date, all)
		}
	}
	if got, _ := levels(NewClock().Checks("x", "y")); got["clock (HTTP Date)"] != Info {
		t.Error("no header should be info")
	}
}

func TestClockTransport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
		fmt.Fprint(w, "{}")
	}))
	defer srv.Close()
	k := NewClock()
	rt := k.Wrap("aria/a1", http.DefaultTransport)
	resp, err := (&http.Client{Transport: rt}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, all := levels(k.Checks("aria", "a1")); got["clock (HTTP Date)"] != Warn || !strings.Contains(all, "behind") {
		t.Error(all)
	}
}

func TestLagChecks(t *testing.T) {
	for lag, want := range map[string]string{"4m30s": OK, "-2m0s": Warn, "-10s": OK} {
		got, all := levels(LagChecks(&Report{Notes: map[string]string{"lag": lag}}))
		if got["newest sample"] != want {
			t.Errorf("%s: %s", lag, all)
		}
	}
}

func TestTimedatectlChecks(t *testing.T) {
	for in, want := range map[string]string{
		"NTP=yes\nNTPSynchronized=yes\nTimezone=UTC\n": OK,
		"NTP=no\nNTPSynchronized=no\n":                 Warn,
	} {
		if got, all := levels(TimedatectlChecks(in)); got["ntp"] != want {
			t.Errorf("%q: %s", in, all)
		}
	}
}

func TestAriaAuthChecks(t *testing.T) {
	unauth := &httpx.StatusError{Code: 401}
	tests := []struct {
		name     string
		accepts  string
		version  map[string]any
		wantAuth string
		wantVer  string
	}{
		{"ops 8.18", "OpsToken", map[string]any{"releaseName": "VMware Aria Operations 8.18.1", "major": 8.0, "minor": 18.0}, OK, OK},
		{"vcf 9", "OpsToken", map[string]any{"major": 9.0, "minor": 0.0}, OK, OK},
		{"old vrops", "vRealizeOpsToken", map[string]any{"major": 8.0, "minor": 4.0}, Warn, Warn},
		{"none", "", nil, Warn, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			released := false
			cs := AriaAuthChecks(func(s string) (map[string]any, error) {
				if s != tt.accepts {
					return nil, unauth
				}
				return tt.version, nil
			}, func() { released = true })
			got, all := levels(cs)
			if got["auth header"] != tt.wantAuth || got["aria version"] != tt.wantVer {
				t.Error(all)
			}
			if tt.accepts != "" && !released {
				t.Error("token not released")
			}
		})
	}
}

func TestDuplicateKeys(t *testing.T) {
	tests := []struct {
		in   string
		want map[string]int
		err  bool
	}{
		{`{"vc":"x","vms":{"a":{},"b":{"url":"y"},"a":{"hostname":"h"},"a":{}}}`, map[string]int{"a": 3}, false},
		{`{"esx":{"a":1,"a":2},"vms":{"a":{}}}`, map[string]int{}, false},
		{`{"vc":"x"}`, nil, true},
		{`[]`, nil, true},
	}
	for _, tt := range tests {
		got, err := DuplicateKeys([]byte(tt.in), "vms")
		if (err != nil) != tt.err || fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Errorf("%s: %v %v", tt.in, got, err)
		}
	}
}
