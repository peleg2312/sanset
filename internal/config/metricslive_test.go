package config

import (
	"strings"
	"testing"
)

func TestOverlayMetricsSection(t *testing.T) {
	for _, c := range []struct {
		name, yaml string
		url, hurl  string
		exporters  int
		sections   string
	}{
		{"none", ``, "", "", 0, ""},
		{"legacy plan parses, ignored", "metrics_db: {mode: builtin, replicas: 2, retention: 1y}\n", "", "", 0, ""},
		{"external", "metrics: {url: 'http://vm01:8428', bearer_token_key: vm-token}\n", "http://vm01:8428", "", 0, "metrics"},
		{"harvest db", "metrics: {harvest: {url: 'http://harvest-vm:8428'}}\n", "", "http://harvest-vm:8428", 0, "metrics"},
		{"exporters", "metrics: {harvest: {exporters: ['h1:12990', 'h1:12991']}}\n", "", "", 2, "metrics"},
	} {
		o, err := ParseOverlay([]byte(c.yaml))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := o.Apply(&Config{})
		if got.Metrics.URL != c.url || got.Metrics.Harvest.URL != c.hurl || len(got.Metrics.Harvest.Exporters) != c.exporters ||
			strings.Join(o.Sections(), ",") != c.sections {
			t.Errorf("%s: %+v %v", c.name, got.Metrics, o.Sections())
		}
		if b, err := MarshalOverlay(o); err != nil || (c.url != "" && !strings.Contains(string(b), "url: http://vm01:8428")) {
			t.Errorf("%s: marshal %v %s", c.name, err, b)
		}
	}
	if _, err := ParseOverlay([]byte("metrics: {password: x}\n")); err == nil {
		t.Error("a password in the overlay must be refused")
	}
}

func TestMetricsLiveValidate(t *testing.T) {
	for _, c := range []struct {
		m    MetricsLive
		want string // "" = valid
	}{
		{MetricsLive{}, ""},
		{MetricsLive{URL: "https://vm.corp:8428"}, ""},
		{MetricsLive{URL: "vm.corp:8428"}, "http://"},
		{MetricsLive{URL: "http://vmselect:8481/select/0/prometheus", WriteURL: "http://vminsert:8480"}, ""},
		{MetricsLive{URL: "http://vm:8428", WriteURL: "vminsert:8480"}, "http://"},
		{MetricsLive{WriteURL: "http://vminsert:8480"}, "read URL"},
		{MetricsLive{URL: "http://vm/api/v1/write"}, "base URL only"},
		{MetricsLive{URL: "http://vm", RemoteAuth: RemoteAuth{PasswordKey: "p"}}, "needs a username"},
		{MetricsLive{URL: "http://vm", RemoteAuth: RemoteAuth{BearerTokenKey: "../etc/x"}}, "key or file name"},
		{MetricsLive{Harvest: HarvestLive{Exporters: []string{"h:1"}, URL: "http://h"}}, "one of"},
		{MetricsLive{Harvest: HarvestLive{SameDB: true, Exporters: []string{"h:1"}}}, "one of"},
		{MetricsLive{Harvest: HarvestLive{Exporters: []string{"h:99999"}}}, "bad port"},
		{MetricsLive{Harvest: HarvestLive{Exporters: []string{"h"}}}, "host:port"},
	} {
		err := c.m.Validate()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v, want %q", c.m, err, c.want)
		}
	}
	r := RemoteAuth{Username: "u", PasswordKey: "vm-pw", CAFile: "ca.crt"}.Read("/s")
	if r.PasswordFile != "/s/vm-pw" || r.CAFile != CADir+"/ca.crt" {
		t.Errorf("read: %+v", r)
	}
}
