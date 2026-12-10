package mds

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Site 2026-12-10: SANset said analytics was off on a switch that has it.
// The running config is the second opinion.
func TestAnalyticsPortsFromConfig(t *testing.T) {
	cfg := "feature analytics\r\n" +
		"interface fc1/1\n  analytics type fc-scsi\n  no shutdown\n" +
		"interface fc1/2\n  no shutdown\n" +
		"interface fc2/1-3\n  analytics type fc-nvme\n" +
		"interface port-channel5\n  switchport mode F\n" +
		"analytics query \"select all from fc-scsi.port\" name q1 type periodic\n"
	got := AnalyticsPortsFromConfig(cfg)
	want := []string{"fc1/1", "fc2/1", "fc2/2", "fc2/3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ports %v, want %v", got, want)
	}
	if p := AnalyticsPortsFromConfig("interface fc1/1\n  no shutdown\n"); len(p) != 0 {
		t.Errorf("no analytics lines: %v", p)
	}
}

func TestAnalyticsFallsBackToConfig(t *testing.T) {
	fs := &fakeSwitch{t: t, fail: map[string]bool{queryPorts: true}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	c, _ := New(testSource(t, srv.URL), nil)
	col := NewCollector(c, "")
	col.cfgAnalytics, col.cfgRead = []string{"fc1/1"}, true
	ports, note, err := col.readAnalytics(context.Background())
	if err != nil || note != "" || !reflect.DeepEqual(ports, []string{"fc1/1"}) {
		t.Errorf("ports %v note %q err %v", ports, note, err)
	}
	col.cfgAnalytics = nil
	if _, note, _ = col.readAnalytics(context.Background()); !strings.Contains(note, "query refused") || !strings.Contains(note, "running config enables analytics on no interface") {
		t.Errorf("note %q", note)
	}
}

// After a restart the day's copy is on disk and not read again: the
// fallback must still know the configured ports.
func TestAnalyticsConfigAfterRestart(t *testing.T) {
	fs := &fakeSwitch{t: t, fail: map[string]bool{queryPorts: true}}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	src := testSource(t, srv.URL)
	dir := t.TempDir()
	c, _ := New(src, nil)
	if err := SaveConfig(dir, &ConfigCopy{Switch: src.Name, At: time.Now(), Text: "interface fc1/7\n  analytics type fc-scsi\n"}); err != nil {
		t.Fatal(err)
	}
	col := NewCollector(c, dir)
	ports, note, err := col.readAnalytics(context.Background())
	if err != nil || note != "" || !reflect.DeepEqual(ports, []string{"fc1/7"}) {
		t.Errorf("ports %v note %q err %v", ports, note, err)
	}
}
